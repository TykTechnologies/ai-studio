package proxy

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"
	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream/eventstreamapi"

	"github.com/TykTechnologies/midsommar/v2/guardrails/segments"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestformat"
	"github.com/TykTechnologies/midsommar/v2/switches"
)

// Streamed responses reach the gateway in reads of any size, which cut
// events anywhere. When an LLM has response filters, the streaming loop
// frames the body into whole events (eventFramer), reads each event's text
// for the filters, and releases only whole events to the client: the
// filters judge an event before its bytes leave, and a block ends the
// stream with the vendor's own error event (streamDialect.blockEvent),
// which the vendors' SDKs raise. Without response filters the loop relays
// reads untouched, as it always has.

// bedrockInvokeStream reports a Bedrock InvokeModelWithResponseStream path,
// whose events the response filters do not read: they hold the model's own.
func bedrockInvokeStream(path string) bool {
	return strings.Contains(strings.ToLower(path), "invoke-with-response-stream")
}

// plainJSONAnswer reports a response to a streaming request that is one JSON
// object rather than a stream (TAS-94 D3): a body that opens with "{" under
// any Content-Type but a stream's (SSE, NDJSON, the AWS event stream), so a
// JSON answer labelled text/plain, octet-stream or nothing is screened whole
// too (vhgj.230). An SSE body opens with a field name, never "{". Google's
// streamGenerateContent without alt=sse is JSON, but an array, and stays a
// stream. whole is true with the body read in full; otherwise resp.Body is
// left to be read as a stream (replaced by a reader holding what was
// peeked). One larger than limit is read on for its usage, up to maxExpansion
// times the limit, but not kept: large has what is needed to charge it.
func plainJSONAnswer(resp *http.Response, limit int) (body []byte, large *largeAnswer, whole bool, err error) {
	if isStreamType(resp.Header.Get("Content-Type")) {
		return nil, nil, false, nil
	}
	br := bufio.NewReader(resp.Body)
	resp.Body = struct {
		io.Reader
		io.Closer
	}{br, resp.Body}
	for n := 1; ; n++ {
		b, perr := br.Peek(n)
		if len(b) < n {
			// The body ended (or failed) before any JSON value: a stream
			// reader deals with it.
			_ = perr
			return nil, nil, false, nil
		}
		switch c := b[n-1]; c {
		case ' ', '\t', '\r', '\n':
			continue
		case '{':
			body, err = io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
			if err == nil && len(body) > limit {
				large = newLargeAnswer("", limit)
				_, _ = large.Write(body)
				err = large.readFrom(large, resp.Body, maxExpansion-1)
				body = nil
			}
			return body, large, err == nil, err
		}
		return nil, nil, false, nil
	}
}

func isStreamType(contentType string) bool {
	ct := strings.ToLower(contentType)
	return strings.Contains(ct, "ndjson") || strings.Contains(ct, "event-stream") || strings.Contains(ct, "eventstream")
}

// isPlainJSON is plainJSONAnswer's test on a body that has been read.
func isPlainJSON(contentType string, body []byte) bool {
	return !isStreamType(contentType) && bytes.HasPrefix(bytes.TrimLeft(body, " \t\r\n"), []byte("{"))
}

// streamWire is how a streamed body is framed.
type streamWire int

const (
	wireUnknown streamWire = iota
	// wireSSE: server-sent events, separated by a blank line (OpenAI,
	// Anthropic, Responses, Google with alt=sse).
	wireSSE
	// wireJSONArray: one JSON array whose elements arrive one by one
	// (Google streamGenerateContent without alt=sse).
	wireJSONArray
	// wireNDJSON: one JSON object per line (Ollama).
	wireNDJSON
	// wireEventStream: AWS binary event stream messages (Bedrock
	// converse-stream), each led by its total length.
	wireEventStream
)

// maxEventStreamMessage bounds one event stream message; a larger length
// prefix is a corrupt stream, relayed as it is without further framing.
const maxEventStreamMessage = 16 << 20

