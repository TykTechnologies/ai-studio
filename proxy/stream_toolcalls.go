package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/guardrails/segments"
	"github.com/TykTechnologies/midsommar/v2/models"
	ledgercapture "github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
	"github.com/TykTechnologies/midsommar/v2/pkg/streamtools"
	"github.com/TykTechnologies/midsommar/v2/scripting"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// Streamed tool calls are held until they are classified, when a response
// guardrail on the LLM scans tool calls (and only then: otherwise a stream
// is not touched). Text before a call streams as usual. From the moment a
// call opens, every event is held, in order, so the client never sees a
// later block, a finish reason or a usage event ahead of the call. When no
// call is open any more, the calls held are classified together, as tool
// call segments with the request's goal: clean, the held events are
// released byte for byte; flagged under block, they are never sent and the
// stream ends with the vendor's error event. A call larger than
// maxHeldCallBytes, or held longer than maxHoldDuration, is unscanned: the
// filter's tool-call action applies to it.

// The bounds of a hold; variables so tests can lower them.
var (
	maxHeldCallBytes = 1 << 20
	maxHoldDuration  = 30 * time.Second
)

// heldCall is one tool call assembled from its events.
type heldCall struct {
	id, name string
	args     strings.Builder
	open     bool
}

// toolCallHold assembles and holds a stream's tool calls.
type toolCallHold struct {
	dialect  streamDialect
	calls    []*heldCall
	byKey    map[callKey]*heldCall
	chat     streamtools.Assembler[*heldCall]
	openChat int
	queue    []byte
	holding  bool
	since    time.Time
	// overflow is why the held calls cannot be scanned (size, time or conflicting identity).
	overflow string
}

func newToolCallHold(d streamDialect) *toolCallHold {
	return &toolCallHold{dialect: d, byKey: map[callKey]*heldCall{}}
}

// callKey names a call within its stream: by an id or index of the vendor's
// or, when at is set, by an item's position in a Responses output. An id the
// vendor chose is never taken for a position, whatever it says.
type callKey struct {
	name string
	at   bool
	// reading is the way of reading the item that gave the call
	// (responsesCallOps).
	reading int
}

// named is the key of a call the vendor names s.
func named(s string) callKey { return callKey{name: s} }

// callOp is what an event does to a call.
type callOp struct {
	// Only chat completions can reuse a tool index within the same choice.
	chat, endChoice bool
	index           streamtools.Index
	choice          int
	typ             string
	id, name, args  string
	key             callKey
	// alt is a second key of the same call, or empty (responsesKeyed).
	alt         callKey
	start, stop bool
	// whole: args are the call's complete arguments (replacing any).
	whole bool
}

// observe takes one whole event. It returns the bytes to send now (the
// event itself when nothing is held) and whether the held calls are ready
// to classify: no call is open any more, or a bound was exceeded.
func (h *toolCallHold) observe(ev streamEvent) (release []byte, ready bool) {
	ops, closeAll := h.dialect.callOps(ev)
	// Only a start opens a call; an op for a block that is not a held call
	// (a text block's stop) is not one.
	known := ops[:0]
	starts := false
	for _, op := range ops {
		// Identity can follow arguments on chat streams. Hold the first
		// fragment even if it only carries the type or arguments.
		if op.chat {
			op.start = true
		}
		if op.endChoice || op.start || h.call(op) != nil {
			known = append(known, op)
			starts = starts || op.start
		}
	}
	ops = known
	if !h.holding && !starts {
		return ev.raw, false
	}
	if !h.holding {
		h.holding, h.since = true, time.Now()
	}
	h.queue = append(h.queue, ev.raw...)
	for _, op := range ops {
		if op.endChoice {
			h.chat.FinishChoice(op.choice, func(c *heldCall) { c.open = false; h.openChat-- })
			if fc := h.byKey[op.key]; fc != nil {
				fc.open = false
			}
			continue
		}
		if op.chat {
			call, err := h.chat.Add(op.choice, op.index, streamtools.Fragment{ID: op.id, Name: op.name, Type: op.typ, Arguments: op.args})
			if err != nil {
				h.overflow = "identity"
				if err == streamtools.ErrTooManyCalls || err == streamtools.ErrTooMuchData {
					h.overflow = "size"
				}
				if len(h.calls) == 0 {
					h.calls = append(h.calls, &heldCall{id: op.id, name: op.name})
				}
				return nil, true
			}
			if call == nil {
				continue
			}
			if call.Value == nil {
				call.Value = &heldCall{open: true}
				h.openChat++
				h.calls = append(h.calls, call.Value)
			}
			c := call.Value
			c.id, c.name = call.ID, call.Name
			c.args.WriteString(op.args)
			if c.args.Len() > maxHeldCallBytes {
				h.overflow = "size"
			}
			continue
		}
		c := h.call(op)
		if c == nil || (op.start && !c.open) {
			c = &heldCall{open: true}
			h.byKey[op.key] = c
			if op.alt != (callKey{}) {
				h.byKey[op.alt] = c
			}
			h.calls = append(h.calls, c)
		}
		if op.id != "" {
			c.id = op.id
		}
		if op.name != "" {
			c.name = op.name
		}
		switch {
		case op.whole && op.args == "{}" && c.args.Len() > 0:
			// Completed without arguments: those that came in deltas count.
		case op.whole:
			c.args.Reset()
			fallthrough
		default:
			c.args.WriteString(op.args)
		}
		if c.args.Len() > maxHeldCallBytes {
			h.overflow = "size"
		}
		if op.stop {
			c.open = false
		}
	}
	if closeAll {
		h.openChat = 0
		for _, c := range h.calls {
			c.open = false
		}
	}
	if time.Since(h.since) > maxHoldDuration {
		h.overflow = "time"
	}
	return nil, h.overflow != "" || !h.anyOpen()
}

