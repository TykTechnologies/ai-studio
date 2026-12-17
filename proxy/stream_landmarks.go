package proxy

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// Stream landmarks (TAS-135 LP1). A stream's first read is not its first
// token: Anthropic opens with message_start, OpenAI with a role-only chunk,
// and reasoning models think before they answer. The landmarks follow the
// OpenTelemetry GenAI chunk definition instead: a token is a decoded
// provider event that carries new, non-empty output (text, refusal,
// reasoning including opaque reasoning, audio, images, or a tool call's name
// or arguments). Start, role-only, usage-only, signature-only, keep-alive,
// progress and end events carry none. An answer token is a token that is not
// reasoning.
//
// The provider side is read on the upstream's events, the caller side on
// the bytes written to the caller: on the pass-through path these are the
// same bytes, so the caller is marked when the read that completed the
// event has been written; with response filters, a tool-call hold or a
// translating bridge in between, the caller's bytes are read again as they
// are written (callerMarkWriter).

// tokenMask says what an event (or a run of events) carries.
type tokenMask uint8

const (
	// tokAny: new output of any kind, reasoning included.
	tokAny tokenMask = 1 << iota
	// tokAnswer: new output that is not reasoning.
	tokAnswer
)

const (
	tokReasoning = tokAny
	tokAnswerAll = tokAny | tokAnswer
)

// tokenEvent is the union of the event fields the classifier reads, in
// every dialect's JSON shape. Fields of another type than expected are left
// empty by the decoder; the rest still decode.
type tokenEvent struct {
	Type string `json:"type"`
	// Responses: a string; Anthropic: an object; Bedrock: an object.
	Delta json.RawMessage `json:"delta"`
	// OpenAI chat completions and text completions (and a whole chat
	// completion an upstream sent in place of a stream).
	Choices []struct {
		Delta   tokenMessage `json:"delta"`
		Message tokenMessage `json:"message"`
		Text    string       `json:"text"`
	} `json:"choices"`
	// Ollama native chat (message) and generate (response, thinking).
	Message  *tokenMessage `json:"message"`
	Response string        `json:"response"`
	Thinking string        `json:"thinking"`
	// Responses output items.
	Item struct {
		Type             string `json:"type"`
		Name             string `json:"name"`
		EncryptedContent string `json:"encrypted_content"`
	} `json:"item"`
	// Responses partial images, image generation and edit streams.
	PartialImageB64 string `json:"partial_image_b64"`
	B64JSON         string `json:"b64_json"`
	// Anthropic content block start.
	ContentBlock struct {
		Type     string `json:"type"`
		Name     string `json:"name"`
		Text     string `json:"text"`
		Thinking string `json:"thinking"`
		Data     string `json:"data"`
	} `json:"content_block"`
	// Gemini / Vertex.
	Candidates []struct {
		Content struct {
			Parts []struct {
				Text           string          `json:"text"`
				Thought        bool            `json:"thought"`
				FunctionCall   json.RawMessage `json:"functionCall"`
				InlineData     json.RawMessage `json:"inlineData"`
				ExecutableCode json.RawMessage `json:"executableCode"`
			} `json:"parts"`
		} `json:"content"`
	} `json:"candidates"`
	// Bedrock Converse contentBlockStart.
	Start struct {
		ToolUse struct {
			Name string `json:"name"`
		} `json:"toolUse"`
	} `json:"start"`
	// Bedrock InvokeModelWithResponseStream: the model's own event, base64.
	Bytes string `json:"bytes"`
	// Bedrock invoke payloads of non-Anthropic models.
	OutputText string `json:"outputText"`
	Generation string `json:"generation"`
	Completion string `json:"completion"`
	Outputs    []struct {
		Text string `json:"text"`
	} `json:"outputs"`
}