// streamEvent is one whole event: its bytes as received, and its payload
// (an SSE event's data, or a JSON element or line).
type streamEvent struct {
	raw  []byte
	name string
	data []byte
	// undecoded: the framer could not decode the event (an event stream
	// message that does not decode, or bytes left at the end of a body that
	// make no whole event).
	undecoded bool
}

// eventFramer splits a streamed body into whole events.
type eventFramer struct {
	wire streamWire
	buf  []byte

	// JSON array state: scan position, nesting depth, string state, where
	// the current element began, whether the array has opened, and whether
	// an element has been released.
	scan        int
	depth       int
	inString    bool
	escaped     bool
	elemStart   int
	opened      bool
	anyReleased bool
	// closed: flush found the array's closing bracket.
	closed bool
	// jsonBody: the Content-Type is JSON, so a body whose first byte has
	// not arrived is a JSON array (Google without alt=sse).
	jsonBody bool
	// scanned: how much of buf the SSE and NDJSON framers searched for an
	// event's end without finding one, so a large event arriving in many
	// reads is not searched again from its start each time.
	scanned int
	// skip: how much of an AWS event stream's message is still to come, of which
	// the start was dropped (dropUnfinished).
	skip int
	// dead: the rest of the body is not read (dropUnfinished).
	dead bool
}

// newEventFramer frames a body of the given Content-Type; an unknown or
// generic type is decided by the body's first byte.
func newEventFramer(contentType string) *eventFramer {
	f := &eventFramer{elemStart: -1}
	ct := strings.ToLower(contentType)
	switch {
	case strings.Contains(ct, "vnd.amazon.eventstream"):
		f.wire = wireEventStream
	case strings.Contains(ct, "text/event-stream"):
		f.wire = wireSSE
	case strings.Contains(ct, "ndjson"):
		f.wire = wireNDJSON
	case strings.Contains(ct, "json"):
		f.jsonBody = true
	}
	return f
}

// feed adds b and returns the events it completed.
func (f *eventFramer) feed(b []byte) []streamEvent {
	if f.dead {
		return nil
	}
	if f.skip > 0 {
		n := min(f.skip, len(b))
		if f.skip -= n; f.skip > 0 {
			return nil
		}
		f.buf = append(f.buf, b[n:]...)
		return append([]streamEvent{{raw: b[:n:n], undecoded: true}}, f.frame()...)
	}
	f.buf = append(f.buf, b...)
	return f.frame()
}

// feedView frames view, the part of a body the caller keeps that this
// framer has not consumed yet, in place: nothing is copied or kept between
// calls. It returns the events completed and how many bytes of view they
// took; the next call starts at view[n:] of the body as it has grown. The
// events' bytes are view's, so they are read before the body changes.
func (f *eventFramer) feedView(view []byte) (events []streamEvent, n int) {
	f.buf = view
	events = f.frame()
	n = len(view) - len(f.buf)
	f.buf = nil
	return events, n
}

// splitView cuts view, which starts at an event boundary, into its events'
// bytes, the last one possibly without its terminator, without decoding
// them (see event). The framer's state is left as it was.
func (f *eventFramer) splitView(view []byte) [][]byte {
	var out [][]byte
	switch f.wire {
	case wireSSE:
		for len(view) > 0 {
			end := sseEventEnd(view)
			if end < 0 {
				end = len(view)
			}
			out = append(out, view[:end])
			view = view[end:]
		}
		return out
	case wireNDJSON:
		for len(view) > 0 {
			end := bytes.IndexByte(view, '\n') + 1
			if end == 0 {
				end = len(view)
			}
			out = append(out, view[:end])
			view = view[end:]
		}
		return out
	}
	// The JSON array and the event stream carry state across events: frame
	// a copy of the framer forward.
	g := *f
	events, n := g.feedView(view)
	for _, ev := range events {
		out = append(out, ev.raw)
	}
	if n < len(view) {
		out = append(out, view[n:])
	}
	return out
}

