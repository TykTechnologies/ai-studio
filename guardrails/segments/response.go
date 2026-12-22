package segments

import (
	"fmt"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
)

// FormatOpenAIResponses is the OpenAI Responses API (POST /v1/responses),
// whose requests the proxy reads with an extractor of its own; this package
// reads only its tool calls and its goal.
const FormatOpenAIResponses = "openai_responses"

// ResponseToolCalls returns the tool calls in a buffered (non-streamed)
// response body in format, one unit each (Role assistant, Kind tool_call,
// the tool's name and call id, the arguments as Text), in body order:
//
//   - OpenAI chat completions: choices[].message.tool_calls and the legacy
//     function_call; Ollama: message.tool_calls (arguments an object);
//   - Anthropic (and an Anthropic body on Bedrock InvokeModel): content[]
//     tool_use, server_tool_use and mcp_tool_use blocks;
//   - Google AI / Vertex: candidates[].content.parts[].functionCall, in
//     either spelling (a part with both holds two calls);
//   - Bedrock Converse: output.message.content[].toolUse;
//   - OpenAI Responses: output[] tool call items (ResponsesItemCalls).
//
// An object that repeats a key is read, not refused (parseResponseTree); a
// call that parsers read differently (readings) is returned each way, the
// others after all calls of the first.
// A body that is not a JSON object is ErrUnrecognisedBody; a format with no
// tool calls (or one this package does not know) returns none.
func ResponseToolCalls(format string, body []byte) ([]Unit, error) {
	root, how, err := parseResponseTree(body)
	if err != nil {
		return nil, err
	}
	if root.kind != nodeObject {
		return nil, fmt.Errorf("%w: not a JSON object", ErrUnrecognisedBody)
	}
	var calls []Unit
	seen := map[callKey]bool{}
	eachReading(how, func(reading) {
		units := responseToolCalls(format, body, root)
		for i := range units {
			if k := keyOf(&units[i]); !seen[k] {
				seen[k] = true
				units[i].Index = len(calls)
				calls = append(calls, units[i])
			}
		}
	})
	return calls, nil
}

// callKey is what tells two readings of a tool call apart (eachReading).
type callKey struct{ path, id, name, text string }

func keyOf(u *Unit) callKey { return callKey{u.Path, u.ToolCallID, u.ToolName, u.Text} }

func responseToolCalls(format string, body []byte, root *node) []Unit {
	x := newExtraction(body)
	x.opts.ToolCalls = true
	x.enter(0)
	format = strings.ToLower(format)
	if format == FormatOpenAI && root.get("choices") == nil && root.get("output").is(nodeArray) {
		// A Responses API body reached under the vendor's name (a batch
		// results line).
		format = FormatOpenAIResponses
	}
	switch format {
	case FormatOpenAI, FormatOllama:
		for i, c := range root.get("choices").elems() {
			x.openAIResponseMessage(c.get("message"), pointer(pointerIndex("/choices", i), "message"))
		}
		x.openAIResponseMessage(root.get("message"), "/message")
	case FormatAnthropic:
		x.anthropicResponseBlocks(root.get("content"), "/content")
	case FormatBedrock:
		if root.get("content") != nil {
			x.anthropicResponseBlocks(root.get("content"), "/content")
			break
		}
		for k, b := range root.get("output").get("message").get("content").elems() {
			if use := b.get("toolUse"); use.is(nodeObject) {
				path := pointer(pointerIndex("/output/message/content", k), "toolUse")
				x.toolCall(use.get("input"), pointer(path, "input"), use.get("toolUseId"), use.get("name"))
			}
		}
	case FormatGoogleAI, FormatVertex:
		for i, c := range root.get("candidates").elems() {
			partsPath := pointer(pointer(pointerIndex("/candidates", i), "content"), "parts")
			for k, part := range c.get("content").get("parts").elems() {
				// Clients differ in the spelling they read, so a part with
				// both is no reason to leave its calls unread.
				for _, key := range []string{"functionCall", "function_call"} {
					if fc := part.get(key); fc.is(nodeObject) {
						path := pointer(pointerIndex(partsPath, k), key)
						x.toolCall(fc.get("args"), pointer(path, "args"), fc.get("id"), fc.get("name"))
					}
				}
			}
		}
	case FormatOpenAIResponses:
		for i, item := range root.get("output").elems() {
			x.responsesOutputCall(item, pointerIndex("/output", i))
		}
	}
	x.finish()
	return x.result()
}

// responsesCallArgs names the member that holds a Responses tool call's
// arguments, for the item types that have one. The other call types keep
// theirs in members of their own (a shell call's action, a patch's
// operation), and are read whole.
var responsesCallArgs = map[string]string{
	"function_call":        "arguments",
	"mcp_call":             "arguments",
	"mcp_approval_request": "arguments",
	"tool_search_call":     "arguments",
	"custom_tool_call":     "input",
}

// responsesVendorCalls are the built-in tools OpenAI has run by the time the
// item arrives. They are not read as tool calls, so a guardrail's
// tool_calls.scan does not cover them: the client runs nothing, and refusing
// the answer would not stop the call. A type that is not known here is read.
var responsesVendorCalls = map[string]bool{
	"web_search_call": true, "file_search_call": true,
	"code_interpreter_call": true, "image_generation_call": true,
}

// ResponsesCallType reports whether an item type of a Responses output is a
// tool call of any kind: an answer that holds one is an answer, with or
// without text.
func ResponsesCallType(typ string) bool {
	return strings.HasSuffix(typ, "_call") || typ == "mcp_approval_request"
}

// ResponsesScannedCall reports whether an item type of a Responses output is
// a tool call that guardrails read: every call type, those added to the API
// later too, except the tools OpenAI has already run
// (responsesVendorCalls).
func ResponsesScannedCall(typ string) bool {
	return ResponsesCallType(typ) && !responsesVendorCalls[typ]
}

// ResponsesItemCall is a tool call read from an item of a Responses output.
type ResponsesItemCall struct {
	Unit
	// ItemID is the item's own id, by which a stream's events name it.
	ItemID string
	// Reading is the way of reading the item that gave this call, below
	// Readings: 0 is how most clients do.
	Reading int
}

// ResponsesItemCalls returns the tool call in the output item of a streamed
// Responses event, as ResponseToolCalls reads it from the whole body: none
// for an item that is not a scanned call (ResponsesScannedCall), more than one
// when parsers read it differently (readings).
func ResponsesItemCalls(event []byte) []ResponsesItemCall {
	root, how, err := parseResponseTree(event)
	if err != nil {
		return nil
	}
	var calls []ResponsesItemCall
	eachReading(how, func(r reading) {
		x := newExtraction(event)
		x.opts.ToolCalls = true
		x.enter(0)
		item := root.get("item")
		x.responsesOutputCall(item, "/item")
		x.finish()
		for _, u := range x.result() {
			if !slices.ContainsFunc(calls, func(c ResponsesItemCall) bool { return keyOf(&u) == keyOf(&c.Unit) }) {
				u.Index = len(calls)
				calls = append(calls, ResponsesItemCall{Unit: u, ItemID: x.str(item.get("id")), Reading: int(r)})
			}
		}
	})
	return calls
}

// responsesOutputCall adds the tool call in an item of a Responses output,
// if it is one. Its text is the arguments where the type has them
// (responsesCallArgs), else the item's members other than its type, ids and
// status, as JSON. The id is the one the call is answered by: call_id, or
// the item's id.
func (x *extraction) responsesOutputCall(item *node, path string) {
	typ := x.str(item.get("type"))
	if !ResponsesScannedCall(typ) {
		return
	}
	id := x.str(item.get("call_id"))
	if id == "" {
		id = x.str(item.get("id"))
	}
	name := x.str(item.get("name"))
	switch typ {
	case "function_call", "custom_tool_call", "mcp_call", "mcp_approval_request":
	default:
		if name == "" {
			name = strings.TrimSuffix(typ, "_call")
		}
	}
	if member, ok := responsesCallArgs[typ]; ok {
		x.namedToolCall(item.get(member), pointer(path, member), id, name)
		return
	}
	u := x.open(path, wholeNone, guardrails.Segment{
		Role: guardrails.RoleAssistant, Kind: guardrails.KindToolCall, ToolName: name, ToolCallID: id,
	})
	x.detect(u, x.callMembers(item))
}

