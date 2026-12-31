package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/guardrails/segments"
	"github.com/TykTechnologies/midsommar/v2/pkg/nativeapi"
	"github.com/TykTechnologies/midsommar/v2/scripting"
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
// prompts, another vendor's shape.
type scriptMessages struct {
	messages []scriptMessage
	// complete reports that the request holds nothing for the model that is
	// not in messages: each of its fields is a known setting, or read whole.
	complete bool
	// inPlace is false when only the format's reconstructor can write the
	// messages back.
	inPlace bool
	// doc is the parsed body when inPlace.
	doc *segments.Doc
	// shape is the format whose reconstructor rebuilds the body when the
	// messages can't be written in place; "" when none can.
	shape string
	// unreadable says why the body can't be screened, "" when it can.
	unreadable string
}

// maxPathBytes is the limit for the paths of a body's values together
// (segments.Doc.PathBytes). It is well above what ordinary requests have.
func maxPathBytes(body []byte) int { return 32<<20 + 8*len(body) }

type scriptMessage struct {
	role   llms.ChatMessageType
	text   string
	leaves []segments.Segment // the strings text is made of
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

// readScriptMessages builds the view of body. base are the messages the
// format's extractor found.
func (p *Proxy) readScriptMessages(r *http.Request, format string, body []byte, base []llms.MessageContent) *scriptMessages {
	v := &scriptMessages{shape: strings.ToLower(format)}
	doc, err := segments.Parse(segments.FormatOpenAI, body) // the format only matters to Units
	if err != nil {
		v.setBase(base)
		return v // not JSON, or a repeated key
	}
	if doc.PathBytes() > maxPathBytes(body) {
		v.unreadable = "the names of its fields are too long"
		return v
	}
	if raw := doc.Raw(""); len(raw) == 0 || raw[0] != '{' {
		v.setBase(base)
		return v // no request of any kind
	}
	switch format = strings.ToLower(format); format {
	case requestFilterFormatOpenAIDecisions, requestFilterFormatSystemOne:
		// A question's name, choices, levels and criteria are not messages.
		v.setBase(base)
	case requestFilterFormatOpenAIResponses:
		v.setBase(base)
		v.complete = base != nil && readsWhole(format, "", doc, func(path string) bool { return responsesText.MatchString(path) })
	case requestFilterFormatOpenAIInput:
		v.setBase(base)
		v.complete = base != nil && readsWhole(format, "", doc, func(path string) bool { return openAIInputText.MatchString(path) })
	default:
		var leaves []segments.Segment
		for _, u := range doc.Generic(segments.Options{LeavesOnly: true}) {
			leaves = append(leaves, u.Leaves...)
		}
		v.inPlace, v.doc = true, doc
		shape, whole := v.readChat(r, format, doc, leaves)
		if v.unreadable != "" {
			return v
		}
		seen := v.addPrompts(shape, leaves)
		v.complete = whole && readsWhole(format, shape, doc, func(path string) bool { return seen[path] })
	}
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

// inputText are the strings of a request with an input that is a text or
// texts. Ollama's /api/generate ignores an input, and reads its prompt.
var inputText = regexp.MustCompile(`^/(instructions|system_instruction|system|suffix|(input|prompt)(/\d+)?)$`)

// readPrompt reads a prompt, or a body of a shape nobody knows: every string
// but the settings'. Beside an input there are tool definitions and ids too.
func (v *scriptMessages) readPrompt(format string, doc *segments.Doc, leaves []segments.Segment) {
	if format != segments.FormatBedrock && format != "huggingface" { // which have no reconstructor: an error
		v.shape = ""
	}
	hasInput := doc.Raw("/input") != nil && format != "huggingface"
	for _, l := range leaves {
		if root, _, _ := strings.Cut(l.Path[1:], "/"); isSetting(format, "", root) || hasInput && !inputText.MatchString(l.Path) {
			continue
		}
		role := llms.ChatMessageTypeHuman
		if (format == segments.FormatOllama && l.Path == "/system") || l.Path == "/instructions" || l.Path == "/system_instruction" {
			role = llms.ChatMessageTypeSystem
		}
		v.messages = append(v.messages, scriptMessage{role: role, text: l.Text, leaves: []segments.Segment{l}})
	}
}

// promptRoles are the top-level fields that hold a prompt for some vendor,
// folded, and the role of their text.
var promptRoles = func() map[string]llms.ChatMessageType {
	roles := map[string]llms.ChatMessageType{}
	for _, name := range []string{"prompt", "suffix", "template", "input", "inputs", "inputText"} {
		roles[nativeapi.FoldKey(name)] = llms.ChatMessageTypeHuman
	}
	for _, name := range []string{"system", "instructions", "systemInstruction", "system_instruction"} {
		roles[nativeapi.FoldKey(name)] = llms.ChatMessageTypeSystem
	}
	return roles
}()

// promptText are the strings of a field of promptRoles that are prompt text:
// the field itself, and in lists, contents and parts the strings and the
// members named text, in any letter case. Any other string is a type, a role or
// an id.
var promptText = regexp.MustCompile(`(?i)^/[^/]+(/\d+|/content|/parts)*(/text)?$`)

// addPrompts adds the texts of promptRoles, in any letter case, that a body of
// this shape has no use for: which fields the vendor reads is not certain. It
// returns the paths of all strings in the view.
func (v *scriptMessages) addPrompts(shape string, leaves []segments.Segment) map[string]bool {
	seen := map[string]bool{}
	for _, m := range v.messages {
		for _, l := range m.leaves {
			seen[l.Path] = true
		}
	}
	for _, l := range leaves {
		root, _, _ := strings.Cut(l.Path[1:], "/")
		role, ok := promptRoles[nativeapi.FoldKey(root)]
		switch {
		case !ok || seen[l.Path] || l.Text == "" || !promptText.MatchString(l.Path):
		case root == "input" && shape == segments.FormatOpenAIResponses: // calls, outputs, reasoning
		default:
			v.messages = append(v.messages, scriptMessage{role: role, text: l.Text, leaves: []segments.Segment{l}})
			seen[l.Path] = true
		}
	}
	return seen
}

// readChat reads a body that has messages or contents, or else its prompt. It
// returns the body's shape, and whether every message was read as the text of
// its content alone: documents and parts of an unknown type have more to them.
func (v *scriptMessages) readChat(r *http.Request, format string, doc *segments.Doc, leaves []segments.Segment) (shape string, whole bool) {
	google := format == segments.FormatGoogleAI || format == segments.FormatVertex
	shape = format
	list, parts, system := "messages", "content", []string{"/system"}
	switch {
	case google && doc.Raw("/contents") != nil:
		list, parts, system = "contents", "parts", []string{"/systemInstruction/parts", "/system_instruction/parts"}
	case doc.Raw("/messages") == nil:
		switch input := doc.Raw("/input"); {
		case format != "huggingface" && len(input) > 0 && input[0] == '[' && bytes.HasPrefix(doc.Raw("/input/0"), []byte("{")):
			// OpenAI's Responses API on Ollama or Bedrock, Google's Interactions.
			list, system, shape = "input", []string{"/instructions", "/system_instruction"}, segments.FormatOpenAIResponses
			if format != segments.FormatBedrock {
				v.shape = ""
			}
		default:
			v.readPrompt(format, doc, leaves)
			return "", true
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
		if c := contentOf(l.Path); c != "" {
			at[c] = append(at[c], l)
		}
	}
	extra := map[int][]scriptMessage{}
	last := -1
	if shapeDoc, err := doc.As(shape); err == nil && !(google && list == "input") {
		units, err := shapeDoc.Units(segments.Options{LeavesOnly: true})
		if errors.Is(err, segments.ErrDuplicateKey) {
			// The body was parsed, so no key is repeated as it is spelled.
			v.unreadable = "a key is not in the letter case the vendor documents, or is there in two spellings"
			return shape, false
		}
		if err == nil {
			hidden := map[string]bool{} // by the path of a part
			for _, u := range units {
				// A tool result inside a message is not in the view; a tool
				// message (OpenAI) is.
				if (u.Kind != guardrails.KindText && contentOf(u.Path) != u.Path) || u.Path == "/additionalModelRequestFields" {
					continue
				}
				last = max(last, u.Message)
				for _, l := range u.Leaves {
					if c := contentOf(l.Path); c != "" || strings.HasSuffix(l.Path, "/refusal") || inToolOrThinking(doc, l.Path, hidden) {
						continue
					}
					if strings.Contains(l.Path, "/guardContent/") && !strings.HasSuffix(l.Path, "/guardContent/text/text") {
						continue // Converse: a qualifier, or an image's format and data
					}
					extra[u.Message] = append(extra[u.Message], scriptMessage{role: roleOfUnit(u.Role), text: l.Text, leaves: []segments.Segment{l}})
				}
			}
		}
	}

	for _, path := range system {
		if texts := at[path]; len(texts) > 0 {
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
	return shape, len(extra) == 0
}

func chatMessage(c chatContent, texts []segments.Segment) scriptMessage {
	m := scriptMessage{role: c.role, leaves: texts, parts: c.path}
	var text strings.Builder
	for _, l := range texts {
		text.WriteString(l.Text)
	}
	m.text = text.String()
	return m
}

// chatContents lists the messages of the body's list. Google also takes one
// object in its place.
func chatContents(doc *segments.Doc, shape, list, parts string) []chatContent {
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
		name, _ := m.Role.(string)
		if list == "input" {
			switch m.Type {
			case nil, "message", "user_input":
			case "model_output":
				name = "assistant"
			case "text":
				out[i] = chatContent{path: path + "/text", role: llms.ChatMessageTypeHuman}
				continue
			default:
				continue // a tool's call or output, reasoning
			}
		}
		role := llms.ChatMessageTypeHuman
		switch {
		case name == "assistant" && list != "contents", name == "model" && list == "contents":
			role = llms.ChatMessageTypeAI
		case (name == "system" || name == "developer") && list == "input":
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
	if path == "" {
		return ""
	}
	t := strings.Split(path, "/")[1:]
	n := 0 // the tokens that name the place
	switch t[0] {
	case "system":
		n = 1
	case "instructions":
		n = 1
	case "messages", "input":
		if t[0] == "input" && len(t) == 3 && t[2] == "text" {
			return path
		}
		if len(t) < 3 || t[2] != "content" {
			return ""
		}
		n = 3
	case "systemInstruction", "system_instruction", "contents":
		if len(t) == 1 {
			return path
		}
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
// define, that is by its type a tool's call or result, or thinking. known
// keeps the answer for each part.
func inToolOrThinking(doc *segments.Doc, path string, known map[string]bool) bool {
	t := strings.SplitN(path, "/", 6) // "", messages, i, content, k, rest
	if len(t) < 6 || t[3] != "content" {
		return false
	}
	part := strings.Join(t[:5], "/")
	hidden, ok := known[part]
	if !ok {
		var typ string
		_ = json.Unmarshal(doc.Raw(part+"/type"), &typ)
		hidden = strings.Contains(typ, "tool") || strings.Contains(typ, "thinking") || strings.Contains(typ, "reasoning")
		known[part] = hidden
	}
	return hidden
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

// settings are the top-level fields that are no part of the prompt, by format.
// A field that is not here may be: the view is not complete then.
var settings = map[string]string{
	"": " model stream stream_options max_tokens temperature top_p top_k seed stop user metadata service_tier ",
	segments.FormatOpenAI: " n max_completion_tokens frequency_penalty presence_penalty repetition_penalty min_p logit_bias logprobs top_logprobs store" +
		" parallel_tool_calls tool_choice reasoning_effort verbosity modalities audio response_format safety_identifier prompt_cache_key prompt_cache_retention ",
	segments.FormatAnthropic:       " max_tokens_to_sample stop_sequences thinking tool_choice anthropic_version anthropic_beta context_management output_config inference_geo speed ",
	segments.FormatGoogleAI:        googleSettings,
	segments.FormatVertex:          googleSettings,
	segments.FormatBedrock:         " inferenceConfig guardrailConfig performanceConfig requestMetadata serviceTier outputConfig additionalModelResponseFieldPaths textGenerationConfig max_gen_len ",
	segments.FormatOllama:          " options keep_alive think format raw truncate dimensions ",
	"huggingface":                  " parameters options ",
	requestFilterFormatOpenAIInput: " encoding_format dimensions n best_of echo logprobs frequency_penalty presence_penalty logit_bias ",
	requestFilterFormatOpenAIResponses: " max_output_tokens store parallel_tool_calls tool_choice reasoning text truncation include background max_tool_calls top_logprobs" +
		" safety_identifier prompt_cache_key prompt_cache_retention ",
}

const googleSettings = " generationConfig generation_config safetySettings safety_settings labels taskType outputDimensionality "

// isSetting reports that the top-level field name is a setting of format or
// shape. Scripts never see one as a message, whatever it holds.
func isSetting(format, shape, name string) bool {
	return settingNames[""][name] || settingNames[format][name] || settingNames[shape][name]
}

// settingNames are the settings as sets.
var settingNames = func() map[string]map[string]bool {
	sets := make(map[string]map[string]bool, len(settings))
	for of, names := range settings {
		sets[of] = map[string]bool{}
		for _, name := range strings.Fields(names) {
			sets[of][name] = true
		}
	}
	return sets
}()

// promptFields returns the top-level fields of the body that may hold text for
// the model: those that are no settings of format or shape, and the settings
// that do, such as a JSON schema.
func promptFields(format, shape string, doc *segments.Doc) map[string]json.RawMessage {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(doc.Body(), &fields)
	maps.DeleteFunc(fields, func(name string, raw json.RawMessage) bool {
		if !isSetting(format, shape, name) {
			return false
		}
		var v any
		_ = json.Unmarshal(raw, &v)
		object, isObject := v.(map[string]any)
		switch name {
		case "format": // Ollama's: "json", or a schema
			return !isObject
		case "parameters": // Hugging Face's: numbers, or labels
			if !isObject && v != nil {
				return false
			}
			for _, e := range object {
				switch e.(type) {
				case string, []any, map[string]any:
					return false
				}
			}
		case "response_format":
			return onlyType(object) && !hasSchema(v)
		case "text", "output_config": // the Responses API's and Anthropic's
			answer, _ := object["format"].(map[string]any)
			return onlyType(answer) && !hasSchema(v)
		case "context_management":
			return knownContextManagement(v)
		}
		return !hasSchema(v)
	})
	return fields
}

// onlyType reports that the format of an answer is a type, and not what the
// answer must match.
func onlyType(format map[string]any) bool {
	for k, e := range format {
		if k != "type" && e != nil {
			return false
		}
	}
	return true
}

// contextManagementValue are the texts of an Anthropic context_management that
// are no text for the model.
var contextManagementValue = regexp.MustCompile(`^((clear_thinking|clear_tool_uses|compact)_\d{8}|input_tokens|tool_uses|thinking_turns|all)$`)

// knownContextManagement reports that v, an Anthropic context_management or a
// part of one, holds only the fields and values known here. A compaction's
// instructions are a prompt.
func knownContextManagement(v any) bool {
	switch v := v.(type) {
	case string:
		return contextManagementValue.MatchString(v)
	case []any:
		return !slices.ContainsFunc(v, func(e any) bool { return !knownContextManagement(e) })
	case map[string]any:
		for k, e := range v {
			switch k {
			case "edits", "type", "trigger", "keep", "value", "clear_at_least", "clear_tool_inputs", "pause_after_compaction":
				if !knownContextManagement(e) {
					return false
				}
			case "instructions":
				if e != nil && e != "" {
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}

// hasSchema reports a member of v, at any depth, that is a schema by its name,
// as an object or as text: its descriptions are text for the model.
func hasSchema(v any) bool {
	switch v := v.(type) {
	case []any:
		return slices.ContainsFunc(v, hasSchema)
	case map[string]any:
		for k, e := range v {
			name := strings.ToLower(k)
			switch e := e.(type) {
			case string:
				if e != "" && strings.HasSuffix(name, "schema") {
					return true
				}
			case []any, map[string]any:
				if strings.Contains(name, "schema") || hasSchema(e) {
					return true
				}
			}
		}
	}
	return false
}

var (
	// responsesText and openAIInputText are the strings that the extractors of
	// these formats read in a request of messages, or of plain inputs.
	responsesText   = regexp.MustCompile(`^/(instructions|input|input/\d+/content(/\d+/text)?)$`)
	openAIInputText = regexp.MustCompile(`^/(input|prompt|suffix)(/\d+)?$`)
	mediaMIME       = regexp.MustCompile(`^(image|audio|video)/[\w.+-]+$`)
	// mediaAddress is where media is: elsewhere, or in the address itself, which
	// then says what it is. Some vendors read a PDF that is sent as an image.
	mediaAddress = regexp.MustCompile(`(?i)^((https?|gs|s3)://|data:(image|audio|video)/[\w.+-]+[;,])`)
)

// The strings of knownMembers that are not a list of keywords.
const (
	isText    = "text"  // text for the model: a script must have been shown it
	isEmpty   = ""      // seen only when it holds nothing
	isMIME    = "mime"  // an image's, audio's or video's type
	isMedia   = "media" // the image, audio or video, or its id: no address
	isAddress = "address"
	isID      = "id"
)

const (
	roles      = "system|developer|user|assistant|model|tool|function"
	imageTypes = "image|image_url|input_image|input_audio"
)

// knownMembers are the members of a request that hold its messages, by place,
// and the strings each may hold. "[]" is an element of a list, and places
// names the parts that formats share. Any other member, whatever it holds,
// is one that scripts don't see.
var knownMembers = map[string]string{
	"/prompt": isText, "/prompt[]": isText, "/suffix": isText, "/images": isEmpty, "/images[]": isText, // Ollama's scripts see them
	"/input": isText, "/input[]": isText, "/inputs": isText, "/inputs[]": isText, "/inputText": isText,
	"/system": isText, "/instructions": isText, "/system_instruction": isText, "/systemInstruction": isEmpty,
	"/messages": isEmpty, "/contents": isEmpty,
	"/tools": isEmpty, "/functions": isEmpty, "/function_call": isEmpty, "/toolConfig": isEmpty, "/tool_config": isEmpty, "/mcp_servers": isEmpty,
	"/previous_response_id": isEmpty, "/conversation": isEmpty, "/container": isEmpty, "/cachedContent": isEmpty, "/context": isEmpty, "/template": isEmpty,

	"message/role": roles, "message/content": isText, "message/parts": isEmpty,
	"message/refusal": isEmpty, "message/audio": isEmpty, "message/function_call": isEmpty, "message/tool_calls": isEmpty, "message/annotations": isEmpty,
	"item/role": roles, "item/content": isText, "item/type": "message", "item/id": isID, // any other type is a call, an output, reasoning
	"item/status": "completed|in_progress|incomplete", "item/phase": "commentary|final_answer",

	"part/type": "text|input_text|output_text|" + imageTypes, "part/text": isText,
	"part/annotations": isEmpty, "part/citations": isEmpty, "part/logprobs": isEmpty,
	"part/cache_control": isEmpty, "part/cache_control/type": "ephemeral", "part/cache_control/ttl": "5m|1h",
	"part/cachePoint/type": "default", "part/cachePoint/ttl": "5m|1h",
	"part/image_url": isAddress, "part/image_url/url": isAddress, "part/image_url/detail": "auto|low|high|original", "part/detail": "auto|low|high|original", "part/file_id": isMedia,
	"part/source/type": "base64|url|file", "part/source/media_type": isMIME, "part/source/data": isMedia, "part/source/url": isAddress, "part/source/file_id": isMedia,
	"part/input_audio/data": isMedia, "part/input_audio/format": "wav|mp3",
	"part/image/format": "png|jpeg|gif|webp", "part/image/source/bytes": isMedia, "part/image/source/s3Location/uri": isAddress,
	"part/video/format": "mkv|mov|mp4|webm|flv|mpeg|mpg|wmv|three_gp", "part/video/source/bytes": isMedia, "part/video/source/s3Location/uri": isAddress,
	"part/inlineData/mimeType": isMIME, "part/inlineData/data": isMedia, "part/inline_data/mime_type": isMIME, "part/inline_data/data": isMedia,
	"part/fileData/mimeType": isMIME, "part/fileData/fileUri": isAddress, "part/file_data/mime_type": isMIME, "part/file_data/file_uri": isAddress,
}

// places are the objects whose members knownMembers lists under one name.
var places = map[string]string{
	"/messages[]": "message", "/contents[]": "message", "/contents": "message", "/systemInstruction": "message", "/system_instruction": "message",
	"/input[]":  "item",
	"/system[]": "part", "message/content[]": "part", "item/content[]": "part", "message/parts[]": "part", "message/parts": "part",
}

// readsWhole reports whether everything in the body is accounted for: each
// field is a setting without text for the model, or holds only knownMembers,
// with the strings they may hold.
func readsWhole(format, shape string, doc *segments.Doc, read func(path string) bool) bool {
	// at is the path of v as knownMembers has it.
	var whole func(path, at string, v any) bool
	whole = func(path, at string, v any) bool {
		values, known := knownMembers[at]
		switch v := v.(type) {
		case nil:
			return known
		case string:
			switch {
			case !known || v == "":
				return known
			case values == isText:
				return read(path)
			case values == isMIME:
				return mediaMIME.MatchString(v)
			case values == isAddress:
				return mediaAddress.MatchString(v)
			case values == isMedia:
				return !strings.Contains(v, ":")
			}
			return values == isID || slices.Contains(strings.Split(values, "|"), v)
		case []any:
			for i, e := range v {
				if !whole(path+"/"+strconv.Itoa(i), at+"[]", e) {
					return false
				}
			}
			return len(v) > 0 || known
		case map[string]any:
			if place := places[at]; place != "" {
				at = place
			}
			if at == "part" && !mediaIsNamed(v) {
				return false
			}
			for k, e := range v {
				if strings.ContainsAny(k, "/[]") || !whole(path+"/"+k, at+"/"+k, e) {
					return false
				}
			}
			return len(v) > 0
		}
		return false // a number or a boolean
	}
	fields := promptFields(format, shape, doc)
	names := slices.SortedFunc(maps.Keys(fields), func(a, b string) int { return len(fields[a]) - len(fields[b]) })
	for _, name := range names { // the messages, which take the longest, last
		if isSetting(format, shape, name) || strings.ContainsAny(name, "/[]") {
			return false // a setting that holds text for the model
		}
		var v any
		if json.Unmarshal(fields[name], &v) != nil || !whole("/"+name, "/"+name, v) {
			return false
		}
	}
	return true
}

// mediaIsNamed reports that a content part says of the data in it that it is
// an image, audio or video. The model reads the text of documents and files.
func mediaIsNamed(part map[string]any) bool {
	for k, v := range part {
		switch k {
		case "source", "image_url", "input_audio", "file_id":
			typ, _ := part["type"].(string)
			if typ == "" || !slices.Contains(strings.Split(imageTypes, "|"), typ) {
				return false
			}
		case "inlineData", "inline_data", "fileData", "file_data":
			data, _ := v.(map[string]any)
			camel, _ := data["mimeType"].(string)
			snake, _ := data["mime_type"].(string)
			if camel+snake == "" {
				return false
			}
		}
	}
	return true
}

// errNotInPlace says that returned messages don't match the view one to one,
// or change a message that has no text to change.
var errNotInPlace = errors.New("the messages can't be written back in place")

// changed reports whether messages differ from the ones a script got.
func (v *scriptMessages) changed(messages []map[string]interface{}) bool {
	return !slices.EqualFunc(v.messages, messages, func(m scriptMessage, out map[string]interface{}) bool {
		return out["role"] == scriptRoleName(m.role) && out["content"] == m.text
	})
}

// usesMessages reports whether a script's messages count, and not its payload.
// A new payload counts beside messages that change nothing, or that the
// format's extractor doesn't find (found false): scripts got none there, so
// their payload was used.
func (v *scriptMessages) usesMessages(out *scripting.ScriptOutput, body []byte, found bool) bool {
	newPayload := out.Payload != "" && out.Payload != string(body)
	return len(out.Messages) > 0 && (!newPayload || found && v.changed(out.Messages))
}

// apply writes the messages a script returned back into body, which v was read
// from. Only changed texts are replaced; every other byte stays. The error is
// errNotInPlace when the messages are not v's, one for one with the same roles.
func (v *scriptMessages) apply(messages []map[string]interface{}, body []byte) ([]byte, error) {
	if len(messages) != len(v.messages) {
		return nil, errNotInPlace
	}
	var edits []segments.Edit
	search := maxSearch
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
		e, err := m.editLeaves(text, v.doc, &search)
		if err != nil {
			return nil, err
		}
		edits = append(edits, e...)
	}
	if len(edits) == 0 {
		return body, nil
	}
	out, err := v.doc.Apply(edits)
	if err != nil {
		return nil, err
	}
	return out.Body(), nil
}

// rebuild is what happens to messages apply can't write back: the body is
// rebuilt from them by the reconstructor of its shape, which keeps only roles
// and texts. A prompt has no messages to rebuild, so its body stays as it is.
func (v *scriptMessages) rebuild(reg *MessageReconstructorRegistry, messages []map[string]interface{}, body []byte) ([]byte, error) {
	switch v.shape {
	case "":
		return body, nil
	case requestFilterFormatOpenAIDecisions, requestFilterFormatSystemOne:
		var err error
		if messages, err = v.withoutAdded(messages); err != nil {
			return nil, err
		}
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

// withoutAdded leaves out the user messages that a script added to those of a
// decision request, which has one: the evidence. An unchanged evidence is left
// out too, so that it stays as the client wrote it. When it changed, and there
// are several messages it can be now, the edit has no safe way into the body.
func (v *scriptMessages) withoutAdded(messages []map[string]interface{}) ([]map[string]interface{}, error) {
	evidence := slices.IndexFunc(v.messages, func(m scriptMessage) bool { return m.role == llms.ChatMessageTypeHuman })
	users, kept := 0, evidence < 0
	others := make([]map[string]interface{}, 0, len(messages))
	for _, m := range messages {
		if m["role"] != "user" && m["role"] != "human" {
			others = append(others, m)
			continue
		}
		users++
		kept = kept || m["content"] == v.messages[evidence].text
	}
	switch {
	case kept: // also when it is there beside a changed one: the script returned it
		return others, nil
	case users > 1:
		return nil, errEditLost(evidence)
	}
	return messages, nil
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
// several parts changes that part, and changes inside several parts change
// each. Where the old parts end in text is not known otherwise: it goes into
// the first text part and the others are removed, as some vendors refuse an
// empty part.
func (m scriptMessage) editLeaves(text string, doc *segments.Doc, search *int) ([]segments.Edit, error) {
	switch len(m.leaves) {
	case 0:
		return nil, errNotInPlace
	case 1:
		return []segments.Edit{{Path: m.leaves[0].Path, Old: m.text, New: text}}, nil
	}
	// How much of the start and of the end is as it was.
	head, tail, short := 0, 0, min(len(text), len(m.text))
	for head < short && text[head] == m.text[head] {
		head++
	}
	for tail < short && text[len(text)-1-tail] == m.text[len(m.text)-1-tail] {
		tail++
	}
	before := 0
	for _, l := range m.leaves {
		after := len(m.text) - before - len(l.Text)
		if before <= head && after <= tail && len(text) > before+after {
			return []segments.Edit{{Path: l.Path, Old: l.Text, New: text[before : len(text)-after]}}, nil
		}
		before += len(l.Text)
	}
	if texts := m.split(text, search); texts != nil {
		edits := make([]segments.Edit, len(texts))
		for i, l := range m.leaves {
			edits[i] = segments.Edit{Path: l.Path, Old: l.Text, New: texts[i]}
		}
		return edits, nil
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

// maxSearch is how much text split may search for all messages of a request:
// the parts of each message times the length of its text.
const maxSearch = 1 << 26

// split cuts text where the message's parts met, which it finds by the
// characters on both sides, or on one. nil when it can't, or a part is empty,
// or the search would take more than is left of the request's maxSearch.
func (m scriptMessage) split(text string, search *int) []string {
	cost := len(m.leaves) * len(text)
	if cost > *search {
		return nil
	}
	*search -= cost
	var out []string
	for i := 1; i < len(m.leaves); i++ {
		left, right := m.leaves[i-1].Text, m.leaves[i].Text
		cut := -1
		for n := 16; n >= 4 && cut < 0; n /= 2 {
			end, start := left[max(0, len(left)-n):], right[:min(n, len(right))]
			if k := strings.Index(text, end+start); k >= 0 {
				cut = k + len(end)
			} else if k := strings.Index(text, end); k >= 0 {
				cut = k + len(end)
			} else {
				cut = strings.Index(text, start)
			}
		}
		if cut <= 0 || cut >= len(text) {
			return nil
		}
		out, text = append(out, text[:cut]), text[cut:]
	}
	return append(out, text)
}
