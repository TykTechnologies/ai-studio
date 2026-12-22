package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/TykTechnologies/midsommar/v2/switches"
)

// How a stream ends when the gateway blocks it. Every format ends with its
// error event (errorEvent), which the vendor's SDK raises. Many coding agents
// do not take that as the end of an answer: they ask the model again, some
// without a limit, and each time is a paid call. So a format also gets the
// ending its clients do stop at. The block message is the only text added.
//
// No ending completes a tool call the client has only a part of: an agent
// might run a command cut short. That happens only when no guardrail scans
// tool calls, which holds them until they are whole. A few clients then ask
// again as before, Claude Code twice.

// blockText is a filter's block message as the client reads it.
func blockText(msg string) string { return "Response blocked by filter: " + msg }

// streamSoFar is what has come of a stream when the gateway blocks it.
type streamSoFar struct {
	// first is the data of the event that announced the answer, and sequence
	// the highest sequence number of an OpenAI Responses stream's events.
	first    []byte
	sequence int64
	// typed: the events name their type, so they are not Gemini's.
	typed bool
	// answered: the upstream ended the answer, and not with a failure.
	answered bool
	// failure is the events in which an upstream that ended the stream with a
	// failure said so (screenFailure): an error event, a failed response, or
	// both.
	failure []byte
	// sse: the stream is server-sent events, the wire of the endings.
	sse bool

	// What the client has: the event that ends the answer or the upstream's
	// failure, the announcement, text of the answer, a tool call or a part of
	// one, and a Gemini call that is to go on.
	ended, started, text, call, partial bool
	// Of an Anthropic message the client has: the blocks not closed, by
	// index, with their types, and the index of the next one.
	open map[int]string
	next int
}

// readSoFar reads a stream's body. sent is how much of it the client has,
// counted in the bytes it got (screenFailure). It is read once, at the block,
// so a stream that is not blocked costs nothing.
func (d streamDialect) readSoFar(contentType string, body []byte, sent int) *streamSoFar {
	f := newEventFramer(contentType)
	events := f.feed(body)
	if ev := f.flush(); ev != nil {
		events = append(events, *ev)
	}
	s := &streamSoFar{sse: f.wire == wireSSE, open: map[int]string{}}
	at := 0
	for i := range events {
		ev, failure := screenFailure(f.wire, events[i])
		at += len(ev.raw)
		has := at <= sent
		var e struct {
			Type           string          `json:"type"`
			Object         string          `json:"object"`
			SequenceNumber int64           `json:"sequence_number"`
			Error          json.RawMessage `json:"error"`
			Index          int             `json:"index"`
			ContentBlock   struct {
				Type string `json:"type"`
			} `json:"content_block"`
		}
		_ = json.Unmarshal(ev.data, &e) // an event that is not JSON has no type
		s.sequence = max(s.sequence, e.SequenceNumber)
		s.typed = s.typed || e.Type != ""
		if e.Type == "response.created" || e.Type == "message_start" || e.Object == "chat.completion.chunk" {
			if s.first == nil {
				s.first = ev.data
			}
			s.started = s.started || has
		}
		if d.ends(ev) {
			switch {
			case e.Type == "error" || e.Type == "response.failed" || len(e.Error) > 0 && string(e.Error) != "null":
				s.answered = false
				if failure {
					s.failure = append(s.failure, ev.raw...)
				}
			case string(bytes.TrimSpace(ev.data)) == "[DONE]":
				// The end of the stream, whichever way the answer ended.
				if s.failure != nil {
					s.failure = append(s.failure, "data: [DONE]\n\n"...)
				}
			default:
				s.answered, s.failure = true, nil
			}
			s.ended = s.ended || has
		}
		if has {
			s.sent(d, ev, e.Type, e.Index, e.ContentBlock.Type)
		}
	}
	if f.wire == wireJSONArray && s.failure != nil {
		// Nothing of the array was sent when this is (vendorFailure).
		s.failure = append(append([]byte("["), bytes.Trim(s.failure, " \t\r\n,[]")...), ']')
	}
	return s
}

// sent notes what the client has of the answer with ev, of type typ; index
// and block are those of an Anthropic content block.
func (s *streamSoFar) sent(d streamDialect, ev streamEvent, typ string, index int, block string) {
	if _, answer := d.textParts(ev); answer != "" {
		s.text = true
	}
	if ops, _ := d.callOps(ev); slices.ContainsFunc(ops, func(op callOp) bool { return op.start }) {
		s.call = true
		s.partial = bytes.Contains(ev.data, []byte(`"willContinue"`))
	}
	switch typ {
	case "content_block_start":
		s.open[index], s.next = block, max(s.next, index+1)
	case "content_block_stop":
		delete(s.open, index)
	case "message_delta":
		s.ended = true // the stop reason
	}
}