// callMembers is a call item as JSON without the members that only label
// it. The values are as sent.
func (x *extraction) callMembers(item *node) string {
	var b strings.Builder
	b.WriteByte('{')
	for i, k := range item.keys {
		v := item.vals[i]
		switch k {
		case "type", "id", "call_id", "status":
			if v.is(nodeString) || x.isNull(v) {
				continue
			}
		}
		if b.Len() > 1 {
			b.WriteByte(',')
		}
		key, _ := EncodeJSON(k) // a string always encodes
		b.WriteString(key)
		b.WriteByte(':')
		b.Write(x.body[v.start:v.end])
	}
	b.WriteByte('}')
	return b.String()
}

func (x *extraction) openAIResponseMessage(m *node, path string) {
	if !m.is(nodeObject) {
		return
	}
	for j, call := range m.get("tool_calls").elems() {
		fnPath := pointer(pointerIndex(pointer(path, "tool_calls"), j), "function")
		fn := call.get("function")
		x.toolCall(fn.get("arguments"), pointer(fnPath, "arguments"), call.get("id"), fn.get("name"))
	}
	if fc := m.get("function_call"); fc.is(nodeObject) {
		x.toolCall(fc.get("arguments"), pointer(pointer(path, "function_call"), "arguments"), nil, fc.get("name"))
	}
}

func (x *extraction) anthropicResponseBlocks(n *node, path string) {
	for k, b := range n.elems() {
		switch x.str(b.get("type")) {
		case "tool_use", "server_tool_use", "mcp_tool_use":
			bp := pointerIndex(path, k)
			x.toolCall(b.get("input"), pointer(bp, "input"), b.get("id"), b.get("name"))
		}
	}
}

// Goal is the context of the tool calls a model makes in answer to the
// request body in format: its latest user text and its system prompt, each
// clipped (guardrails.ClipContext). Formats this package reads give their
// units' text; a Responses request its instructions and the text of its
// user messages. An unreadable body has no goal.
func Goal(format string, body []byte) guardrails.SegmentContext {
	if strings.ToLower(format) == FormatOpenAIResponses {
		return responsesGoal(body)
	}
	units, err := ExtractUnits(format, body)
	if err != nil {
		return guardrails.SegmentContext{}
	}
	var system []string
	user := ""
	for _, u := range units {
		switch {
		case u.Role == guardrails.RoleSystem && u.Text != "":
			system = append(system, u.Text)
		case u.Role == guardrails.RoleUser && u.Kind == guardrails.KindText && strings.TrimSpace(u.Text) != "":
			user = u.Text
		}
	}
	return guardrails.SegmentContext{UserGoal: guardrails.ClipContext(user), System: guardrails.ClipContext(strings.Join(system, "\n\n"))}
}

// responsesGoal reads a Responses request's instructions and its latest user
// text: input as a string, or the last user message of input[] (a string, or
// its input_text parts).
func responsesGoal(body []byte) guardrails.SegmentContext {
	root, err := parseTree(body)
	if err != nil || root.kind != nodeObject {
		return guardrails.SegmentContext{}
	}
	x := newExtraction(body)
	goal := guardrails.SegmentContext{System: guardrails.ClipContext(x.str(root.get("instructions")))}
	in := root.get("input")
	if in.is(nodeString) {
		goal.UserGoal = guardrails.ClipContext(x.str(in))
		return goal
	}
	for _, item := range in.elems() {
		role := x.str(item.get("role"))
		typ := x.str(item.get("type"))
		if (typ != "" && typ != "message") || (role != "user" && role != "") {
			if role == "system" || role == "developer" {
				goal.System = guardrails.ClipContext(strings.TrimSpace(goal.System + "\n\n" + responsesText(x, item.get("content"))))
			}
			continue
		}
		if text := responsesText(x, item.get("content")); strings.TrimSpace(text) != "" {
			goal.UserGoal = guardrails.ClipContext(text)
		}
	}
	return goal
}

// responsesText is a Responses message content's text: a string, or its
// text parts joined.
func responsesText(x *extraction, content *node) string {
	if content.is(nodeString) {
		return x.str(content)
	}
	var parts []string
	for _, p := range content.elems() {
		if t := x.str(p.get("text")); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, "\n")
}
