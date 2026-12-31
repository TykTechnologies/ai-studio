package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/guardrails/segments"
	"github.com/TykTechnologies/midsommar/v2/pkg/decisions"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

// scriptMessages is the message view of a request body that filter scripts get
// as input.messages, and the way back into the body. Guardrails don't use it:
// they read the body themselves, or the message extractors' messages.
//
// For a plain request it holds the messages the format's extractor returns.
// It adds the text the extractors pass over (inline documents and search
// results, parts of an unknown type), each as a message after the one it is
// in, and reads the bodies they have no view of: Bedrock, Hugging Face,
// prompts, another vendor's shape. What it leaves out, such as tool calls and
// Anthropic's and Google's tool results, makes it not complete.
type scriptMessages struct {
	messages []scriptMessage
	// complete reports that no text of the prompt or conversation is missing.
	// Anything the view does not know makes it false.
	complete bool
	// inPlace is false when only the format's reconstructor can write the
	// messages back.
	inPlace bool
	// shape is the format whose reconstructor rebuilds the body when the
	// messages can't be written in place; "" when none can.
	shape string
	// covered, when set, says that the string at a path is in messages, for
	// messages without leaves.
	covered func(leaf segments.Segment) bool
}

type scriptMessage struct {
	role   llms.ChatMessageType
	text   string
	leaves []segments.Segment // the strings text is made of
	// write returns the edits that make the message read text; nil: editLeaves.
	write func(text string) ([]segments.Edit, error)
	// parts is the list that holds the leaves when there are several.
	parts string
}

func (v *scriptMessages) contents() []llms.MessageContent {
	out := make([]llms.MessageContent, len(v.messages))
	for i, m := range v.messages {
		out[i] = llms.MessageContent{Role: m.role, Parts: []llms.ContentPart{llms.TextPart(m.text)}}
	}
	return out
}

func (v *scriptMessages) add(role llms.ChatMessageType, leaf segments.Segment) {
	v.messages = append(v.messages, scriptMessage{role: role, text: leaf.Text, leaves: []segments.Segment{leaf}})
}

// readScriptMessages builds the view of body. base are the messages the
// format's extractor found.
func (p *Proxy) readScriptMessages(r *http.Request, format string, body []byte, base []llms.MessageContent) *scriptMessages {
	v := &scriptMessages{shape: strings.ToLower(format)}
	units, err := segments.Generic(body)
	doc, docErr := segments.Parse(segments.FormatOpenAI, body) // the format only matters to Units
	if err != nil || docErr != nil {
		v.setBase(base)
		return v // not JSON, or a repeated key
	}
	var leaves []segments.Segment
	for _, u := range units {
		leaves = append(leaves, u.Leaves...)
	}
	if raw := doc.Raw(""); len(raw) == 0 || raw[0] != '{' {
		v.setBase(base)
		return v // no request of any kind
	}
	switch format = strings.ToLower(format); format {
	case requestFilterFormatOpenAIDecisions, requestFilterFormatSystemOne:
		v.readDecision(format, doc, leaves, base)
	case requestFilterFormatOpenAIResponses, requestFilterFormatOpenAIInput:
		// Their extractors read every text but a file's, and refuse items
		// they don't know.
		v.setBase(base)
		texts := map[string]bool{}
		for _, m := range v.messages {
			texts[m.text] = true
		}
		v.covered = func(l segments.Segment) bool {
			t := strings.Split(l.Path, "/")
			switch t[len(t)-1] {
			case "text", "refusal", "name": // name: a tool's
				return true
			}
			return texts[l.Text]
		}
	default:
		v.inPlace = true
		if !v.readChat(r, format, doc, leaves) {
			// A prompt, or a body of a shape nobody knows: every string.
			switch format {
			case segments.FormatBedrock, "huggingface": // never had a reconstructor, which is an error
			default:
				v.shape = ""
			}
			for _, l := range leaves {
				if l.Path != "/model" {
					v.add(llms.ChatMessageTypeHuman, l)
				}
			}
		}
	}
	v.complete = v.covers(doc, leaves)
	return v
}