// screenFailure returns ev as the client gets it while a response filter is
// on. An event in which the upstream reports a failure is built anew from the
// members clients read it by: an error event, with or without a type, or a
// failed OpenAI Responses response. Nothing else of it is repeated, since no
// filter reads it there. Any other event is as it came, also when it has an
// error member. failure says which it is.
func screenFailure(wire streamWire, ev streamEvent) (_ streamEvent, failure bool) {
	// Most events are neither, and are not parsed for it.
	if wire == wireEventStream || !bytes.Contains(ev.data, []byte("error")) && !bytes.Contains(ev.data, []byte("failed")) && !bytes.Contains(ev.data, []byte(`\u00`)) {
		return ev, false
	}
	m := object(ev.data)
	var typ string
	if raw, ok := m["type"]; ok && json.Unmarshal(raw, &typ) != nil {
		return ev, false
	}
	const errorMembers = "type code status message param"
	out := scalars(m, "type sequence_number error")
	if e := object(m["error"]); e != nil {
		out["error"] = scalars(e, errorMembers)
	}
	name := typ
	switch typ {
	case "error":
		maps.Copy(out, scalars(m, errorMembers))
	case "response.failed":
		from := object(m["response"])
		resp := scalars(from, "id object created_at model status")
		resp["output"] = []any{}
		resp["error"] = scalars(object(from["error"]), errorMembers)
		out["response"] = resp
	case "":
		if v := out["error"]; v == nil || isNull(v) {
			return ev, false
		}
		if ev.name == "error" {
			name = ev.name
		}
	default:
		return ev, false
	}
	if wire == wireSSE {
		ev.raw = sseBlockEvent(name, out)
		return ev, true
	}
	b, _ := json.Marshal(out)
	ev.raw = bytes.Replace(ev.raw, ev.data, b, 1) // between the wire's separators
	return ev, true
}

func isNull(v any) bool {
	raw, ok := v.(json.RawMessage)
	return ok && string(raw) == "null"
}

// object is raw as an object, or nil.
func object(raw json.RawMessage) (m map[string]json.RawMessage) {
	_ = json.Unmarshal(raw, &m)
	return m
}

// scalars is the members of m named in keys that are no object or list.
func scalars(m map[string]json.RawMessage, keys string) map[string]any {
	out := map[string]any{}
	for _, k := range strings.Fields(keys) {
		if v := m[k]; len(v) > 0 && v[0] != '{' && v[0] != '[' {
			out[k] = v
		}
	}
	return out
}

// vendorFailure returns the events of an upstream failure that the client gets
// in place of a block, or nil. cause is why the filters could not read the
// answer. An answer that failed with nothing to read is no decision of the
// guardrail: the client must learn of the failure, and wait before it asks
// again as it does without the gateway.
func (s *streamSoFar) vendorFailure(cause error) []byte {
	var nothing *switches.NoReadableContentError
	if s == nil || !errors.As(cause, &nothing) {
		return nil
	}
	return s.failure
}

// blockIsFinal says whether a block is the gateway's decision on the answer,
// which the client must not ask for again, or only stands for an upstream
// failure, after which it may. cause is why the filters could not read the
// answer, or nil when they read it and blocked it. The cases:
//   - the filters blocked what they read: final;
//   - an event could not be read, such as one that is not JSON: final, whatever
//     followed, since it may come again each time;
//   - nothing to read, in an answer the upstream ended: final, since that is
//     its answer;
//   - nothing to read, and the stream broke off: not final, since it is the
//     upstream's failure. When the upstream named the failure, the client gets
//     that and no block (vendorFailure).
func blockIsFinal(so *streamSoFar, cause error) bool {
	var nothing *switches.NoReadableContentError
	return !errors.As(cause, &nothing) || so == nil || so.answered
}

// blockEvent ends a stream the gateway blocked: errorEvent, and when the block
// is final (blockIsFinal) the format's ending. so is the stream so far;
// without it, or when the client already has the end of the answer, the error
// event is all there is to send.
func (d streamDialect) blockEvent(f *eventFramer, msg string, so *streamSoFar, final bool) []byte {
	failed := d.errorEvent(f, msg, final)
	if !final || so == nil || !so.sse || so.ended {
		return failed
	}
	text := blockText(msg)
	switch d {
	case "openai_responses":
		return append(failed, so.responsesEnding(text)...)
	case "anthropic":
		return append(so.anthropicEnding(text), failed...)
	case "google_ai", "vertex":
		if so.typed || so.partial {
			return failed // another vendor's model on Vertex, or a call cut short
		}
		return append(failed, googleEnding(text)...)
	}
	return append(so.chatEnding(text), failed...)
}

func sseBlockEvent(name string, v any) []byte {
	b, _ := json.Marshal(v)
	if name != "" {
		name = "event: " + name + "\n"
	}
	return []byte(name + "data: " + string(b) + "\n\n")
}