// call is the held call op is about, or nil. An item that has an id is never
// taken for another at the same position.
func (h *toolCallHold) call(op callOp) *heldCall {
	if c := h.byKey[op.key]; c != nil || op.alt == (callKey{}) || op.start {
		return c
	}
	return h.byKey[op.alt]
}

func (h *toolCallHold) anyOpen() bool {
	if h.openChat > 0 {
		return true
	}
	for _, c := range h.calls {
		if c.open {
			return true
		}
	}
	return false
}

// take returns the held events and calls and starts holding afresh.
func (h *toolCallHold) take() ([]byte, []*heldCall, string) {
	q, calls, overflow := h.queue, h.calls, h.overflow
	h.queue, h.calls, h.overflow, h.holding = nil, nil, "", false
	h.byKey = map[callKey]*heldCall{}
	h.openChat = 0
	h.chat = streamtools.Assembler[*heldCall]{Limit: h.chat.Limit}
	return q, calls, overflow
}

// chatStreamChoice is decoded identically for inspection and trace capture.
type chatStreamChoice struct {
	Index streamtools.Index `json:"index"`
	Delta struct {
		ToolCalls []struct {
			Index    streamtools.Index `json:"index"`
			Type     string            `json:"type"`
			ID       string            `json:"id"`
			Function struct {
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
		FunctionCall *struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function_call"`
	} `json:"delta"`
	FinishReason *string `json:"finish_reason"`
}

// callOps reads the tool call parts of an event. closeAll reports an event
// that ends every open call (a finish reason, the end of the stream).
func (d streamDialect) callOps(ev streamEvent) (ops []callOp, closeAll bool) {
	data := strings.TrimSpace(string(ev.data))
	if data == "[DONE]" {
		return nil, true
	}
	if d == "bedrock" {
		return bedrockCallOps(ev)
	}
	if !strings.HasPrefix(data, "{") {
		return nil, false
	}
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(data), &m) != nil {
		return nil, false
	}
	str := func(raw json.RawMessage) string {
		var s string
		_ = json.Unmarshal(raw, &s)
		return s
	}
	typ := str(m["type"])

	if strings.HasPrefix(typ, "response.") {
		// OpenAI Responses.
		at := string(m["output_index"])
		switch typ {
		case "response.output_item.added", "response.output_item.done":
			ops = append(ops, responsesCallOps(ev.data, typ == "response.output_item.done", at)...)
		case "response.completed", "response.incomplete", "response.failed":
			return ops, true
		default:
			// A call's arguments, whatever its type: function_call_arguments,
			// custom_tool_call_input, shell_call_command... Those of an item
			// that is not held are not a held call's (observe).
			if strings.HasSuffix(typ, ".delta") && strings.Contains(typ, "_call") {
				op := callOp{args: str(m["delta"])}
				for r := range segments.Readings {
					ops = append(ops, responsesKeyed(op, str(m["item_id"]), at, r))
				}
			}
		}
		return ops, false
	}

	switch d {
	case "anthropic":
		var idx struct {
			Index int `json:"index"`
		}
		_ = json.Unmarshal([]byte(data), &idx)
		key := named("b" + strconv.Itoa(idx.Index))
		switch typ {
		case "content_block_start":
			var b struct {
				Type, ID, Name string
				Input          json.RawMessage
			}
			_ = json.Unmarshal(m["content_block"], &b)
			if b.Type == "tool_use" || b.Type == "server_tool_use" || b.Type == "mcp_tool_use" {
				op := callOp{key: key, id: b.ID, name: b.Name, start: true}
				if in := strings.TrimSpace(string(b.Input)); in != "" && in != "{}" {
					op.args = in
				}
				ops = append(ops, op)
			}
		case "content_block_delta":
			var dl struct {
				Type        string `json:"type"`
				PartialJSON string `json:"partial_json"`
			}
			_ = json.Unmarshal(m["delta"], &dl)
			if dl.Type == "input_json_delta" {
				ops = append(ops, callOp{key: key, args: dl.PartialJSON})
			}
		case "content_block_stop":
			ops = append(ops, callOp{key: key, stop: true})
		case "message_stop":
			return ops, true
		}
		return ops, false
	case "google_ai", "vertex":
		// Each event holds whole calls, read as in a whole answer.
		units, _ := segments.ResponseToolCalls(segments.FormatGoogleAI, ev.data)
		for i := range units {
			u := &units[i]
			ops = append(ops, callOp{key: named(fmt.Sprintf("g%p", u)), id: u.ToolCallID, name: u.ToolName, args: u.Text, start: true, whole: true, stop: true})
		}
		return ops, false
	}

	// OpenAI chat completions (and Ollama's OpenAI-compatible endpoint),
	// then Ollama's native message.tool_calls (whole calls).
	if raw, ok := m["choices"]; ok {
		var choices []chatStreamChoice
		_ = json.Unmarshal(raw, &choices)
		for _, ch := range choices {
			// Empty continuations carry no additional material to classify.
			for _, tc := range ch.Delta.ToolCalls {
				if tc.ID == "" && tc.Type == "" && tc.Function.Name == "" && tc.Function.Arguments == "" {
					continue
				}
				ops = append(ops, callOp{id: tc.ID, name: tc.Function.Name, args: tc.Function.Arguments,
					chat: true, choice: ch.Index.Value, index: tc.Index, typ: tc.Type,
					start: tc.ID != "" || tc.Function.Name != ""})
			}
			if fc := ch.Delta.FunctionCall; fc != nil {
				ops = append(ops, callOp{key: named(fmt.Sprintf("c%d.fn", ch.Index.Value)), name: fc.Name, args: fc.Arguments, start: fc.Name != ""})
			}
			if ch.FinishReason != nil && *ch.FinishReason != "" {
				ops = append(ops, callOp{endChoice: true, choice: ch.Index.Value, key: named(fmt.Sprintf("c%d.fn", ch.Index.Value))})
			}
		}
		return ops, closeAll
	}
	if raw, ok := m["message"]; ok {
		var msg struct {
			ToolCalls []struct {
				Function struct {
					Name      string          `json:"name"`
					Arguments json.RawMessage `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		}
		_ = json.Unmarshal(raw, &msg)
		for i, tc := range msg.ToolCalls {
			ops = append(ops, callOp{key: named(fmt.Sprintf("o%p.%d", &msg, i)), name: tc.Function.Name, args: string(tc.Function.Arguments), start: true, whole: true, stop: true})
		}
	}
	return ops, false
}

// responsesKeyed gives op the keys of an output item: its id, its position in
// the output, at, or both. An item's events name it by either (a shell call's
// deltas by position).
func responsesKeyed(op callOp, id, at string, reading int) callOp {
	op.key = callKey{name: id, reading: reading}
	if at != "" {
		op.alt = callKey{name: at, at: true, reading: reading}
		if id == "" {
			op.key = op.alt
		}
	}
	return op
}

// responsesCallOps reads the tool call in the output item an event opens or,
// when done, completes; none when the item is not a call the guardrails read.
// A completed item is a whole call, held even when nothing opened it. One that
// clients read differently, as when it repeats a key, is a call for each way of
// reading it (segments.ResponsesItemCalls). Each is held as a call of its own,
// which takes the item's deltas too and ends with the item, also when the
// completed item does not read that way any more.
func responsesCallOps(event []byte, done bool, at string) (ops []callOp) {
	calls := segments.ResponsesItemCalls(event)
	var read [segments.Readings]bool
	for _, c := range calls {
		read[c.Reading] = true
		op := callOp{id: c.ToolCallID, name: c.ToolName, args: c.Text, start: true, whole: done, stop: done}
		if !done && op.args == "{}" {
			op.args = "" // no arguments yet: they follow in deltas or in the completed item
		}
		ops = append(ops, responsesKeyed(op, c.ItemID, at, c.Reading))
	}
	for r := range read {
		if done && len(calls) > 0 && !read[r] {
			ops = append(ops, responsesKeyed(callOp{stop: true}, calls[0].ItemID, at, r))
		}
	}
	return ops
}

// bedrockCallOps reads a Converse stream event (named by its event type):
// contentBlockStart with a toolUse start opens a call, contentBlockDelta
// toolUse input adds to it, contentBlockStop closes it, messageStop ends
// every call.
func bedrockCallOps(ev streamEvent) ([]callOp, bool) {
	var e struct {
		Index int `json:"contentBlockIndex"`
		Start struct {
			ToolUse *struct {
				ToolUseID string `json:"toolUseId"`
				Name      string `json:"name"`
			} `json:"toolUse"`
		} `json:"start"`
		Delta struct {
			ToolUse *struct {
				Input string `json:"input"`
			} `json:"toolUse"`
		} `json:"delta"`
	}
	_ = json.Unmarshal(ev.data, &e)
	key := named("b" + strconv.Itoa(e.Index))
	switch ev.name {
	case "contentBlockStart":
		if tu := e.Start.ToolUse; tu != nil {
			return []callOp{{key: key, id: tu.ToolUseID, name: tu.Name, start: true}}, false
		}
	case "contentBlockDelta":
		if tu := e.Delta.ToolUse; tu != nil {
			return []callOp{{key: key, args: tu.Input}}, false
		}
	case "contentBlockStop":
		return []callOp{{key: key, stop: true}}, false
	case "messageStop":
		return nil, true
	}
	return nil, false
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// heldCallsBody re-encodes held calls as an OpenAI chat completion, the
// shape the response guardrails read tool calls from.
func heldCallsBody(calls []*heldCall) []byte {
	type fn struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	}
	type tc struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function fn     `json:"function"`
	}
	var tcs []tc
	for _, c := range calls {
		tcs = append(tcs, tc{ID: c.id, Type: "function", Function: fn{Name: c.name, Arguments: c.args.String()}})
	}
	b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "tool_calls": tcs}}}})
	return b
}

// classifyHeldCalls runs the LLM's response guardrails that scan tool calls
// over the held calls, with reqBody (in format) as their goal. overflow
// names a bound the calls exceeded; they are then unscanned, and blocked
// when a scanning guardrail's tool-call action is block.
func classifyHeldCalls(llm *models.LLM, svc services.ServiceInterface, calls []*heldCall, overflow string, reqBody []byte, format string, status int, r *http.Request) (bool, string, error) {
	if len(calls) == 0 {
		return false, "", nil
	}
	if overflow != "" {
		return unscannedHeldCalls(llm, calls, overflow, r)
	}
	return runResponseFilters(llm, svc, "", status, false, false, 0, "", r, &BufferedResponse{
		Body: heldCallsBody(calls), Format: "openai", RequestBody: reqBody, RequestFormat: format, ToolCallsOnly: true,
	})
}

// unscannedHeldCalls applies the scanning guardrails' tool-call action to
// calls that could not be scanned, and records it.
func unscannedHeldCalls(llm *models.LLM, calls []*heldCall, reason string, r *http.Request) (bool, string, error) {
	var names, refs []string
	for _, c := range calls {
		names = append(names, c.name)
		if ref := ledgercapture.Installed().ToolRef(c.id); ref != "" {
			refs = append(refs, ref)
		}
	}
	for _, f := range llm.Filters {
		if !f.ResponseFilter || !f.IsGuardrail() || !guardrails.ConfigScansToolCalls(f.Config) {
			continue
		}
		cfg, err := guardrails.ParseConfig(f.Config)
		if err == nil {
			cfg, err = guardrails.Normalize(cfg, true)
		}
		if err != nil {
			continue
		}
		// Alert is log for the traffic; unscanned calls raise no alert.
		action := guardrails.LogIfAlert(cfg.ActionFor(guardrails.KindToolCall))
		out := &scripting.ScriptOutput{Block: action == guardrails.ActionBlock, ComplianceEvents: []scripting.ComplianceEventOutput{{
			EventType:   "guardrail.unscanned",
			Severity:    map[bool]string{true: "critical", false: "warning"}[action == guardrails.ActionBlock],
			Description: fmt.Sprintf("guardrail %q (%s): %d streamed tool call(s) not scanned (held_call_%s); action %s", f.Name, cfg.Provider, len(calls), reason, action),
			Metadata: map[string]interface{}{
				"provider": cfg.Provider, "detector": "unscanned", "reason": "held_call_" + reason, "count": len(calls),
				"action": action, "kinds": []string{guardrails.KindToolCall}, "tool_names": names,
				scripting.FilterIDKey: f.ID, "request_id": filterRequestID(r),
			},
		}}}
		if len(refs) > 0 {
			out.ComplianceEvents[0].Metadata[models.ComplianceToolRefsKey] = refs
		}
		if f.LogOnly() {
			action, out = guardrails.ActionLog, scripting.NoteLogOnly(r.Context(), f, out)
		}
		scripting.RecordComplianceEvents(r.Context(), out, f.Name, "proxy_response", contextAppID(r), 0, llm.ID, string(llm.Vendor), "")
		recordFilterOutcome(r.Context(), f, out)
		if action == guardrails.ActionBlock {
			return true, cfg.BlockMessage, nil
		}
	}
	return false, "", nil
}