func (v *scriptMessages) setBase(base []llms.MessageContent) {
	for _, m := range base {
		var texts strings.Builder
		for _, part := range m.Parts {
			if t, ok := part.(llms.TextContent); ok {
				texts.WriteString(t.Text)
			}
		}
		v.messages = append(v.messages, scriptMessage{role: m.Role, text: texts.String()})
	}
}

// chatContent is a place that holds the text of one message.
type chatContent struct {
	path string
	role llms.ChatMessageType
}

// readChat reads a body that has messages or contents, or Ollama's prompt
// form, and reports whether it is one.
func (v *scriptMessages) readChat(r *http.Request, format string, doc *segments.Doc, leaves []segments.Segment) bool {
	google := format == segments.FormatGoogleAI || format == segments.FormatVertex
	shape := format
	list, parts, system := "messages", "content", []string{"/system"}
	switch {
	case google && doc.Raw("/contents") != nil:
		list, parts, system = "contents", "parts", []string{"/systemInstruction/parts", "/system_instruction/parts"}
	case doc.Raw("/messages") == nil:
		switch input := doc.Raw("/input"); {
		case format == segments.FormatOllama && doc.Raw("/prompt") != nil:
			list, v.shape = "", ""
		case format == segments.FormatOllama && len(input) > 0 && input[0] == '[' && doc.Raw("/input/0/role") != nil:
			// OpenAI's Responses API on Ollama.
			list, system, shape, v.shape = "input", []string{"/instructions"}, segments.FormatOpenAIResponses, ""
		default:
			return false
		}
	case format == segments.FormatAnthropic, doc.Raw("/anthropic_version") != nil:
		shape = segments.FormatAnthropic
	case format == segments.FormatBedrock && !typedContents(doc):
	case !google && r != nil && strings.HasSuffix(r.URL.Path, "/v1/messages"):
		// Anthropic's API on an OpenAI-compatible server or Ollama.
		shape = segments.FormatAnthropic
	default:
		shape, system = segments.FormatOpenAI, nil
	}

	if list == "messages" && (google || format == segments.FormatOllama || format == segments.FormatOpenAI) {
		v.shape = shape
	}

	// The texts of each place, and what the segmenter found besides them.
	at := map[string][]segments.Segment{}
	for _, l := range leaves {
		at[contentOf(l.Path)] = append(at[contentOf(l.Path)], l)
	}
	extra := map[int][]scriptMessage{}
	last := -1
	if shapeDoc, err := doc.As(shape); err == nil {
		if units, err := shapeDoc.Units(segments.Options{}); err == nil {
			for _, u := range units {
				// A tool result inside a message is not in the view; a tool
				// message (OpenAI) is.
				if (u.Kind != guardrails.KindText && contentOf(u.Path) != u.Path) || u.Path == "/additionalModelRequestFields" {
					continue
				}
				last = max(last, u.Message)
				for _, l := range u.Leaves {
					if c := contentOf(l.Path); (c != "" && list != "") || strings.HasSuffix(l.Path, "/refusal") || inToolOrThinking(doc, l.Path) {
						continue
					}
					extra[u.Message] = append(extra[u.Message], scriptMessage{role: roleOfUnit(u.Role), text: l.Text, leaves: []segments.Segment{l}})
				}
			}
		}
	}

	for _, path := range system {
		if texts := at[path]; len(texts) > 0 && list != "" {
			v.messages = append(v.messages, chatMessage(chatContent{path, llms.ChatMessageTypeSystem}, texts))
		}
	}
	v.messages = append(v.messages, extra[-1]...)
	contents := chatContents(doc, shape, list, parts)
	for i, c := range contents {
		switch {
		case c.path == "": // an item that is no message
		case (c.role == llms.ChatMessageTypeTool || c.role == llms.ChatMessageTypeFunction) && format != segments.FormatOpenAI && format != segments.FormatOllama:
			// A tool result, which only OpenAI's and Ollama's scripts see.
			v.messages = append(v.messages, scriptMessage{role: c.role})
			continue
		default:
			v.messages = append(v.messages, chatMessage(c, at[c.path]))
		}
		v.messages = append(v.messages, extra[i]...)
	}
	for i := len(contents); i <= last; i++ {
		v.messages = append(v.messages, extra[i]...)
	}
	return true
}