// tokenMessage is a chat message or message delta.
type tokenMessage struct {
	Content          string `json:"content"`
	Refusal          string `json:"refusal"`
	ReasoningContent string `json:"reasoning_content"`
	Reasoning        string `json:"reasoning"`
	Thinking         string `json:"thinking"`
	ToolCalls        []struct {
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
	Audio struct {
		Data       string `json:"data"`
		Transcript string `json:"transcript"`
	} `json:"audio"`
}

func (m *tokenMessage) mask() tokenMask {
	var k tokenMask
	if m.ReasoningContent != "" || m.Reasoning != "" || m.Thinking != "" {
		k |= tokReasoning
	}
	if m.Content != "" || m.Refusal != "" || m.Audio.Data != "" || m.Audio.Transcript != "" {
		k |= tokAnswerAll
	}
	for _, c := range m.ToolCalls {
		if c.Function.Name != "" || c.Function.Arguments != "" {
			k |= tokAnswerAll
		}
	}
	return k
}

// tokens reports what ev carries in dialect d.
func (d streamDialect) tokens(ev streamEvent) tokenMask {
	if ev.undecoded {
		return 0
	}
	data := bytes.TrimSpace(ev.data)
	if len(data) == 0 || data[0] != '{' {
		// [DONE], keep-alives, comments.
		return 0
	}
	if d == "bedrock" {
		switch ev.name {
		case "contentBlockDelta", "contentBlockStart", "chunk":
		default:
			// messageStart, contentBlockStop, messageStop, metadata, exceptions.
			return 0
		}
	}
	var e tokenEvent
	_ = json.Unmarshal(data, &e)
	if d == "bedrock" {
		return bedrockTokens(ev.name, &e)
	}
	return e.mask()
}

// bedrockTokens reads a Bedrock Converse stream event, or an
// InvokeModelWithResponseStream chunk.
func bedrockTokens(name string, e *tokenEvent) tokenMask {
	switch name {
	case "contentBlockStart":
		if e.Start.ToolUse.Name != "" {
			return tokAnswerAll
		}
		return 0
	case "chunk":
		inner, err := base64.StdEncoding.DecodeString(e.Bytes)
		if err != nil {
			return 0
		}
		var ie tokenEvent
		if json.Unmarshal(inner, &ie) != nil {
			return 0
		}
		// Claude models answer in Anthropic's events, others in their own.
		k := ie.mask()
		if ie.OutputText != "" || ie.Generation != "" || ie.Completion != "" {
			k |= tokAnswerAll
		}
		for _, o := range ie.Outputs {
			if o.Text != "" {
				k |= tokAnswerAll
			}
		}
		return k
	}
	var delta struct {
		Text             string `json:"text"`
		ReasoningContent struct {
			Text            string `json:"text"`
			RedactedContent string `json:"redactedContent"`
		} `json:"reasoningContent"`
		ToolUse struct {
			Input string `json:"input"`
		} `json:"toolUse"`
	}
	_ = json.Unmarshal(e.Delta, &delta)
	var k tokenMask
	if delta.ReasoningContent.Text != "" || delta.ReasoningContent.RedactedContent != "" {
		k |= tokReasoning
	}
	if delta.Text != "" || delta.ToolUse.Input != "" {
		k |= tokAnswerAll
	}
	return k
}

// mask reads a JSON event of every dialect but Bedrock's Converse stream.
// The dialects' shapes do not overlap, so the dialect need not be known.
func (e *tokenEvent) mask() tokenMask {
	var k tokenMask
	// Responses events name themselves in type, whatever the vendor path.
	if len(e.Type) > len("response.") && e.Type[:len("response.")] == "response." {
		var delta string
		_ = json.Unmarshal(e.Delta, &delta)
		switch e.Type {
		case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
			if delta != "" {
				k |= tokReasoning
			}
		case "response.output_text.delta", "response.refusal.delta", "response.audio.delta",
			"response.audio.transcript.delta", "response.function_call_arguments.delta",
			"response.custom_tool_call_input.delta", "response.mcp_call_arguments.delta",
			"response.code_interpreter_call_code.delta":
			if delta != "" {
				k |= tokAnswerAll
			}
		case "response.image_generation_call.partial_image":
			if e.PartialImageB64 != "" {
				k |= tokAnswerAll
			}
		case "response.output_item.added", "response.output_item.done":
			switch e.Item.Type {
			case "function_call", "custom_tool_call", "mcp_call":
				// A tool call's name is output (semconv).
				if e.Item.Name != "" {
					k |= tokAnswerAll
				}
			case "reasoning":
				// Reasoning the model does not show still streams as an
				// opaque payload.
				if e.Item.EncryptedContent != "" {
					k |= tokReasoning
				}
			}
		}
		return k
	}
	switch e.Type {
	case "transcript.text.delta":
		var delta string
		_ = json.Unmarshal(e.Delta, &delta)
		if delta != "" {
			return tokAnswerAll
		}
		return 0
	case "image_generation.partial_image", "image_edit.partial_image",
		"image_generation.completed", "image_edit.completed":
		if e.B64JSON != "" || e.PartialImageB64 != "" {
			return tokAnswerAll
		}
		return 0
	case "content_block_start":
		switch e.ContentBlock.Type {
		case "tool_use", "server_tool_use", "mcp_tool_use":
			if e.ContentBlock.Name != "" {
				return tokAnswerAll
			}
		case "redacted_thinking":
			if e.ContentBlock.Data != "" {
				return tokReasoning
			}
		case "thinking":
			if e.ContentBlock.Thinking != "" {
				return tokReasoning
			}
		case "text":
			if e.ContentBlock.Text != "" {
				return tokAnswerAll
			}
		}
		return 0
	case "content_block_delta":
		var delta struct {
			Type        string `json:"type"`
			Text        string `json:"text"`
			Thinking    string `json:"thinking"`
			PartialJSON string `json:"partial_json"`
		}
		_ = json.Unmarshal(e.Delta, &delta)
		switch delta.Type {
		case "text_delta":
			if delta.Text != "" {
				return tokAnswerAll
			}
		case "input_json_delta":
			if delta.PartialJSON != "" {
				return tokAnswerAll
			}
		case "thinking_delta":
			if delta.Thinking != "" {
				return tokReasoning
			}
		}
		// signature_delta, citations_delta: no new output.
		return 0
	case "message_start", "message_delta", "message_stop", "content_block_stop", "ping", "error":
		return 0
	}
	for _, c := range e.Candidates {
		for _, p := range c.Content.Parts {
			switch {
			case p.Text != "" && p.Thought:
				k |= tokReasoning
			case p.Text != "", len(p.FunctionCall) > 0, len(p.InlineData) > 0, len(p.ExecutableCode) > 0:
				k |= tokAnswerAll
			}
		}
	}
	for i := range e.Choices {
		c := &e.Choices[i]
		k |= c.Delta.mask() | c.Message.mask()
		if c.Text != "" {
			k |= tokAnswerAll
		}
	}
	if e.Message != nil {
		k |= e.Message.mask()
	}
	if e.Thinking != "" {
		k |= tokReasoning
	}
	if e.Response != "" {
		k |= tokAnswerAll
	}
	return k
}

// eventsTokens is what a run of events carries.
func (d streamDialect) eventsTokens(events []streamEvent) tokenMask {
	var k tokenMask
	for _, ev := range events {
		k |= d.tokens(ev)
	}
	return k
}

// streamLandmarks reads the provider side of one upstream stream. On the
// pass-through path it frames the body the handler already keeps (its
// fullResponse) in place, so it copies and buffers nothing more.
//
// Decoding every event costs a few microseconds, so on the pass-through path
// it is done only until the first answer token. After that, each read's end
// and time are noted (reads), and the last token is found once the stream
// has ended (finish), by reading the events back from the end until one
// carries a token.
type streamLandmarks struct {
	timing  *streamTiming
	dialect streamDialect
	framer  *eventFramer
	// consumed is how much of the kept body has been framed.
	consumed int
	// reads: the kept body's length and the time after each read since the
	// first answer token.
	reads []landmarkRead
}

type landmarkRead struct {
	end int
	at  time.Time
}

// newStreamLandmarks reads a body of the given Content-Type and
// Content-Encoding. A compressed body (a pass-through caller that accepts
// one) cannot be read without decompressing it, which the pass-through path
// does not do: its token landmarks are left unmeasured (nil).
func newStreamLandmarks(t *streamTiming, contentType, contentEncoding string, d streamDialect) *streamLandmarks {
	if t == nil || (contentEncoding != "" && !strings.EqualFold(contentEncoding, "identity")) {
		return nil
	}
	return &streamLandmarks{timing: t, dialect: d, framer: newEventFramer(contentType)}
}

// observeBody frames what the kept body gained since the last call and marks
// the provider landmarks at the read's time. It returns what the new events
// carry, for the caller marks once the read has been relayed. Once the
// first answer token has been seen it only notes the read (see finish).
func (l *streamLandmarks) observeBody(body []byte, at time.Time) tokenMask {
	if l == nil || l.consumed > len(body) {
		return 0
	}
	if l.timing.providerFirstAnswerToken.Load() != 0 {
		l.reads = append(l.reads, landmarkRead{end: len(body), at: at})
		return 0
	}
	events, n := l.framer.feedView(body[l.consumed:])
	l.consumed += n
	return l.observeEvents(events, at)
}

// finish reads what is left of the kept body once the upstream has ended at
// time at: the events after the first answer token, for the last token, and
// a last event with no terminator. It returns what that last event carries,
// for the caller marks (it was relayed with its read).
func (l *streamLandmarks) finish(body []byte, at time.Time) tokenMask {
	if l == nil || l.consumed >= len(body) {
		return 0
	}
	rest := body[l.consumed:]
	l.consumed = len(body)
	if l.reads == nil {
		// Still before the first answer token: read as it came.
		events, n := l.framer.feedView(rest)
		var last tokenMask
		l.framer.buf = rest[n:]
		if ev := l.framer.flush(); ev != nil {
			last = l.dialect.tokens(*ev)
			events = append(events, *ev)
		}
		l.observeEvents(events, at)
		return last
	}
	// The last token is the last event carrying one, at the time of the
	// read that completed it. Events are read back from the end, so the
	// few after the last token (finish, usage, end) are all that is
	// decoded.
	raws := l.framer.splitView(rest)
	var last tokenMask
	end := len(body)
	for i := len(raws) - 1; i >= 0; i-- {
		k := l.dialect.tokens(l.framer.event(raws[i]))
		if i == len(raws)-1 && !l.framer.terminated(raws[i]) {
			last = k
		}
		if k != 0 {
			readAt := at
			for _, r := range l.reads {
				if r.end >= end {
					readAt = r.at
					break
				}
			}
			// The pass-through path runs no response filters, so
			// nothing was held before this read.
			l.timing.heldAtLastToken.Store(l.timing.responseFiltersInProvider.Load())
			l.timing.lastTokenAt.Store(readAt.UnixNano())
			break
		}
		end -= len(raws[i])
	}
	return last
}

// observeEvents marks the provider landmarks for events framed elsewhere
// (the response filters' framer).
func (l *streamLandmarks) observeEvents(events []streamEvent, at time.Time) tokenMask {
	if l == nil {
		return 0
	}
	k := l.dialect.eventsTokens(events)
	l.timing.markProvider(k, at)
	return k
}

// callerMarkWriter takes the caller landmarks on the bytes written to the
// caller, where they are not the upstream's reads: behind response filters
// or a tool-call hold, and on the translating bridges. It frames what is
// written (whole events, as these paths write them) and marks once a write
// carrying a token has gone out.
type callerMarkWriter struct {
	http.ResponseWriter
	timing  *streamTiming
	dialect streamDialect
	framer  *eventFramer
}

func newCallerMarkWriter(w http.ResponseWriter, t *streamTiming, contentType string, d streamDialect) http.ResponseWriter {
	if t == nil {
		return w
	}
	return &callerMarkWriter{ResponseWriter: w, timing: t, dialect: d, framer: newEventFramer(contentType)}
}

func (c *callerMarkWriter) Write(b []byte) (int, error) {
	n, err := c.ResponseWriter.Write(b)
	if n > 0 && !c.timing.callerDone() {
		c.timing.markCaller(c.dialect.eventsTokens(c.framer.feed(b[:n])), time.Now())
	}
	return n, err
}

func (c *callerMarkWriter) Flush() {
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (c *callerMarkWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }
