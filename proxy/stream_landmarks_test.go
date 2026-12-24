package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
)

// landmarkFixture is one stream as a vendor sends it, event by event, with
// the events that must set the provider landmarks (-1: none).
type landmarkFixture struct {
	name        string
	dialect     streamDialect
	contentType string
	events      [][]byte
	firstToken  int
	firstAnswer int
	lastToken   int
}

func sseEvents(events ...string) [][]byte {
	out := make([][]byte, len(events))
	for i, e := range events {
		out[i] = []byte(e + "\n\n")
	}
	return out
}

func lineEvents(events ...string) [][]byte {
	out := make([][]byte, len(events))
	for i, e := range events {
		out[i] = []byte(e + "\n")
	}
	return out
}

// invokeChunk is a Bedrock InvokeModelWithResponseStream chunk carrying the
// model's own event.
func invokeChunk(t *testing.T, inner string) []byte {
	return bedrockFrame(t, "chunk", map[string]string{"bytes": base64.StdEncoding.EncodeToString([]byte(inner))})
}

func landmarkFixtures(t *testing.T) []landmarkFixture {
	sse := "text/event-stream"
	return []landmarkFixture{
		{
			// A role-only chunk and a usage-only chunk are no tokens; the
			// first content is both the first token and the first answer.
			name: "openai chat", dialect: "openai", contentType: sse,
			events: sseEvents(
				`data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}`,
				`: keep-alive`,
				`data: {"id":"c1","choices":[{"index":0,"delta":{"content":"Hello"}}]}`,
				`data: {"id":"c1","choices":[{"index":0,"delta":{"content":" world"}}]}`,
				`data: {"id":"c1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
				`data: {"id":"c1","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}`,
				`data: [DONE]`),
			firstToken: 2, firstAnswer: 2, lastToken: 3,
		},
		{
			// CRLF line ends, whose blank line a read can cut anywhere.
			name: "openai chat crlf", dialect: "openai", contentType: sse,
			events: [][]byte{
				[]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\"}}]}\r\n\r\n"),
				[]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hi\"}}]}\r\n\r\n"),
				[]byte("data: [DONE]\r\n\r\n"),
			},
			firstToken: 1, firstAnswer: 1, lastToken: 1,
		},
		{
			name: "openai chat tool call", dialect: "openai", contentType: sse,
			events: sseEvents(
				`data: {"choices":[{"index":0,"delta":{"role":"assistant","content":null}}]}`,
				`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"read","arguments":""}}]}}]}`,
				`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"a\":1}"}}]}}]}`,
				`data: {"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
				`data: [DONE]`),
			firstToken: 1, firstAnswer: 1, lastToken: 2,
		},
		{
			// DeepSeek / vLLM reasoning_content on the chat completions shape.
			name: "openai-compatible reasoning", dialect: "openai", contentType: sse,
			events: sseEvents(
				`data: {"choices":[{"index":0,"delta":{"role":"assistant"}}]}`,
				`data: {"choices":[{"index":0,"delta":{"reasoning_content":"Let me think"}}]}`,
				`data: {"choices":[{"index":0,"delta":{"content":"42"}}]}`,
				`data: [DONE]`),
			firstToken: 1, firstAnswer: 2, lastToken: 2,
		},
		{
			name: "openai responses reasoning summary", dialect: "openai_responses", contentType: sse,
			events: sseEvents(
				"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r1\",\"status\":\"in_progress\"}}",
				"event: response.in_progress\ndata: {\"type\":\"response.in_progress\",\"response\":{\"id\":\"r1\"}}",
				"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"item\":{\"id\":\"rs1\",\"type\":\"reasoning\",\"summary\":[]}}",
				"event: response.reasoning_summary_part.added\ndata: {\"type\":\"response.reasoning_summary_part.added\",\"part\":{\"type\":\"summary_text\",\"text\":\"\"}}",
				"event: response.reasoning_summary_text.delta\ndata: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"Thinking\"}",
				"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"item\":{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[]}}",
				"event: response.content_part.added\ndata: {\"type\":\"response.content_part.added\",\"part\":{\"type\":\"output_text\",\"text\":\"\"}}",
				"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"Hi\"}",
				"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"usage\":{\"output_tokens\":5}}}"),
			firstToken: 4, firstAnswer: 7, lastToken: 7,
		},
		{
			// Reasoning the model keeps to itself arrives as an opaque payload.
			name: "openai responses opaque reasoning and function call", dialect: "openai_responses", contentType: sse,
			events: sseEvents(
				"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{}}",
				"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"item\":{\"type\":\"reasoning\",\"encrypted_content\":\"\"}}",
				"event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"reasoning\",\"encrypted_content\":\"gAAAA\"}}",
				"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"item\":{\"type\":\"function_call\",\"name\":\"read\",\"arguments\":\"\"}}",
				"event: response.function_call_arguments.delta\ndata: {\"type\":\"response.function_call_arguments.delta\",\"delta\":\"{}\"}",
				"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{}}"),
			firstToken: 2, firstAnswer: 3, lastToken: 4,
		},
		{
			// message_start and empty block starts are no tokens, nor is a
			// signature-only delta; thinking is reasoning.
			name: "anthropic thinking", dialect: "anthropic", contentType: sse,
			events: sseEvents(
				"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"role\":\"assistant\",\"content\":[],\"usage\":{\"input_tokens\":5,\"output_tokens\":1}}}",
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}",
				"event: ping\ndata: {\"type\":\"ping\"}",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"Let me see\"}}",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"EqQB\"}}",
				"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}",
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hi\"}}",
				"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}",
				"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":9}}",
				"event: message_stop\ndata: {\"type\":\"message_stop\"}"),
			firstToken: 3, firstAnswer: 7, lastToken: 7,
		},
		{
			name: "anthropic redacted thinking and tool use", dialect: "anthropic", contentType: sse,
			events: sseEvents(
				"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"content\":[]}}",
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"redacted_thinking\",\"data\":\"EmwKAhgB\"}}",
				"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}",
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"tu1\",\"name\":\"read\",\"input\":{}}}",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"\"}}",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"a\\\":1}\"}}",
				"event: message_stop\ndata: {\"type\":\"message_stop\"}"),
			firstToken: 1, firstAnswer: 3, lastToken: 5,
		},
		{
			// thought parts are reasoning; a part with only a thought
			// signature and a usage-only chunk carry nothing.
			name: "gemini sse thought", dialect: "google_ai", contentType: sse,
			events: sseEvents(
				`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"","thoughtSignature":"CiQB"}]}}]}`,
				`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"Pondering","thought":true}]}}]}`,
				`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"Answer"}]}}]}`,
				`data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"read","args":{}}}]},"finishReason":"STOP"}]}`,
				`data: {"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":4}}`),
			firstToken: 1, firstAnswer: 2, lastToken: 3,
		},
		{
			// streamGenerateContent without alt=sse: one JSON array.
			name: "vertex json array", dialect: "vertex", contentType: "application/json",
			events: [][]byte{
				[]byte(`[{"candidates":[{"content":{"role":"model","parts":[{"text":"Hmm","thought":true}]}}]}`),
				[]byte("\n,\r\n" + `{"candidates":[{"content":{"role":"model","parts":[{"text":"Yes"}]}}]}`),
				[]byte("\n,\r\n" + `{"usageMetadata":{"candidatesTokenCount":2}}`),
				[]byte("\n]"),
			},
			firstToken: 0, firstAnswer: 1, lastToken: 1,
		},
		{
			name: "ollama ndjson thinking", dialect: "ollama", contentType: "application/x-ndjson",
			events: lineEvents(
				`{"model":"qwen3","message":{"role":"assistant","content":""},"done":false}`,
				`{"model":"qwen3","message":{"role":"assistant","content":"","thinking":"Hmm"},"done":false}`,
				`{"model":"qwen3","message":{"role":"assistant","content":"Yes"},"done":false}`,
				`{"model":"qwen3","message":{"role":"assistant","content":""},"done":true,"eval_count":3}`),
			firstToken: 1, firstAnswer: 2, lastToken: 2,
		},
		{
			// Converse: messageStart, an empty block start and a
			// signature-only reasoning delta carry nothing.
			name: "bedrock converse reasoning", dialect: "bedrock", contentType: "application/vnd.amazon.eventstream",
			events: [][]byte{
				bedrockFrame(t, "messageStart", map[string]any{"role": "assistant"}),
				bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"reasoningContent": map[string]any{"text": "Thinking"}}}),
				bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"reasoningContent": map[string]any{"signature": "sig"}}}),
				bedrockFrame(t, "contentBlockStop", map[string]any{"contentBlockIndex": 0}),
				bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 1, "delta": map[string]any{"text": "Hi"}}),
				bedrockFrame(t, "contentBlockStart", map[string]any{"contentBlockIndex": 2, "start": map[string]any{"toolUse": map[string]any{"toolUseId": "t1", "name": "send"}}}),
				bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 2, "delta": map[string]any{"toolUse": map[string]any{"input": "{}"}}}),
				bedrockFrame(t, "messageStop", map[string]any{"stopReason": "tool_use"}),
				bedrockFrame(t, "metadata", map[string]any{"usage": map[string]any{"inputTokens": 3, "outputTokens": 4}}),
			},
			firstToken: 1, firstAnswer: 4, lastToken: 6,
		},
		{
			// InvokeModelWithResponseStream: each chunk carries the model's
			// own event, base64 (here Claude's).
			name: "bedrock native invoke stream", dialect: "bedrock", contentType: "application/vnd.amazon.eventstream",
			events: [][]byte{
				invokeChunk(t, `{"type":"message_start","message":{"id":"m1","content":[]}}`),
				invokeChunk(t, `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`),
				invokeChunk(t, `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Hmm"}}`),
				invokeChunk(t, `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Yes"}}`),
				invokeChunk(t, `{"type":"message_stop","amazon-bedrock-invocationMetrics":{"outputTokenCount":2}}`),
			},
			firstToken: 2, firstAnswer: 3, lastToken: 3,
		},
	}
}

// at is the time of read (or write) i in the fixture tests.
func at(i int) time.Time { return time.Unix(0, int64(i+1)*int64(time.Millisecond)) }

// eventOf is the event a landmark was taken on, from its time (-1: none).
func eventOf(ts time.Time) int {
	if ts.IsZero() {
		return -1
	}
	return int(ts.UnixNano()/int64(time.Millisecond)) - 1
}

// The provider landmarks are set by the first event carrying a token and the
// first carrying an answer token, never by start, role, usage, signature,
// keep-alive or end events, however the reads cut the events.
func TestStreamLandmarks_ProviderFixtures(t *testing.T) {
	for _, fx := range landmarkFixtures(t) {
		t.Run(fx.name, func(t *testing.T) {
			// One read per event: the landmark is the event's read.
			timing := newStreamTiming(time.Unix(0, 0))
			l := newStreamLandmarks(timing, fx.contentType, "", fx.dialect)
			var body bytes.Buffer
			for i, ev := range fx.events {
				body.Write(ev)
				l.observeBody(body.Bytes(), at(i))
			}
			l.finish(body.Bytes(), at(len(fx.events)))
			got := timing.landmarks()
			assert.Equal(t, fx.firstToken, eventOf(got.ProviderFirstToken), "first token")
			assert.Equal(t, fx.firstAnswer, eventOf(got.ProviderFirstAnswerToken), "first answer token")
			assert.Equal(t, fx.lastToken, eventOf(got.LastTokenAt), "last token")

			// Reads of every size: the landmark is the read that completed
			// the event.
			whole := bytes.Join(fx.events, nil)
			ends := make([]int, len(fx.events))
			for i, n := 0, 0; i < len(fx.events); i++ {
				n += len(fx.events[i])
				ends[i] = n
			}
			for _, size := range []int{1, 3, 7, 64, len(whole)} {
				readOf := func(ev int) int {
					if ev < 0 {
						return -1
					}
					return (ends[ev] - 1) / size
				}
				timing := newStreamTiming(time.Unix(0, 0))
				l := newStreamLandmarks(timing, fx.contentType, "", fx.dialect)
				var body bytes.Buffer
				read := 0
				for off := 0; off < len(whole); off += size {
					body.Write(whole[off:min(off+size, len(whole))])
					l.observeBody(body.Bytes(), at(read))
					read++
				}
				l.finish(body.Bytes(), at(read))
				got := timing.landmarks()
				assert.Equal(t, readOf(fx.firstToken), eventOf(got.ProviderFirstToken), "first token, reads of %d", size)
				assert.Equal(t, readOf(fx.firstAnswer), eventOf(got.ProviderFirstAnswerToken), "first answer, reads of %d", size)
				assert.Equal(t, readOf(fx.lastToken), eventOf(got.LastTokenAt), "last token, reads of %d", size)
			}
		})
	}
}