func chatMessage(c chatContent, texts []segments.Segment) scriptMessage {
	m := scriptMessage{role: c.role, leaves: texts, parts: c.path}
	for _, l := range texts {
		m.text += l.Text
	}
	return m
}

// chatContents lists the messages of the body's list. Google also takes one
// object in its place.
func chatContents(doc *segments.Doc, shape, list, parts string) []chatContent {
	if list == "" {
		return nil
	}
	raw := bytes.TrimSpace(doc.Raw("/" + list))
	single := len(raw) > 0 && raw[0] == '{'
	var items []json.RawMessage
	if single {
		items = []json.RawMessage{raw}
	} else if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	out := make([]chatContent, len(items))
	for i, item := range items {
		path := "/" + list
		if !single {
			path += "/" + strconv.Itoa(i)
		}
		var m struct {
			Role any `json:"role"`
			Type any `json:"type"`
		}
		_ = json.Unmarshal(item, &m)
		if list == "input" && m.Type != nil && m.Type != "message" {
			continue // a tool's call or output, reasoning
		}
		name, _ := m.Role.(string)
		role := llms.ChatMessageTypeHuman
		switch {
		case name == "assistant" && list != "contents", name == "model" && list == "contents":
			role = llms.ChatMessageTypeAI
		case name == "system" && list == "input":
			role = llms.ChatMessageTypeSystem
		case shape == segments.FormatOpenAI || shape == segments.FormatOllama:
			switch name {
			case "system", "tool", "function":
				role = convertRole(name)
			}
		}
		out[i] = chatContent{path: path + "/" + parts, role: role}
	}
	return out
}

// contentOf returns the place whose text the string at path is part of: the
// content itself, or the list whose element has it as "text". "" for a string
// that is neither.
func contentOf(path string) string {
	t := strings.Split(path, "/")[1:]
	n := 0 // the tokens that name the place
	switch t[0] {
	case "system":
		n = 1
	case "instructions":
		n = 1
	case "messages", "input":
		if len(t) < 3 || t[2] != "content" {
			return ""
		}
		n = 3
	case "systemInstruction", "system_instruction", "contents":
		n = slices.Index(t, "parts") + 1
		if n == 0 || n > 3 || (n == 3 && t[0] != "contents") {
			return ""
		}
		if n == len(t)-1 && t[n] == "text" { // one object in place of the list
			return "/" + strings.Join(t[:n], "/")
		}
	default:
		return ""
	}
	if n == len(t) || (n == len(t)-2 && t[n+1] == "text") {
		return "/" + strings.Join(t[:n], "/")
	}
	return ""
}

// typedContents reports messages in OpenAI's shape on Bedrock, which some
// models take on InvokeModel: Converse contents are lists of untyped blocks.
func typedContents(doc *segments.Doc) bool {
	for i := 0; ; i++ {
		path := "/messages/" + strconv.Itoa(i)
		if doc.Raw(path) == nil {
			return false
		}
		content := doc.Raw(path + "/content")
		if (len(content) > 0 && content[0] == '"') || doc.Raw(path+"/content/0/type") != nil {
			return true
		}
	}
}

// inToolOrThinking reports a string of a part, of a type its format does not
// define, that is by its type a tool's call or result, or thinking.
func inToolOrThinking(doc *segments.Doc, path string) bool {
	t := strings.SplitN(path, "/", 6) // "", messages, i, content, k, rest
	if len(t) < 6 || t[3] != "content" {
		return false
	}
	var typ string
	_ = json.Unmarshal(doc.Raw(strings.Join(t[:5], "/")+"/type"), &typ)
	return strings.Contains(typ, "tool") || strings.Contains(typ, "thinking") || strings.Contains(typ, "reasoning")
}

func roleOfUnit(role string) llms.ChatMessageType {
	switch role {
	case guardrails.RoleSystem:
		return llms.ChatMessageTypeSystem
	case guardrails.RoleAssistant:
		return llms.ChatMessageTypeAI
	case guardrails.RoleTool:
		return llms.ChatMessageTypeTool
	}
	return llms.ChatMessageTypeHuman
}

// readDecision is the view of a decision request: each question's
// instructions, followed by its choices, levels or criteria, and last the
// evidence.
func (v *scriptMessages) readDecision(format string, doc *segments.Doc, leaves []segments.Segment, base []llms.MessageContent) {
	if len(base) == 0 {
		return // the extractor could not read it
	}
	v.setBase(base)
	instructions, evidence := v.messages[:len(base)-1], v.messages[len(base)-1]
	v.messages, v.inPlace = nil, true
	question := func(i int, path string) {
		m := instructions[i]
		m.write = func(text string) ([]segments.Edit, error) { return writeNode(doc, path+"/instructions", text, false) }
		v.messages = append(v.messages, m)
	}
	if format == requestFilterFormatOpenAIDecisions {
		for i := range instructions {
			path := "/questions/" + strconv.Itoa(i)
			question(i, path)
			for _, l := range leaves {
				if strings.HasPrefix(l.Path, path+"/choices/") || strings.HasPrefix(l.Path, path+"/levels/") {
					v.add(llms.ChatMessageTypeSystem, l)
				}
			}
		}
		v.covered = func(l segments.Segment) bool {
			t := strings.Split(l.Path, "/")[1:]
			if t[0] == "questions" {
				return len(t) > 2 && slices.Contains([]string{"instructions", "name"}, t[2])
			}
			if len(t) == 5 && t[2] == "content" && t[4] == "text" {
				typ := string(doc.Raw(strings.TrimSuffix(l.Path, "text") + "type"))
				return typ == `"text"` || typ == `"input_text"`
			}
			return l.Path == "/input" || (len(t) == 3 && t[2] == "content")
		}
		evidence.write = func(text string) ([]segments.Edit, error) {
			input, err := rewriteInputText(doc.Raw("/input"), text)
			return []segments.Edit{{Path: "/input", Value: input}}, err
		}
	} else {
		var req decisions.SystemOneRequest
		if json.Unmarshal(doc.Body(), &req) != nil || len(req.Questions) != len(instructions) {
			return
		}
		v.covered = func(l segments.Segment) bool {
			t := strings.Split(l.Path, "/")[1:]
			return t[0] == "state" || (t[0] == "questions" && len(t) > 2 && (t[2] == "instructions" || t[2] == "criteria"))
		}
		for i, q := range req.Questions {
			path := "/questions/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(q.Name)
			question(i, path)
			if text := decisions.StateText(q.Question.Criteria); text != "" {
				v.messages = append(v.messages, scriptMessage{role: llms.ChatMessageTypeSystem, text: text,
					write: func(text string) ([]segments.Edit, error) { return writeNode(doc, path+"/criteria", text, true) }})
			}
		}
		evidence.write = func(text string) ([]segments.Edit, error) { return writeNode(doc, "/state", text, false) }
	}
	v.messages = append(v.messages, evidence)
}

// writeNode writes text over the node at path: as a string, or, with keepShape,
// as the JSON it must still be when the node was not a string.
func writeNode(doc *segments.Doc, path, text string, keepShape bool) ([]segments.Edit, error) {
	raw := doc.Raw(path)
	if raw == nil {
		return nil, errNotInPlace // the request has no such field
	}
	if keepShape && raw[0] != '"' {
		if !json.Valid([]byte(text)) {
			return nil, fmt.Errorf("the new text of %s is not JSON", path[strings.LastIndexByte(path, '/')+1:])
		}
		return []segments.Edit{{Path: path, Value: []byte(text)}}, nil
	}
	value, err := json.Marshal(text)
	return []segments.Edit{{Path: path, Value: value}}, err
}

// promptFields are the top-level fields that hold what the model is asked.
var promptFields = []string{"messages", "contents", "system", "systemInstruction", "system_instruction", "prompt", "suffix",
	"template", "input", "inputs", "instructions", "prediction", "promptVariables", "additionalModelRequestFields", "state", "questions"}

// covers reports whether every string in the body's promptFields is in the
// messages, or is not text (notText).
func (v *scriptMessages) covers(doc *segments.Doc, leaves []segments.Segment) bool {
	seen := map[string]bool{}
	for _, m := range v.messages {
		for _, l := range m.leaves {
			seen[l.Path] = true
		}
	}
	return !slices.ContainsFunc(leaves, func(l segments.Segment) bool {
		root, _, _ := strings.Cut(l.Path[1:], "/")
		return slices.ContainsFunc(promptFields, func(f string) bool { return strings.EqualFold(f, root) }) &&
			!seen[l.Path] && (v.covered == nil || !v.covered(l)) && !notText(doc, l.Path)
	})
}

const (
	blockPath = `(/system|/messages/\d+/content)/\d+(/content/\d+|/source/content/\d+)?`
	partPath  = `(/systemInstruction|/system_instruction|/contents(/\d+)?)/parts(/\d+)?`
)

var (
	// notTextPath are the strings that are no text: identifiers, signatures
	// and settings, at the places the vendors define them. Not by key alone:
	// a tool's arguments can have an "id" that is text.
	notTextPath = regexp.MustCompile(`^(` + strings.Join([]string{
		`/messages/\d+/(role|tool_call_id)`,
		blockPath + `/(type|id|tool_use_id|cache_control/(type|ttl)|cachePoint/type|source/(type|media_type)|(image|document|video)/format)`,
		`(/systemInstruction|/system_instruction|/contents(/\d+)?)/role`,
		partPath + `/(thoughtSignature|thought_signature|(inlineData|inline_data|fileData|file_data)/(mimeType|mime_type))`,
		`/input/\d+/(type|role|id|call_id|status|phase|encrypted_content)`,
		`/input/\d+/content/\d+/type`, `/input/\d+/type`, `/prompt/id`,
		`/questions/[^/]+/type`,
	}, "|") + `)$`)
	// mediaPath are the strings of an image, audio or video. The first group
	// is the block, whose type or MIME type must say so when it has one.
	mediaPath = regexp.MustCompile(`^(?:/messages/\d+/images/\d+|(` + blockPath + `|/input/\d+(?:/content/\d+)?)/` +
		`(?:source/(?:data|url|file_id)|image_url(?:/(?:url|detail))?|input_audio/(?:data|format)|file_id|detail|(?:image|video)/source/(?:bytes|s3Location/(?:uri|bucketOwner)))|` +
		`(` + partPath + `/(?:inlineData|inline_data|fileData|file_data))/(?:data|fileUri|file_uri))$`)
)

// notText reports a string that is an identifier, a signature or a setting, or
// an image, audio or video. Documents and files are text: the model reads them.
func notText(doc *segments.Doc, path string) bool {
	if notTextPath.MatchString(path) {
		return true
	}
	m := mediaPath.FindStringSubmatchIndex(path)
	if m == nil {
		return false
	}
	str := func(ptr string) (s string) {
		_ = json.Unmarshal(doc.Raw(ptr), &s)
		return s
	}
	for _, g := range [][2]int{{m[2], m[3]}, {m[8], m[9]}} {
		if g[0] < 0 {
			continue
		}
		block := path[g[0]:g[1]]
		kind := str(block+"/type") + str(block+"/mimeType") + str(block+"/mime_type")
		if kind == "" { // Bedrock's blocks have no type
			return strings.HasPrefix(path[g[1]:], "/image/") || strings.HasPrefix(path[g[1]:], "/video/")
		}
		return slices.ContainsFunc([]string{"image", "input_image", "input_audio", "audio/", "video/"}, func(p string) bool { return strings.HasPrefix(kind, p) })
	}
	return true
}

// errNotInPlace says that returned messages don't match the view one to one,
// or change a message that has no text to change.
var errNotInPlace = errors.New("the messages can't be written back in place")