// event decodes one event's bytes from splitView.
func (f *eventFramer) event(raw []byte) streamEvent {
	switch f.wire {
	case wireSSE:
		name, data := parseSSEFields(raw)
		return streamEvent{raw: raw, name: name, data: data}
	case wireNDJSON:
		return streamEvent{raw: raw, data: bytes.TrimSpace(raw)}
	case wireJSONArray:
		data := bytes.TrimLeft(raw, " \t\r\n,[")
		data = bytes.TrimRight(data, " \t\r\n]")
		return streamEvent{raw: raw, data: data}
	case wireEventStream:
		g := eventFramer{wire: wireEventStream, buf: raw}
		if evs := g.eventStreamEvents(); len(evs) == 1 {
			return evs[0]
		}
	}
	return streamEvent{raw: raw, undecoded: true}
}

// terminated reports whether an event's bytes from splitView end as a whole
// event does (an SSE blank line, an NDJSON newline); always true for the
// other wires, whose events splitView only cuts whole.
func (f *eventFramer) terminated(raw []byte) bool {
	switch f.wire {
	case wireSSE:
		return sseEventEnd(raw) == len(raw)
	case wireNDJSON:
		return len(raw) > 0 && raw[len(raw)-1] == '\n'
	}
	return true
}

// frame releases the events f.buf completes.
func (f *eventFramer) frame() []streamEvent {
	if f.wire == wireUnknown {
		trimmed := bytes.TrimLeft(f.buf, " \t\r\n")
		if len(trimmed) == 0 {
			return nil
		}
		switch trimmed[0] {
		case '[':
			f.wire = wireJSONArray
		case '{':
			f.wire = wireNDJSON
		default:
			f.wire = wireSSE
		}
	}
	switch f.wire {
	case wireSSE:
		return f.sseEvents()
	case wireNDJSON:
		return f.lineEvents()
	case wireEventStream:
		return f.eventStreamEvents()
	}
	return f.arrayEvents()
}

// messageLength is the length of the event stream message b starts with, not ok
// when it is not a valid one.
func messageLength(b []byte) (total int, ok bool) {
	if len(b) < 4 {
		return 0, false
	}
	total = int(binary.BigEndian.Uint32(b))
	return total, total >= 16 && total <= maxEventStreamMessage
}

// eventStreamEvents releases every complete event stream message: its name
// is its :event-type header ("exception:<type>" for an exception), its data
// the payload.
func (f *eventFramer) eventStreamEvents() []streamEvent {
	var out []streamEvent
	for len(f.buf) >= 12 {
		total, ok := messageLength(f.buf)
		if !ok {
			// Not a stream the gateway can frame: no more events; the rest
			// is relayed by flush.
			return out
		}
		if len(f.buf) < total {
			return out
		}
		raw := f.buf[:total]
		ev := streamEvent{raw: raw, undecoded: true}
		if msg, err := eventstream.NewDecoder().Decode(bytes.NewReader(raw), nil); err == nil {
			ev.undecoded = false
			ev.data = msg.Payload
			if h := msg.Headers.Get(":message-type"); h != nil && h.String() == "exception" {
				ev.name = "exception:"
				if t := msg.Headers.Get(":exception-type"); t != nil {
					ev.name += t.String()
				}
			} else if t := msg.Headers.Get(":event-type"); t != nil {
				ev.name = t.String()
			}
		}
		out = append(out, ev)
		f.buf = f.buf[total:]
	}
	return out
}