// The caller side, read on the writes (behind filters, a hold or a bridge),
// gives the same events as the provider side.
func TestStreamLandmarks_CallerWriterFixtures(t *testing.T) {
	for _, fx := range landmarkFixtures(t) {
		t.Run(fx.name, func(t *testing.T) {
			timing := newStreamTiming(time.Unix(0, 0))
			rec := httptest.NewRecorder()
			w := newCallerMarkWriter(rec, timing, fx.contentType, fx.dialect).(*callerMarkWriter)
			for _, ev := range fx.events {
				_, err := w.Write(ev)
				require.NoError(t, err)
			}
			assert.Equal(t, bytes.Join(fx.events, nil), rec.Body.Bytes(), "written as it came")
			got := timing.landmarks()
			assert.False(t, got.CallerFirstToken.IsZero(), "caller first token")
			assert.False(t, got.CallerFirstAnswerToken.IsZero(), "caller first answer token")
			assert.False(t, got.CallerFirstAnswerToken.Before(got.CallerFirstToken))
			if fx.firstToken == fx.firstAnswer {
				assert.Equal(t, got.CallerFirstToken, got.CallerFirstAnswerToken)
			}
		})
	}
}

// A compressed pass-through body is not read: its token landmarks stay
// unmeasured rather than wrong.
func TestStreamLandmarks_CompressedBodyIsNotRead(t *testing.T) {
	timing := newStreamTiming(time.Now())
	assert.Nil(t, newStreamLandmarks(timing, "text/event-stream", "gzip", "openai"))
	assert.NotNil(t, newStreamLandmarks(timing, "text/event-stream", "identity", "openai"))
	var l *streamLandmarks
	assert.Zero(t, l.observeBody([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n"), time.Now()))
	assert.True(t, timing.landmarks().ProviderFirstToken.IsZero())
}

// The inner loopback hop's landmarks take the caller side and the start from
// the outer hop it links; the link holds only for the gateway's own hop.
func TestStreamLandmarks_LoopbackLink(t *testing.T) {
	outer := newStreamTiming(time.Unix(0, 0))
	outer.markCaller(tokAnswerAll, at(9))
	key := outer.loopbackKey()
	assert.Equal(t, key, outer.loopbackKey(), "registered once")

	req := httptest.NewRequest(http.MethodPost, "/llm/call/x/v1/chat/completions", nil)
	req.Header.Set(hdrInternalStreamTiming, key)

	// Without the hop token the header is ignored.
	inner := newStreamTiming(time.Unix(0, int64(5*time.Millisecond)))
	linkOuterTiming(req, inner)
	assert.Nil(t, inner.outer)

	req.Header.Set(hdrInternalHop, internalHopToken)
	req.RemoteAddr = "127.0.0.1:1234"
	linkOuterTiming(req, inner)
	require.Same(t, outer, inner.outer)
	inner.markProvider(tokAnswerAll, at(4))
	got := inner.landmarks()
	assert.Equal(t, time.Unix(0, 0), got.Start, "the outer hop's start")
	assert.Equal(t, 9, eventOf(got.CallerFirstToken), "the outer hop's caller side")
	assert.Equal(t, 4, eventOf(got.ProviderFirstToken))

	outer.releaseLoopback()
	other := newStreamTiming(time.Now())
	linkOuterTiming(req, other)
	assert.Nil(t, other.outer, "released")

	// The marker never reaches a vendor.
	h := http.Header{}
	h.Set(hdrInternalStreamTiming, key)
	stripFailoverHeaders(h)
	assert.Empty(t, h.Get(hdrInternalStreamTiming))
}

// slowStreamFlagger holds every streamed evaluation for a while, as a remote
// guardrail does.
type slowStreamFlagger struct{ delay time.Duration }

func (slowStreamFlagger) Capabilities() guardrails.Capabilities { return guardrails.Capabilities{} }

func (s slowStreamFlagger) Classify(context.Context, guardrails.Input) (guardrails.Verdict, error) {
	time.Sleep(s.delay)
	return guardrails.Verdict{}, nil
}

var registerSlowFlagger sync.Once

const slowFlaggerDelay = 300 * time.Millisecond

func slowResponseGuardrail() *models.Filter {
	registerSlowFlagger.Do(func() {
		guardrails.RegisterSpec(guardrails.Spec{Name: "test_slow", DisplayName: "slow", OpenDetectors: true})
		guardrails.RegisterFactory("test_slow", func(guardrails.Config) (guardrails.Provider, error) {
			return slowStreamFlagger{delay: slowFlaggerDelay}, nil
		})
	})
	return &models.Filter{Name: "slow", Kind: models.FilterKindGuardrail, ResponseFilter: true, Config: models.JSONMap{
		"provider": "test_slow", "detectors": []any{map[string]any{"name": "x"}}, "on_detect": "block",
		"stream": map[string]any{"evaluate_every_chars": 1}, "timeout_ms": noTimeoutMs,
	}}
}

// pacedSSE serves events, flushing each. A duration among them is a pause, a
// func() is called in its turn (awaitStep).
func pacedSSE(contentType string, events ...any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		for _, e := range events {
			switch v := e.(type) {
			case time.Duration:
				time.Sleep(v)
			case func():
				v()
			case string:
				_, _ = w.Write([]byte(v))
				w.(http.Flusher).Flush()
			case []byte:
				_, _ = w.Write(v)
				w.(http.Flusher).Flush()
			}
		}
	}
}

const (
	anthropicStreamReq = `{"model":"claude-x","stream":true,"max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`
	openAIStreamReq    = `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`
)

// slowAnthropic sends message_start at once and its first text after delay.
func slowAnthropic(delay time.Duration) http.HandlerFunc {
	return pacedSSE("text/event-stream",
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"content\":[],\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
		delay,
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello\"}}\n\n",
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
}

// assertNear is for times a test computes itself. One taken from a real call
// depends on the machine's load: assertBetween.
func assertNear(t *testing.T, want, got, tolerance time.Duration, what string) {
	t.Helper()
	assert.True(t, got >= want-tolerance && got <= want+tolerance, "%s = %v, want %v ± %v", what, got, want, tolerance)
}

// A vendor that opens with message_start at once and sends its first text
// 800 ms later: the first token is the text, not the first read.
func TestStreamLandmarks_MockVendorFirstTokenNotFirstByte(t *testing.T) {
	var h *failoverHarness
	timing := func() *streamTiming { return h.timingFor("/llm/stream/") }
	clock := &callClock{}
	h = newFailoverHarness(t, clock.vendor(pacedSSE("text/event-stream",
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"content\":[],\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n",
		func() {
			awaitStep(t, "the first byte", func() bool { return !timing().landmarks().ProviderFirstByte.IsZero() })
		},
		800*time.Millisecond,
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello\"}}\n\n",
		// Without filters the caller gets the read as it came, not with a later one.
		func() {
			awaitStep(t, "the caller's first token", func() bool { return timing().callerFirstToken.Load() != 0 })
		},
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.ANTHROPIC
		primary.Failover = models.LLMFailover{}
	})
	resp, body := clock.call(func() (*http.Response, []byte) {
		return h.post("/llm/stream/primary/v1/messages", anthropicStreamReq)
	})
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	require.Contains(t, string(body), "Hello")

	got := timing().landmarks()
	require.False(t, got.CallerFirstToken.IsZero())
	assertBetween(t, clock.vendorTook(t, 1), got.CallerFirstToken.Sub(got.Start), clock.whole(), "caller first token")
	assert.GreaterOrEqual(t, got.ProviderFirstToken.Sub(got.ProviderFirstByte), 800*time.Millisecond, "the first byte is message_start")
	assertBetween(t, clock.vendorTook(t, 1), got.ProviderFirstToken.Sub(got.UpstreamSentAt), clock.whole(), "provider first token")
	assert.Equal(t, got.ProviderFirstToken, got.ProviderFirstAnswerToken, "no reasoning")
	assert.Equal(t, got.CallerFirstToken, got.CallerFirstAnswerToken)
	assert.Equal(t, got.ProviderFirstToken, got.LastTokenAt, "one text event")
	assert.False(t, got.CallerFirstToken.Before(got.ProviderFirstToken))
}

// Behind a response filter that holds each evaluation, and behind a tool-call
// hold, the caller gets its first token later than the provider sent it, by
// the hold.
func TestStreamLandmarks_ResponseFilterHold(t *testing.T) {
	t.Run("guardrail", func(t *testing.T) {
		h := newFailoverHarness(t, slowAnthropic(100*time.Millisecond), serveOpenAIText("never"), func(primary, _ *models.LLM) {
			primary.Vendor = models.ANTHROPIC
			primary.Failover = models.LLMFailover{}
			primary.Filters = []*models.Filter{slowResponseGuardrail()}
		})
		clock := &callClock{}
		resp, body := clock.call(func() (*http.Response, []byte) {
			return h.post("/llm/stream/primary/v1/messages", anthropicStreamReq)
		})
		require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
		require.Contains(t, string(body), "Hello")
		got := h.timingFor("/llm/stream/").landmarks()
		require.False(t, got.ProviderFirstToken.IsZero())
		require.False(t, got.CallerFirstToken.IsZero())
		hold := got.CallerFirstToken.Sub(got.ProviderFirstToken)
		assert.GreaterOrEqual(t, hold, slowFlaggerDelay, "response filter hold")
		assert.False(t, got.CallerFirstToken.Add(slowFlaggerDelay).After(clock.done), "the check at the stream's end comes after the first token")
	})
	t.Run("tool call hold", func(t *testing.T) {
		const argsDelay = 300 * time.Millisecond
		var h *failoverHarness
		clock := &callClock{}
		serve := clock.vendor(pacedSSE("text/event-stream",
			"data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\"}}]}\n\n",
			"data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"read\",\"arguments\":\"\"}}]}}]}\n\n",
			func() {
				awaitStep(t, "the call's first event", func() bool { return h.timingFor("/llm/stream/").providerFirstToken.Load() != 0 })
			},
			argsDelay,
			"data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"{\\\"a\\\":1}\"}}]}}]}\n\n",
			"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n",
			"data: [DONE]\n\n"))
		h = newFailoverHarness(t, serve, serveOpenAIText("never"), func(primary, _ *models.LLM) {
			primary.Failover = models.LLMFailover{}
			primary.Filters = []*models.Filter{streamCallGuardrail(true)}
		})
		resp, body := clock.call(func() (*http.Response, []byte) {
			return h.post("/llm/stream/primary/v1/chat/completions", openAIStreamReq)
		})
		require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
		require.Contains(t, string(body), `"name":"read"`)
		got := h.timingFor("/llm/stream/").landmarks()
		require.False(t, got.ProviderFirstToken.IsZero())
		require.False(t, got.CallerFirstToken.IsZero())
		require.False(t, got.LastTokenAt.IsZero())
		// The hold is counted: the caller gets the call only once the
		// gateway has read its arguments, which the vendor sends argsDelay
		// after the gateway has read the call's first event.
		assert.False(t, got.CallerFirstToken.Before(got.LastTokenAt), "the caller's first token waits for the arguments")
		assertBetween(t, argsDelay, got.CallerFirstToken.Sub(got.ProviderFirstToken), clock.since(t, 1), "tool call hold")
	})
}

// On the translating bridges the provider landmarks are taken on the
// upstream's events in the inner hop, the caller's on the translated stream
// the outer hop writes, and the inner hop's landmarks carry both.
func TestStreamLandmarks_TranslatedPaths(t *testing.T) {
	const delay = 300 * time.Millisecond
	// The vendor ends its stream only once the caller has the first token, so
	// the gateway passes it on as it comes.
	callerHasIt := func(t *testing.T, h **failoverHarness, outerPrefix string) func() {
		return func() {
			awaitStep(t, "the caller's first token", func() bool { return (*h).timingFor(outerPrefix).callerFirstToken.Load() != 0 })
		}
	}
	check := func(t *testing.T, h *failoverHarness, clock *callClock, outerPrefix string) {
		t.Helper()
		outer, inner := h.timingFor(outerPrefix), h.timingFor("/llm/call/")
		require.NotNil(t, outer)
		require.NotNil(t, inner)
		require.Same(t, outer, inner.outer, "the inner hop links the outer one")
		got := inner.landmarks()
		require.False(t, got.ProviderFirstToken.IsZero(), "provider first token")
		require.False(t, got.CallerFirstToken.IsZero(), "caller first token")
		assert.Equal(t, outer.start, got.Start)
		assert.GreaterOrEqual(t, clock.vendorTook(t, 1), delay)
		assertBetween(t, clock.vendorTook(t, 1), got.ProviderFirstToken.Sub(got.UpstreamSentAt), clock.whole(), "provider first token")
		assert.False(t, got.CallerFirstToken.Before(got.ProviderFirstToken), "the caller gets it after the provider sent it")
		assert.True(t, inner.callerFirstToken.Load() != 0, "the inner hop's own writes to the loopback are marked too")
	}

	t.Run("/ai/ openai", func(t *testing.T) {
		var h *failoverHarness
		clock := &callClock{}
		serve := clock.vendor(pacedSSE("text/event-stream",
			"data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"\"}}]}\n\n",
			delay,
			"data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hello\"}}]}\n\n",
			callerHasIt(t, &h, "/ai/"),
			"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n",
			"data: [DONE]\n\n"))
		h = newFailoverHarness(t, serve, serveOpenAIText("never"), func(primary, _ *models.LLM) {
			primary.Failover = models.LLMFailover{}
		})
		resp, body := clock.call(func() (*http.Response, []byte) {
			return h.post("/ai/primary/v1/chat/completions", openAIStreamReq)
		})
		require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
		require.Contains(t, string(body), "Hello")
		check(t, h, clock, "/ai/")
	})

	bedrockReply := func(t *testing.T, afterText func()) http.HandlerFunc {
		return pacedSSE("application/vnd.amazon.eventstream",
			bedrockFrame(t, "messageStart", map[string]any{"role": "assistant"}),
			delay,
			bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": "Hello"}}),
			afterText,
			bedrockFrame(t, "contentBlockStop", map[string]any{"contentBlockIndex": 0}),
			bedrockFrame(t, "messageStop", map[string]any{"stopReason": "end_turn"}),
			bedrockFrame(t, "metadata", map[string]any{"usage": map[string]any{"inputTokens": 3, "outputTokens": 1}}))
	}
	bedrock := func(t *testing.T, outerPrefix string) (*failoverHarness, *callClock) {
		var h *failoverHarness
		clock := &callClock{}
		h = bedrockHarness(t, &bedrockRecorder{handler: clock.vendor(bedrockReply(t, callerHasIt(t, &h, outerPrefix)))})
		return h, clock
	}

	t.Run("/ai/ bedrock bridge", func(t *testing.T) {
		h, clock := bedrock(t, "/ai/")
		resp, body := clock.call(func() (*http.Response, []byte) {
			return h.post("/ai/primary/v1/chat/completions", `{"model":"anthropic.claude-3","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		})
		require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
		require.Contains(t, string(body), "Hello")
		check(t, h, clock, "/ai/")
		waitForBedrockAnalytics(t, h)
	})

	t.Run("/anthropic/ bedrock bridge", func(t *testing.T) {
		h, clock := bedrock(t, "/anthropic/")
		resp, body := clock.call(func() (*http.Response, []byte) {
			return h.post("/anthropic/primary/v1/messages", anthropicStreamReq)
		})
		require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
		require.Contains(t, string(body), "Hello")
		check(t, h, clock, "/anthropic/")
		waitForBedrockAnalytics(t, h)
	})
}

// waitForBedrockAnalytics waits for a native Bedrock stream's analytics. They
// run on a goroutine goAnalyze does not track, so wait for the chat record
// (written after the token metrics) first: a test that returns earlier races
// the next test's metrics.Init.
func waitForBedrockAnalytics(t *testing.T, h *failoverHarness) {
	t.Helper()
	waitForAnalytics(t, h.db, 1)
	h.proxy.waitForAnalyzers()
}

// The classifier reads every event of every stream; it must stay cheap.
func BenchmarkStreamLandmarks_OpenAIChat(b *testing.B) {
	var body bytes.Buffer
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&body, "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"tok%d \"},\"finish_reason\":null}]}\n\n", i)
	}
	body.WriteString("data: [DONE]\n\n")
	whole := body.Bytes()
	b.SetBytes(int64(len(whole)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		l := newStreamLandmarks(newStreamTiming(time.Now()), "text/event-stream", "", "openai")
		now := time.Now()
		for off := 0; off < len(whole); off += 1024 {
			l.observeBody(whole[:min(off+1024, len(whole))], now)
		}
		l.finish(whole, now)
	}
}

// A caller that accepts gzip, and a vendor that compresses whenever it is
// asked to: the gateway reads the stream as text (the transport asks for
// gzip and decompresses), so the landmarks are measured, and the caller gets
// the stream uncompressed.
func TestStreamLandmarks_CompressingVendor(t *testing.T) {
	sawGzip := make(chan bool, 1)
	clock := &callClock{}
	serve := func(w http.ResponseWriter, r *http.Request) {
		gz := strings.Contains(r.Header.Get("Accept-Encoding"), "gzip")
		sawGzip <- gz
		w.Header().Set("Content-Type", "text/event-stream")
		if !gz {
			clock.vendor(slowAnthropic(100*time.Millisecond))(w, r)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		zw := gzip.NewWriter(w)
		clock.vendor(slowAnthropic(100*time.Millisecond))(gzipFlushWriter{w, zw}, r)
		_ = zw.Close()
	}
	h := newFailoverHarness(t, serve, serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.ANTHROPIC
		primary.Failover = models.LLMFailover{}
	})
	resp, body := clock.call(func() (*http.Response, []byte) {
		return h.post("/llm/stream/primary/v1/messages", anthropicStreamReq, "Accept-Encoding", "gzip, deflate, br")
	})
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	assert.True(t, <-sawGzip, "the vendor was asked for gzip (by the transport)")
	assert.Empty(t, resp.Header.Get("Content-Encoding"))
	assert.Contains(t, string(body), "Hello", "relayed uncompressed")

	got := h.timingFor("/llm/stream/").landmarks()
	require.False(t, got.ProviderFirstToken.IsZero(), "provider first token measured")
	require.False(t, got.CallerFirstToken.IsZero(), "caller first token measured")
	assertBetween(t, clock.vendorTook(t, 2), got.ProviderFirstToken.Sub(got.UpstreamSentAt), clock.whole(), "provider first token")
}

// gzipFlushWriter compresses a handler's writes and flushes each through.
type gzipFlushWriter struct {
	http.ResponseWriter
	zw *gzip.Writer
}

func (g gzipFlushWriter) Write(b []byte) (int, error) { return g.zw.Write(b) }

func (g gzipFlushWriter) Flush() {
	_ = g.zw.Flush()
	g.ResponseWriter.(http.Flusher).Flush()
}

// The native Bedrock stream takes no first-chunk landmark in this change,
// so its OTel output (time per output token) is as before.
func TestStreamLandmarks_BedrockNativeKeepsOTel(t *testing.T) {
	h := bedrockHarness(t, &bedrockRecorder{reply: bedrockStream(t, "Sure. ", `{"to":"x"}`)})
	resp, body := h.postBedrock("/llm/stream/primary/model/anthropic.claude-3/converse-stream", richConverse)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	got := h.timingFor("/llm/stream/").landmarks()
	assert.True(t, got.ProviderFirstByte.IsZero(), "no first-chunk landmark on the native Bedrock stream")
	assert.False(t, got.ProviderFirstToken.IsZero())
	assert.False(t, got.CallerFirstToken.IsZero())
	waitForBedrockAnalytics(t, h)
}

// A large first event (a partial image) arriving in 1 KB reads is not
// searched again from its start on every read.
func BenchmarkStreamLandmarks_LargeEvent(b *testing.B) {
	event := []byte("event: response.image_generation_call.partial_image\ndata: {\"type\":\"response.image_generation_call.partial_image\",\"partial_image_b64\":\"" +
		strings.Repeat("A", 1<<20) + "\"}\n\n")
	b.SetBytes(int64(len(event)))
	for i := 0; i < b.N; i++ {
		l := newStreamLandmarks(newStreamTiming(time.Now()), "text/event-stream", "", "openai_responses")
		now := time.Now()
		for off := 1024; ; off += 1024 {
			l.observeBody(event[:min(off, len(event))], now)
			if off >= len(event) {
				break
			}
		}
		if l.timing.providerFirstAnswerToken.Load() == 0 {
			b.Fatal("the image was not read")
		}
	}
}