// apply writes the messages a script returned back into body, which v was read
// from. Only changed texts are replaced; every other byte stays. The error is
// errNotInPlace when the messages are not v's, one for one with the same roles.
func (v *scriptMessages) apply(messages []map[string]interface{}, body []byte) ([]byte, error) {
	if len(messages) != len(v.messages) {
		return nil, errNotInPlace
	}
	var edits []segments.Edit
	for i, m := range v.messages {
		role, _ := messages[i]["role"].(string)
		text, ok := messages[i]["content"].(string)
		if !ok || role != scriptRoleName(m.role) {
			return nil, errNotInPlace
		}
		if text == m.text {
			continue
		}
		if !v.inPlace {
			return nil, errNotInPlace
		}
		var e []segments.Edit
		var err error
		if m.write != nil {
			e, err = m.write(text)
		} else {
			e, err = m.editLeaves(text, body)
		}
		if err != nil {
			return nil, err
		}
		edits = append(edits, e...)
	}
	return segments.Apply(body, edits)
}

// rebuild is what happens to messages apply can't write back: the body is
// rebuilt from them by the reconstructor of its shape, which keeps only roles
// and texts. A prompt has no messages to rebuild, so its body stays as it is.
func (v *scriptMessages) rebuild(reg *MessageReconstructorRegistry, messages []map[string]interface{}, body []byte) ([]byte, error) {
	switch v.shape {
	case "":
		return body, nil
	case requestFilterFormatOpenAIDecisions, requestFilterFormatSystemOne:
		// The choices, levels and criteria among the system messages would
		// be taken for instructions: only the evidence is written.
		messages = slices.DeleteFunc(slices.Clone(messages), func(m map[string]interface{}) bool { return m["role"] == "system" })
	case segments.FormatGoogleAI, segments.FormatVertex:
		// The reconstructor writes systemInstruction; Google refuses both.
		var fields map[string]json.RawMessage
		if json.Unmarshal(body, &fields) == nil && fields["system_instruction"] != nil {
			delete(fields, "system_instruction")
			var err error
			if body, err = json.Marshal(fields); err != nil {
				return nil, err
			}
		}
	}
	return reg.Reconstruct(v.shape, messages, body)
}

func scriptRoleName(role llms.ChatMessageType) string {
	switch role {
	case llms.ChatMessageTypeHuman:
		return "user"
	case llms.ChatMessageTypeAI:
		return "assistant"
	}
	return string(role)
}

// editLeaves writes text over the message's leaves. A change inside one of
// several parts changes that part. A wider one goes into the first text part
// and removes the others: where the old parts end in it is not known, and some
// vendors refuse an empty part.
func (m scriptMessage) editLeaves(text string, body []byte) ([]segments.Edit, error) {
	switch len(m.leaves) {
	case 0:
		return nil, errNotInPlace
	case 1:
		return []segments.Edit{{Path: m.leaves[0].Path, Old: m.text, New: text}}, nil
	}
	before := 0
	for i, l := range m.leaves {
		after := m.text[before+len(l.Text):]
		if strings.HasPrefix(text, m.text[:before]) && strings.HasSuffix(text, after) && len(text) > before+len(after) {
			return []segments.Edit{{Path: m.leaves[i].Path, Old: l.Text, New: text[before : len(text)-len(after)]}}, nil
		}
		before += len(l.Text)
	}
	doc, err := segments.Parse(segments.FormatOpenAI, body)
	if err != nil {
		return nil, err
	}
	var parts []json.RawMessage
	if err := json.Unmarshal(doc.Raw(m.parts), &parts); err != nil {
		return nil, err
	}
	drop := map[int]bool{}
	for i, l := range m.leaves {
		k, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(l.Path, m.parts+"/"), "/text"))
		if err != nil || k >= len(parts) {
			return nil, errNotInPlace
		}
		if i > 0 {
			drop[k] = true
			continue
		}
		if parts[k], err = segments.Apply(parts[k], []segments.Edit{{Path: "/text", Old: l.Text, New: text}}); err != nil {
			return nil, err
		}
	}
	kept := make([]json.RawMessage, 0, len(parts))
	for k, part := range parts {
		if !drop[k] {
			kept = append(kept, part)
		}
	}
	value, err := json.Marshal(kept)
	return []segments.Edit{{Path: m.parts, Value: value}}, err
}