// dropUnfinished drops the bytes of the event that is still arriving and
// returns them. The framer goes on to look for its end: the next event it
// releases is what was left of this one. In an AWS event stream the message's
// length says where that is; one without a valid length is read no further, as
// its bytes would pile up.
func (f *eventFramer) dropUnfinished() []byte {
	if f.wire == wireEventStream {
		dropped := f.buf
		f.buf = nil
		if total, ok := messageLength(dropped); ok && total > len(dropped) {
			f.skip = total - len(dropped)
		} else {
			f.dead = true
		}
		return dropped
	}
	n := len(f.buf)
	if f.wire == wireSSE {
		n -= min(3, n) // may be a part of the blank line
	}
	dropped := f.buf[:n]
	f.buf = append([]byte(nil), f.buf[n:]...)
	f.scan, f.scanned = 0, 0
	if f.elemStart >= 0 {
		f.elemStart = 0
	}
	return dropped
}

// flush returns what is left at the end of the body as one last event
// (a final event with no terminator), or nil.
func (f *eventFramer) flush() *streamEvent {
	if len(f.buf) == 0 {
		return nil
	}
	ev := &streamEvent{raw: f.buf}
	f.scanned = 0
	switch f.wire {
	case wireSSE:
		ev.name, ev.data = parseSSEFields(f.buf)
	case wireNDJSON:
		ev.data = bytes.TrimSpace(f.buf)
	case wireEventStream:
		ev.undecoded = true
	case wireJSONArray:
		// Only the array's closing bracket may be left over.
		rest := bytes.TrimSpace(f.buf)
		f.closed = string(rest) == "]"
		ev.undecoded = len(rest) > 0 && !f.closed
	}
	f.buf = nil
	return ev
}

// sseEvents releases every event ended by a blank line.
func (f *eventFramer) sseEvents() []streamEvent {
	var out []streamEvent
	for {
		// A terminator ends at most 3 bytes into what was searched.
		from := max(f.scanned-3, 0)
		end := sseEventEnd(f.buf[from:])
		if end < 0 {
			f.scanned = len(f.buf)
			return out
		}
		end += from
		raw := f.buf[:end]
		name, data := parseSSEFields(raw)
		out = append(out, streamEvent{raw: raw, name: name, data: data})
		f.buf = f.buf[end:]
		f.scanned = 0
	}
}

// parseSSEFields reads an event's name and its data lines joined with "\n".
func parseSSEFields(raw []byte) (string, []byte) {
	var name string
	var data [][]byte
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		switch {
		case bytes.HasPrefix(line, []byte("data:")):
			data = append(data, bytes.TrimPrefix(bytes.TrimPrefix(line, []byte("data:")), []byte(" ")))
		case bytes.HasPrefix(line, []byte("event:")):
			name = strings.TrimSpace(string(bytes.TrimPrefix(line, []byte("event:"))))
		}
	}
	return name, bytes.Join(data, []byte("\n"))
}

// lineEvents releases every complete line.
func (f *eventFramer) lineEvents() []streamEvent {
	var out []streamEvent
	for {
		i := bytes.IndexByte(f.buf[f.scanned:], '\n')
		if i < 0 {
			f.scanned = len(f.buf)
			return out
		}
		i += f.scanned
		f.scanned = 0
		raw := f.buf[:i+1]
		out = append(out, streamEvent{raw: raw, data: bytes.TrimSpace(raw)})
		f.buf = f.buf[i+1:]
	}
}

// arrayEvents releases every complete element of the array, each with the
// separators before it.
func (f *eventFramer) arrayEvents() []streamEvent {
	var out []streamEvent
	for ; f.scan < len(f.buf); f.scan++ {
		c := f.buf[f.scan]
		if f.inString {
			switch {
			case f.escaped:
				f.escaped = false
			case c == '\\':
				f.escaped = true
			case c == '"':
				f.inString = false
			}
			continue
		}
		switch c {
		case '"':
			if f.depth > 0 {
				f.inString = true
			}
		case '[', '{':
			if c == '[' && f.depth == 0 && !f.opened {
				f.opened = true
				continue
			}
			if f.depth == 0 {
				f.elemStart = f.scan
			}
			f.depth++
		case ']', '}':
			if f.depth == 0 {
				continue // the array's closing bracket stays in the tail
			}
			f.depth--
			if f.depth == 0 && f.elemStart >= 0 {
				end := f.scan + 1
				out = append(out, streamEvent{raw: f.buf[:end], data: f.buf[f.elemStart:end]})
				f.buf = f.buf[end:]
				f.scan, f.elemStart = -1, -1
				f.anyReleased = true
			}
		}
	}
	return out
}