func blockID(prefix string) string {
	return prefix + strings.ReplaceAll(uuid.NewString(), "-", "")
}

// responsesFinalCode is the error code of a blocked OpenAI Responses answer.
// Codex ignores the error event and asks the model again (five times by
// default, each a paid call) when a stream ends without a terminal event, or
// with a failed response of a code it does not know, such as
// policy_violation. For this one it shows the message and stops.
const responsesFinalCode = "invalid_prompt"

// responsesEnding is the response.failed event that ends a blocked OpenAI
// Responses stream. It names the response the stream announced, or a new one
// when it was not announced, and repeats nothing else of it: the upstream may
// have put text there.
func (s *streamSoFar) responsesEnding(text string) []byte {
	var created struct {
		Response struct {
			ID        string      `json:"id"`
			CreatedAt json.Number `json:"created_at"`
			Model     string      `json:"model"`
		} `json:"response"`
	}
	_ = json.Unmarshal(s.first, &created)
	resp := map[string]any{
		"id": created.Response.ID, "object": "response", "created_at": created.Response.CreatedAt,
		"status": "failed", "output": []any{},
		"error": map[string]string{"code": responsesFinalCode, "message": text},
	}
	if created.Response.ID == "" {
		resp["id"] = blockID("resp_")
	}
	if created.Response.CreatedAt == "" {
		resp["created_at"] = time.Now().Unix()
	}
	if created.Response.Model != "" {
		resp["model"] = created.Response.Model
	}
	return sseBlockEvent("response.failed", map[string]any{"type": "response.failed", "sequence_number": s.sequence + 1, "response": resp})
}

// anthropicEnding finishes a blocked Anthropic message, with the block message
// as its last text: Claude Code asks again, without streaming, when a message
// is not finished before the error event. It is none while a tool call is
// open: closing it would hand the client a call cut short.
func (s *streamSoFar) anthropicEnding(text string) []byte {
	var indexes []int
	for i, typ := range s.open {
		if typ != "text" && typ != "thinking" && typ != "redacted_thinking" {
			return nil
		}
		indexes = append(indexes, i)
	}
	slices.Sort(indexes)
	var start struct {
		Message struct {
			ID    string `json:"id"`
			Model string `json:"model"`
			Usage struct {
				InputTokens  int64 `json:"input_tokens"`
				OutputTokens int64 `json:"output_tokens"`
			} `json:"usage"`
		} `json:"message"`
	}
	_ = json.Unmarshal(s.first, &start)
	var out bytes.Buffer
	add := func(typ string, v map[string]any) {
		v["type"] = typ
		out.Write(sseBlockEvent(typ, v))
	}
	if !s.started {
		if start.Message.ID == "" {
			start.Message.ID = blockID("msg_")
		}
		add("message_start", map[string]any{"message": map[string]any{
			"id": start.Message.ID, "type": "message", "role": "assistant", "model": start.Message.Model, "content": []any{},
			"stop_reason": nil, "stop_sequence": nil, "usage": start.Message.Usage,
		}})
	}
	for _, i := range indexes {
		add("content_block_stop", map[string]any{"index": i})
	}
	add("content_block_start", map[string]any{"index": s.next, "content_block": map[string]string{"type": "text", "text": ""}})
	add("content_block_delta", map[string]any{"index": s.next, "delta": map[string]string{"type": "text_delta", "text": text}})
	add("content_block_stop", map[string]any{"index": s.next})
	add("message_delta", map[string]any{
		"delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil},
		"usage": map[string]int64{"output_tokens": start.Message.Usage.OutputTokens},
	})
	add("message_stop", map[string]any{})
	return out.Bytes()
}

// googleEnding is the last candidate of a blocked Gemini answer: without a
// finish reason OpenCode asks again without a limit, and Gemini CLI three
// times.
func googleEnding(text string) []byte {
	return sseBlockEvent("", map[string]any{"candidates": []any{map[string]any{
		"index": 0, "content": map[string]any{"role": "model", "parts": []any{map[string]string{"text": text}}},
		"finishReason": "SAFETY", "finishMessage": text,
	}}})
}

// chatEnding is the block message as text, for a blocked chat completion that
// has shown none: Goose asks again after an error with nothing before it. The
// error's type is what other clients stop at (errorEvent).
func (s *streamSoFar) chatEnding(text string) []byte {
	var chunk struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int64  `json:"created"`
		Model   string `json:"model"`
	}
	if s.text || s.call || json.Unmarshal(s.first, &chunk) != nil || chunk.Object == "" {
		return nil // or not a chat completion: a text completion, an image
	}
	return sseBlockEvent("", map[string]any{
		"id": chunk.ID, "object": chunk.Object, "created": chunk.Created, "model": chunk.Model,
		"choices": []any{map[string]any{"index": 0, "delta": map[string]string{"role": "assistant", "content": text}, "finish_reason": nil}},
	})
}