// streamDialect is the response format a stream is read in: a request
// filter format name (openai, openai_responses, anthropic, google_ai,
// vertex, ollama).
type streamDialect string

// text is the response text an event carries, the model's reasoning
// included: it reaches the client like the answer, so it is screened like
// the answer (TAS-94 vhgj.231).
func (d streamDialect) text(ev streamEvent) string {
	return joinNonEmpty(d.textParts(ev))
}

// joinNonEmpty joins reasoning and answer text with a newline, so a detector
// sees the boundary between them (midsommar-clean-tz79).
func joinNonEmpty(reasoning, answer string) string {
	if reasoning != "" && answer != "" {
		return reasoning + "\n" + answer
	}
	return reasoning + answer
}

// textParts is text split into the model's reasoning and its answer.
func (d streamDialect) textParts(ev streamEvent) (reasoning, answer string) {
	if len(ev.data) == 0 || ev.data[0] != '{' {
		return "", ""
	}
	if d == "bedrock" {
		if ev.name == "chunk" {
			return bedrockChunkText(bedrockChunk(ev))
		}
		if ev.name != "contentBlockDelta" {
			return "", ""
		}
		var e struct {
			Delta struct {
				Text             string `json:"text"`
				ReasoningContent struct {
					Text string `json:"text"`
				} `json:"reasoningContent"`
			} `json:"delta"`
		}
		_ = json.Unmarshal(ev.data, &e)
		return e.Delta.ReasoningContent.Text, e.Delta.Text
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(ev.data, &m) != nil {
		return "", ""
	}
	str := func(raw json.RawMessage) string {
		var s string
		_ = json.Unmarshal(raw, &s)
		return s
	}
	// A transcription stream's text.
	if str(m["type"]) == "transcript.text.delta" {
		return "", str(m["delta"])
	}
	// Responses events name themselves in type, whatever the vendor path.
	if t := str(m["type"]); strings.HasPrefix(t, "response.") {
		switch t {
		case "response.output_text.delta", "response.refusal.delta":
			return "", str(m["delta"])
		case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
			return str(m["delta"]), ""
		}
		return "", ""
	}
	switch d {
	case "anthropic":
		if str(m["type"]) != "content_block_delta" {
			return "", ""
		}
		var delta struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		}
		_ = json.Unmarshal(m["delta"], &delta)
		switch delta.Type {
		case "text_delta":
			return "", delta.Text
		case "thinking_delta":
			return delta.Thinking, ""
		}
		return "", ""
	case "google_ai", "vertex":
		var c struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text    string `json:"text"`
						Thought bool   `json:"thought"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		_ = json.Unmarshal(ev.data, &c)
		var r, a strings.Builder
		for _, cand := range c.Candidates {
			for _, p := range cand.Content.Parts {
				if p.Thought {
					r.WriteString(p.Text)
				} else {
					a.WriteString(p.Text)
				}
			}
		}
		return r.String(), a.String()
	}
	// OpenAI chat completions, and Ollama (native: message.content or
	// response, with its reasoning in thinking; its OpenAI-compatible
	// endpoint streams chat chunks). Reasoning comes as reasoning_content
	// (DeepSeek, vLLM) or reasoning (Ollama /v1, OpenRouter).
	type chatMessage struct {
		ReasoningContent string `json:"reasoning_content"`
		Reasoning        string `json:"reasoning"`
		Thinking         string `json:"thinking"`
		Content          string `json:"content"`
		Refusal          string `json:"refusal"`
	}
	var r, a strings.Builder
	write := func(msg chatMessage) {
		r.WriteString(msg.ReasoningContent)
		r.WriteString(msg.Reasoning)
		r.WriteString(msg.Thinking)
		a.WriteString(msg.Content)
		a.WriteString(msg.Refusal)
	}
	if raw, ok := m["choices"]; ok {
		// A text completions stream (/v1/completions) carries choices[].text,
		// and a whole chat completion (an upstream that ignored stream:true
		// with a stream Content-Type) a message.
		var choices []struct {
			Delta   chatMessage `json:"delta"`
			Message chatMessage `json:"message"`
			Text    string      `json:"text"`
		}
		_ = json.Unmarshal(raw, &choices)
		for _, ch := range choices {
			write(ch.Delta)
			write(ch.Message)
			a.WriteString(ch.Text)
		}
		return r.String(), a.String()
	}
	if raw, ok := m["message"]; ok {
		var msg chatMessage
		_ = json.Unmarshal(raw, &msg)
		write(msg)
		return r.String(), a.String()
	}
	return str(m["thinking"]), str(m["response"])
}

// marksItsEnd reports a dialect whose streams end with an event saying so
// (ends). Bedrock is left out: its native Converse stream is read apart
// (bedrock_native_stream.go), and its other streams wrap other dialects.
func (d streamDialect) marksItsEnd() bool {
	switch d {
	case "openai", "openai_responses", "anthropic", "google_ai", "vertex", "ollama":
		return true
	}
	return false
}

// ends reports an event only a stream's end, or a vendor's in-stream error,
// carries: OpenAI's [DONE] or a choice's finish_reason, OpenAI's
// transcription and image stream terminal events, Anthropic's message_stop,
// a Responses terminal event, a Gemini candidate's finishReason, Ollama's
// done, or an error event.
func (d streamDialect) ends(ev streamEvent) bool {
	data := bytes.TrimSpace(ev.data)
	if string(data) == "[DONE]" {
		return true
	}
	if len(data) == 0 || data[0] != '{' {
		return false
	}
	var e struct {
		Type    string          `json:"type"`
		Done    bool            `json:"done"`
		Error   json.RawMessage `json:"error"`
		Choices []struct {
			FinishReason *string `json:"finish_reason"`
		} `json:"choices"`
		Candidates []struct {
			FinishReason requestformat.GeminiFinishReason `json:"finishReason"`
		} `json:"candidates"`
	}
	if json.Unmarshal(data, &e) != nil {
		return false
	}
	switch e.Type {
	case "message_stop", "error", "response.completed", "response.incomplete", "response.failed",
		"transcript.text.done", "image_generation.completed", "image_edit.completed":
		return true
	}
	if e.Done || saysSomething(e.Error) {
		return true
	}
	for _, c := range e.Choices {
		if c.FinishReason != nil && *c.FinishReason != "" {
			return true
		}
	}
	for _, c := range e.Candidates {
		if c.FinishReason != "" {
			return true
		}
	}
	return false
}

// errorEvent is the event that ends a stream with an error, in the vendor's
// own error shape for the wire, so the vendor's SDK raises it: OpenAI an
// error object then [DONE], Anthropic an error event, Responses an error
// event, Google an error object (closing the array on the JSON array wire),
// Ollama an error line. The message is the filter's block message. A final
// error has a type that clients do not try again, where the format's own one
// makes them.
func (d streamDialect) errorEvent(f *eventFramer, msg string, final bool) []byte {
	text := blockText(msg)
	enc := func(v any) []byte {
		b, _ := json.Marshal(v)
		return b
	}
	wire := f.wire
	if wire == wireUnknown && f.jsonBody {
		wire = wireJSONArray
	}
	switch wire {
	case wireEventStream:
		// A validationException, which the AWS SDKs raise.
		var b bytes.Buffer
		_ = eventstream.NewEncoder().Encode(&b, eventstream.Message{
			Headers: eventstream.Headers{
				{Name: eventstreamapi.MessageTypeHeader, Value: eventstream.StringValue(eventstreamapi.ExceptionMessageType)},
				{Name: eventstreamapi.ExceptionTypeHeader, Value: eventstream.StringValue("validationException")},
				{Name: eventstreamapi.ContentTypeHeader, Value: eventstream.StringValue("application/json")},
			},
			Payload: enc(map[string]string{"message": text}),
		})
		return b.Bytes()
	case wireNDJSON:
		return append(enc(map[string]string{"error": text}), '\n')
	case wireJSONArray:
		obj := enc(map[string]any{"error": map[string]any{"code": 400, "message": text, "status": "FAILED_PRECONDITION"}})
		// The closing bracket, once seen, is in the unreleased tail, which a
		// blocked stream never sends: the error closes the array instead.
		switch {
		case !f.opened:
			return append(append([]byte("["), obj...), ']')
		case f.anyReleased:
			return append(append([]byte(","), obj...), '\n', ']')
		}
		return append(obj, ']')
	}
	typ := "policy_violation"
	if final {
		typ = "invalid_request_error"
	}
	switch d {
	case "anthropic":
		return []byte("event: error\ndata: " + string(enc(map[string]any{
			"type": "error", "error": map[string]string{"type": "invalid_request_error", "message": text},
		})) + "\n\n")
	case "openai_responses":
		return []byte("event: error\ndata: " + string(enc(map[string]any{
			"type": "error", "code": "policy_violation", "message": text, "param": nil,
			"error": map[string]string{"type": typ, "code": "policy_violation", "message": text},
		})) + "\n\n")
	case "google_ai", "vertex":
		return []byte("data: " + string(enc(map[string]any{
			"error": map[string]any{"code": 400, "message": text, "status": "FAILED_PRECONDITION"},
		})) + "\n\n")
	}
	return []byte("data: " + string(enc(map[string]any{
		"error": map[string]string{"message": text, "type": typ, "code": "policy_violation"},
	})) + "\n\ndata: [DONE]\n\n")
}

// streamText is a stream's response text as the response filters read it,
// and what could not be read (TAS-94 D2): an event whose payload is not
// JSON, or that the framer could not decode, is unreadable; a stream that
// ends with no text and no tool call or image has text the gateway did not
// find. Either is an extraction failure, which a response guardrail decides
// by its fail mode, as on a whole response.
//
// Until a stream shows text, a tool call or an image, its events are held
// (release): what the gateway has read so far could be text it cannot see,
// so nothing reaches the client before the end-of-stream decision on a
// stream that never shows any (TAS-94 vhgj.230). Leading events with no
// text (a role, a message start) cost no visible latency.
type streamText struct {
	strings.Builder
	dialect    streamDialect
	unreadable int
	// nonText: an event carried a tool call or an image, so a stream with
	// no text is not unreadable.
	nonText bool
	// reported: the failure has had its fail mode applied, which is done
	// once per stream.
	reported bool
	// held: the bytes of events held until the stream shows text, a tool
	// call or an image.
	held []byte
	// finish: the vendor's finish reason, read while the stream has shown
	// nothing, for the error of a stream that ends with no text.
	finish string
	// inReasoning: the text read last was the model's reasoning, so a
	// newline goes before the answer that follows it, and the other way
	// round (midsommar-clean-tz79).
	inReasoning bool
	// passed and sent: how much of the text is in events the filters and the
	// tool call hold have let go, and how much the client was sent.
	passed, sent int
}

// pass notes that the events read so far are let go, but for those hold, if
// any, holds.
func (s *streamText) pass(hold *toolCallHold) {
	if hold == nil || !hold.holding {
		s.passed = s.Len()
	}
}

// sentText is the text the client was sent.
func (s *streamText) sentText() string { return s.String()[:s.sent] }

// release returns the bytes to send for events the filters have passed:
// none while the stream has shown no text, tool call or image (they are
// held), and then what was held followed by b.
func (s *streamText) release(b []byte) []byte {
	if s.Len() == 0 && !s.nonText {
		s.held = append(s.held, b...)
		return nil
	}
	if s.held != nil {
		b = append(s.held, b...)
		s.held = nil
	}
	return b
}

// takeHeld returns what is still held, once the stream has ended and the
// final filters have passed it.
func (s *streamText) takeHeld() []byte {
	b := s.held
	s.held = nil
	return b
}

// unsentEvents reports, once f is flushed and before hold is taken, that a part
// of the stream stays with the gateway: held events, or the tail f left. A JSON
// array's closing bracket has nothing for a filter to read, and can still go.
func unsentEvents(f *eventFramer, hold *toolCallHold, text *streamText, tail []byte) bool {
	return hold != nil && hold.holding || len(text.held) > 0 || len(tail) > 0 && !f.closed
}

func newStreamText(d streamDialect) *streamText { return &streamText{dialect: d} }

// observe adds ev's text and returns it.
func (s *streamText) observe(ev streamEvent) string {
	data := bytes.TrimSpace(ev.data)
	if ev.undecoded || (len(data) > 0 && string(data) != "[DONE]" && !json.Valid(data)) {
		s.unreadable++
		return ""
	}
	// Only a stream with no text needs to know (and the check parses the
	// event again, so it stops once text arrives).
	if s.Len() == 0 && !s.nonText {
		var e struct {
			Type string `json:"type"`
			Item struct {
				Type string `json:"type"`
			} `json:"item"`
		}
		_ = json.Unmarshal(data, &e)
		// A Responses answer may be a tool call of any type and no text, as
		// in a whole response. Reasoning that is not shown does not count: it
		// comes first, so what follows it would no longer be held. An answer
		// of such reasoning alone (cut at the token limit, say) is therefore
		// unreadable when streamed, and passes when whole
		// (responsesOutputText in switches), where all of it is known.
		if strings.HasPrefix(e.Type, "response.output_item.") && segments.ResponsesCallType(e.Item.Type) {
			s.nonText = true
		}
		ops, _ := s.dialect.callOps(ev)
		for _, op := range ops {
			// A block's stop alone is no call: a text block stops too.
			if op.start || op.name != "" || op.args != "" {
				s.nonText = true
			}
		}
		// OpenAI image generation and edit streams carry images, no text.
		if strings.HasPrefix(e.Type, "image_generation.") || strings.HasPrefix(e.Type, "image_edit.") {
			s.nonText = true
		}
		if r := switches.FinishReason(data); r != "" {
			s.finish = r
		}
	}
	reasoning, answer := s.dialect.textParts(ev)
	start := s.Len()
	for _, part := range []struct {
		text      string
		reasoning bool
	}{{reasoning, true}, {answer, false}} {
		if part.text == "" {
			continue
		}
		if s.Len() > 0 && part.reasoning != s.inReasoning {
			s.WriteByte('\n')
		}
		s.WriteString(part.text)
		s.inReasoning = part.reasoning
	}
	return s.String()[start:]
}

// unreadableNow is the failure to report while the stream runs: an event
// that could not be read, once.
func (s *streamText) unreadableNow() error {
	if s.reported || s.unreadable == 0 {
		return nil
	}
	s.reported = true
	return fmt.Errorf("%d stream event(s) could not be read", s.unreadable)
}

// unreadableAtEnd is the failure to report when the stream has ended: an
// unreadable event not yet reported, or no text where some was expected.
func (s *streamText) unreadableAtEnd() error {
	if err := s.unreadableNow(); err != nil || s.reported {
		return err
	}
	if s.Len() == 0 && !s.nonText {
		s.reported = true
		return &switches.NoReadableContentError{Reason: s.finish}
	}
	return nil
}
