package proxy

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"math"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// longWire writes a stream of one format: a start, any number of events that
// are mostly padding, and an end with the usage.
type longWire struct {
	name        string
	vendor      models.Vendor
	dialect     streamDialect
	contentType string
	start, end  string
	event       string // text "word ", and pad bytes that are no text
}

func longWires(t *testing.T, pad int) []longWire {
	p := strings.Repeat("x", pad)
	return []longWire{
		{"openai", models.OPENAI, "openai", "text/event-stream",
			`data: {"model":"gpt-4o","choices":[{"delta":{"role":"assistant"}}]}` + "\n\n",
			`data: {"model":"gpt-4o","choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":700,"completion_tokens":500}}` + "\n\ndata: [DONE]\n\n",
			`data: {"model":"gpt-4o","obfuscation":"` + p + `","choices":[{"delta":{"content":"word "}}]}` + "\n\n"},
		{"anthropic", models.ANTHROPIC, "anthropic", "text/event-stream",
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"gpt-4o\",\"usage\":{\"input_tokens\":700,\"output_tokens\":1}}}\n\n" +
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":500}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"pad\":\"" + p + "\",\"delta\":{\"type\":\"text_delta\",\"text\":\"word \"}}\n\n"},
		{"google", models.GOOGLEAI, "google_ai", "application/json",
			`[{"candidates":[{"content":{"parts":[{"text":"word "}]}}],"modelVersion":"gpt-4o"}`,
			",\r\n" + `{"candidates":[{"content":{"parts":[{"text":""}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":700,"candidatesTokenCount":500},"modelVersion":"gpt-4o"}` + "\n]",
			",\r\n" + `{"candidates":[{"content":{"parts":[{"text":"word "}]}}],"pad":"` + p + `","modelVersion":"gpt-4o"}`},
		{"ollama", models.OLLAMA, "ollama", "application/x-ndjson",
			`{"model":"gpt-4o","message":{"role":"assistant","content":"word "},"done":false}` + "\n",
			`{"model":"gpt-4o","message":{"content":""},"done":true,"done_reason":"stop","prompt_eval_count":700,"eval_count":500}` + "\n",
			`{"model":"gpt-4o","pad":"` + p + `","message":{"role":"assistant","content":"word "},"done":false}` + "\n"},
		{"bedrock", models.BEDROCK, "bedrock", "application/vnd.amazon.eventstream",
			string(bedrockFrame(t, "messageStart", map[string]any{"role": "assistant"})),
			string(bedrockFrame(t, "messageStop", map[string]any{"stopReason": "end_turn"})) +
				string(bedrockFrame(t, "metadata", map[string]any{"usage": map[string]any{"inputTokens": 700, "outputTokens": 500}})),
			string(bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "p": p, "delta": map[string]any{"text": "word "}}))},
	}
}

func longWireOf(t *testing.T, name string, pad int) longWire {
	t.Helper()
	for _, w := range longWires(t, pad) {
		if w.name == name {
			return w
		}
	}
	require.FailNow(t, "no such wire", name)
	return longWire{}
}

// serve answers with at least size bytes, then the end. atEnd runs before it.
func (l longWire) serve(size int, atEnd func()) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", l.contentType)
		_, _ = io.WriteString(w, l.start)
		for n := 0; n < size; n += len(l.event) {
			if _, err := io.WriteString(w, l.event); err != nil {
				return
			}
		}
		w.(http.Flusher).Flush()
		if atEnd != nil {
			atEnd()
		}
		_, _ = io.WriteString(w, l.end)
	}
}

// held is the memory a keptStream holds, unused capacity included.
func (k *keptStream) held() int {
	n := cap(k.all) + cap(k.start) + cap(k.before) + cap(k.end) + cap(k.head) + cap(k.tail)
	if k.framer != nil {
		n += cap(k.framer.buf)
	}
	return n
}

// What is kept of a stream has a bound however long the stream is, and still
// reads as a stream: its start, its end and its usage.
// Not parallel, like the others that only take the processor's time: tests of
// the time limits run in parallel.
func TestKeptStream_Bound(t *testing.T) {
	const limit = 1 << 20
	for _, l := range longWires(t, 200) {
		if l.vendor == models.BEDROCK {
			continue // its streams are not kept this way
		}
		for _, read := range []int{7, 1024, 100_000} {
			t.Run(fmt.Sprintf("%s/%d", l.name, read), func(t *testing.T) {
				k := newKeptStream(limit, l.contentType, l.dialect, true)
				events := 8 * limit / len(l.event)
				all := l.start + strings.Repeat(l.event, events) + l.end
				most := 0
				for b := []byte(all); len(b) > 0; {
					n := min(read, len(b))
					k.add(b[:n])
					b = b[n:]
					most = max(most, k.held())
				}
				assert.LessOrEqual(t, most, 2*limit, "the limit, the start and end taken from it, and what append leaves unused")
				got := k.bytes()
				assert.Less(t, len(got), limit)
				assert.True(t, bytes.HasPrefix(got, []byte(l.start)))
				assert.True(t, bytes.HasSuffix(got, []byte(l.end)))
				assert.True(t, k.past)
				assert.GreaterOrEqual(t, k.text, events*len("word "), "text that was dropped counts")
				cut := cutStream{upstreamStatus: http.StatusOK, contentType: l.contentType, dialect: l.dialect}
				assert.True(t, k.ended(cut))
				_, text := wholeEvents(got, l.contentType, l.dialect)
				assert.Equal(t, strings.Count(text, "word "), strings.Count(string(got), "word "), "every kept event is whole")
			})
		}
	}
}

func TestKeptStream_BelowTheLimitIsWhole(t *testing.T) {
	t.Parallel()
	k := newKeptStream(100, "text/event-stream", "openai", false)
	k.add(bytes.Repeat([]byte("a"), 60))
	k.add(bytes.Repeat([]byte("b"), 40))
	assert.False(t, k.past)
	assert.Equal(t, strings.Repeat("a", 60)+strings.Repeat("b", 40), string(k.bytes()))
}

// No limit the setting takes is too large to add one to.
func TestPlainJSONAnswer_LargestLimit(t *testing.T) {
	t.Parallel()
	resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"a":1}`))}
	body, _, whole, err := plainJSONAnswer(resp, (&Config{MaxResponseBytes: math.MaxInt64}).maxResponseBytes())
	require.NoError(t, err)
	assert.True(t, whole)
	assert.Equal(t, `{"a":1}`, string(body))
}

// What the gateway holds of a stream to screen it has one limit, added up.
func TestHeldToScreen(t *testing.T) {
	t.Parallel()
	text, hold, framer := newStreamText("openai"), newToolCallHold("openai"), newEventFramer("text/event-stream")
	text.WriteString("1")
	text.held, hold.queue, framer.buf = make([]byte, 20), make([]byte, 300), make([]byte, 4000)
	assert.Equal(t, 1+20+300+4000, heldToScreen(text, hold, framer))
	assert.Equal(t, 1+20+4000, heldToScreen(text, nil, framer))
}

// An answer below the limit keeps what it always had, whatever the filters hold
// of it: its body for the response plugins, and its context ledger row (Bedrock's
// own API has none). It takes up to about 2.5 times the limit. Not parallel: it
// measures the heap, and the ledger is the process's.
func TestLongStream_BelowTheLimitLosesNothing(t *testing.T) {
	const limit = 1 << 20
	for _, name := range []string{"openai", "anthropic", "bedrock"} {
		for _, filtered := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/filtered=%v", name, filtered), func(t *testing.T) {
				l := longWireOf(t, name, 0)
				text := strings.Repeat("word ", 80)
				l.event = strings.Replace(l.event, "word ", text, 1)
				size := limit * 95 / 100
				if l.vendor == models.BEDROCK {
					l.event = string(bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": text}}))
				}
				var filters []*models.Filter
				if filtered {
					filters = append(filters, forbiddenResponseGuardrail())
				}
				want, got := l.sum(size), newHashed()
				var during atomic.Uint64
				h := l.harness(t, l.serve(size, func() {
					sent := want.n.Load() - int64(len(l.end))
					for wait := time.Now().Add(2 * time.Minute); got.n.Load() < sent && time.Now().Before(wait); {
						time.Sleep(time.Millisecond)
					}
					assert.Equal(t, sent, got.n.Load())
					during.Store(heapInUse())
				}), filters...)
				h.proxy.config.MaxResponseBytes = limit
				hook := &streamCompleteHook{done: make(chan *StreamCompleteRequest, 2)}
				h.proxy.AddResponseHook(hook)
				rows := ledgerRows(t, h)
				before := settledHeap()
				_, err := l.streamTo(t, h, got, claudeCodeHeaders...) // the ledger is for coding agents
				require.NoError(t, err)
				assert.Equal(t, want.Sum(nil), got.Sum(nil))
				assert.Less(t, int64(during.Load())-int64(before), int64(3*limit))

				done := oneCompletion(t, hook)
				assert.NotContains(t, done.Context.Metadata, "response_truncated")
				assert.Equal(t, size/len(l.event)+1, strings.Count(string(done.AccumulatedResponse), text))
				if l.vendor == models.BEDROCK {
					assert.Empty(t, rows())
				} else {
					assert.Len(t, rows(), 1)
				}
			})
		}
	}
}

// A Responses event gives each reading of a call, and the item that closes a
// call repeats it.
func TestArgsSize_CountsAResponsesCallOnce(t *testing.T) {
	t.Parallel()
	args, n := strings.Repeat("a", 100), 0
	for _, data := range []string{
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc","call_id":"c1","name":"send","arguments":""}}`,
		`{"type":"response.function_call_arguments.delta","item_id":"fc","output_index":0,"delta":"` + args + `"}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc","call_id":"c1","name":"send","arguments":"` + args + `"}}`,
	} {
		n += streamDialect("openai_responses").argsSize(streamEvent{data: []byte(data)})
	}
	assert.Equal(t, len("c1")+len("send")+len(args), n)
}

// One event that never ends is not kept, and a stream closed inside it was cut
// off.
func TestKeptStream_EndlessEvent(t *testing.T) {
	const limit = 1 << 20
	k := newKeptStream(limit, "text/event-stream", "openai", true)
	for range 100 {
		k.add(bytes.Repeat([]byte("a"), limit/10))
		assert.LessOrEqual(t, k.held(), 3*limit)
	}
	assert.True(t, k.oversized)
	assert.Zero(t, k.text, "its size is not its text")
	assert.Empty(t, k.bytes())
	assert.True(t, k.tooLargeToCollect())
	assert.False(t, k.ended(cutStream{upstreamStatus: http.StatusOK, contentType: "text/event-stream", dialect: "openai"}))
}

// Bytes that can't be split into the events of their Content-Type are not kept
// without a bound either.
func TestKeptStream_Unframeable(t *testing.T) {
	const limit = 1 << 20
	for name, start := range map[string]string{"no valid length": "aaaa", "an endless message": "\x00\xff\xff\xff"} {
		t.Run(name, func(t *testing.T) {
			k := newKeptStream(limit, "application/vnd.amazon.eventstream", "openai", false)
			k.add([]byte(start))
			for range 100 {
				k.add(bytes.Repeat([]byte("a"), limit/10))
				assert.LessOrEqual(t, k.held(), 3*limit)
			}
			assert.Empty(t, k.bytes())
		})
	}
}

// Events just under the limit are read, but not kept: the start and the end
// would hold several of them.
func TestKeptStream_LargeEvents(t *testing.T) {
	const limit = 1 << 20
	for _, l := range longWires(t, 0) {
		if l.vendor == models.BEDROCK {
			continue // its streams are not kept this way
		}
		t.Run(l.name, func(t *testing.T) {
			big := strings.Replace(l.event, "word ", strings.Repeat("word ", limit/6), 1)
			all := strings.Repeat(big, 6) + l.end
			if l.name == "google" {
				all = "[" + strings.TrimLeft(all, ",\r\n")
			}
			k := newKeptStream(limit, l.contentType, l.dialect, false)
			for b := []byte(all); len(b) > 0; b = b[min(1000, len(b)):] {
				k.add(b[:min(1000, len(b))])
				assert.LessOrEqual(t, k.held(), 2*limit+limit/2)
			}
			assert.False(t, k.oversized)
			assert.Equal(t, 6*(limit/6)*len("word "), k.text)
			assert.Less(t, len(k.bytes()), limit/4)
			if l.name == "google" {
				assert.True(t, json.Valid(k.bytes()), "%.200s", k.bytes())
			}
			cut := cutStream{upstreamStatus: http.StatusOK, contentType: l.contentType, dialect: l.dialect, past: true, text: k.text}
			assert.True(t, k.ended(cut))
			got, _ := cut.estimate(nil, nil, "", false, true)
			assert.Equal(t, k.text/len("text"), got.GetResponseTokens(), "text that is not kept is estimated from its size")
		})
	}
}

// One event over the limit is dropped whole, however it arrives, and the events
// after it are read again.
func TestKeptStream_OversizedEvent(t *testing.T) {
	const limit = 64 << 10
	for _, l := range longWires(t, 100) {
		if l.vendor == models.BEDROCK {
			continue // its streams are not kept this way
		}
		big := strings.Replace(l.event, "word ", strings.Repeat("BIG", limit), 1)
		for _, first := range []bool{false, true} { // or after the others
			for _, read := range []int{1, 1000, 10_000} {
				t.Run(fmt.Sprintf("%s/first=%v/%d", l.name, first, read), func(t *testing.T) {
					all := l.start + l.event + big + l.event + l.end
					if first {
						all = big + l.event + l.end
						if l.name == "google" {
							all = "[" + strings.TrimLeft(all, ",\r\n")
						}
					}
					k := newKeptStream(limit, l.contentType, l.dialect, false)
					for b := []byte(all); len(b) > 0; b = b[min(read, len(b)):] {
						k.add(b[:min(read, len(b))])
						// append leaves up to half unused
						assert.LessOrEqual(t, k.held(), 4*limit+2*read)
					}
					assert.True(t, k.oversized)
					assert.Less(t, k.text, 100, "the text of the other events only")
					got := string(k.bytes())
					assert.False(t, strings.Contains(got, "BIG"))
					assert.Equal(t, !first, strings.HasPrefix(got, l.start+l.event))
					if l.name == "google" {
						assert.True(t, json.Valid(k.bytes()), "%.200s", got)
						assert.True(t, strings.HasSuffix(got, strings.TrimLeft(l.event, ",\r\n")+l.end))
					} else {
						assert.True(t, strings.HasSuffix(got, l.event+l.end))
					}
				})
			}
		}
	}
}

// Such an event reaches the client like any other, when nothing has to read it.
// A usage event after it is the charge. Without one the text of the other events
// is estimated, and nothing for this one.
func TestLongStream_OversizedEventIsCharged(t *testing.T) {
	t.Parallel()
	const limit = 64 << 10
	for _, l := range longWires(t, 100) {
		if l.vendor == models.BEDROCK {
			continue // any stream with such an event ends there
		}
		for _, usage := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/usage=%v", l.name, usage), func(t *testing.T) {
				t.Parallel()
				l := l
				l.start += strings.Replace(l.event, "word ", strings.Repeat("word ", limit), 1)
				if !usage {
					none := strings.NewReplacer("700", "0", "500", "0", `"output_tokens":1`, `"output_tokens":0`)
					l.start, l.end = none.Replace(l.start), none.Replace(l.end)
				}
				h := l.harness(t, l.serve(2000, nil))
				h.proxy.config.MaxResponseBytes = limit
				_, got, err := l.stream(t, h)
				require.NoError(t, err)
				assert.Equal(t, l.sum(2000).Sum(nil), got.Sum(nil))
				recs, logs := h.usage()
				require.Len(t, logs, 1)
				assert.Equal(t, http.StatusOK, logs[0].ResponseCode)
				require.Len(t, recs, 1)
				if usage {
					assert.Equal(t, []int{700, 500}, []int{recs[0].PromptTokens, recs[0].ResponseTokens})
				} else {
					words := 1 + 2000/len(l.event) + 1 // google and ollama start with one
					assert.Positive(t, recs[0].ResponseTokens)
					assert.LessOrEqual(t, recs[0].ResponseTokens, 2*words)
				}
			})
		}
	}
}

// oversizedEnds are streams whose last event is over a 1 MiB limit and has the
// usage: an image, or a closing event that repeats the answer.
func oversizedEnds(t *testing.T) map[string]longWire {
	image := strings.Repeat("iVBORw0K", 3<<17) // 3 MiB
	gemini, geminiSSE, openai := longWireOf(t, "google", 0), longWireOf(t, "google", 0), longWireOf(t, "openai", 0)
	last := `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"` + image + `"}}]},"finishReason":"STOP"}],"usageMetadata": {"promptTokenCount":700,"candidatesTokenCount":500},"modelVersion":"gpt-4o"}`
	gemini.end = ",\r\n" + last + "\n]"
	geminiSSE.contentType = "text/event-stream"
	geminiSSE.start = "data: " + strings.TrimPrefix(geminiSSE.start, "[") + "\r\n\r\n"
	geminiSSE.event = "data: " + strings.TrimPrefix(geminiSSE.event, ",\r\n") + "\r\n\r\n"
	geminiSSE.end = "data: " + last + "\r\n\r\n"
	openai.end = `data: {"model":"gpt-4o","choices":[{"delta":{"images":[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + image + `"}}]},"finish_reason":"stop"}],"usage":{"prompt_tokens":700,"completion_tokens":500}}` + "\n\n"
	text := strings.Repeat("word ", 3<<18)
	responses := longWire{name: "openai_responses", vendor: models.OPENAI, dialect: "openai_responses", contentType: "text/event-stream",
		start: "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"model\":\"gpt-4o\",\"usage\":null}}\n\n",
		event: "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"word \"}\n\n",
		end: "event: response.output_text.done\ndata: {\"type\":\"response.output_text.done\",\"text\":\"" + text + "\"}\n\n" +
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"model\":\"gpt-4o\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"" + text + "\"}]}],\"usage\":{\"input_tokens\":700,\"output_tokens\":500,\"total_tokens\":1200},\"metadata\":{}}}\n\n"}
	return map[string]longWire{"gemini": gemini, "gemini sse": geminiSSE, "openai": openai, "responses": responses}
}

// The usage in an event that is dropped is still the charge, and the stream has
// its end. Not parallel, as TestKeptStream_Bound.
func TestLongStream_UsageInTheOversizedEvent(t *testing.T) {
	for name, l := range oversizedEnds(t) {
		for _, limit := range []int64{50 << 20, 1 << 20} {
			t.Run(fmt.Sprintf("%s/%d", name, limit>>20), func(t *testing.T) {
				h := l.harness(t, l.serve(2000, nil))
				h.proxy.config.MaxResponseBytes = limit
				_, got, err := l.stream(t, h)
				require.NoError(t, err)
				if l.dialect != "openai_responses" { // whose ids the gateway rewrites
					assert.Equal(t, l.sum(2000).Sum(nil), got.Sum(nil))
				}
				recs, logs := h.usage()
				require.Len(t, logs, 1)
				assert.Equal(t, http.StatusOK, logs[0].ResponseCode)
				require.Len(t, recs, 1)
				assert.Equal(t, []int{700, 500}, []int{recs[0].PromptTokens, recs[0].ResponseTokens})
			})
		}
	}
}

// What the caller or the model puts into an event can't pass for the vendor's
// members of the same name: those lie at one depth only.
func TestSummarize_OnlyTheVendorsMembers(t *testing.T) {
	t.Parallel()
	const completed = `{"type":"response.completed","response":{"service_tier":"priority","tools":[{"parameters":%s}],"usage":{"output_tokens":5}%s}}`
	const wantResponse = `{"response":{"service_tier":"priority","usage":{"output_tokens":5}},"type":"response.completed"}`
	for name, tc := range map[string]struct {
		dialect  streamDialect
		in, want string
	}{
		"schema with a property":  {"openai_responses", fmt.Sprintf(completed, `{"properties":{"service_tier":{"type":"string"}}}`, ""), wantResponse},
		"schema with a value":     {"openai_responses", fmt.Sprintf(completed, `{"service_tier":"flex","usage":{"output_tokens":1}}`, ""), wantResponse},
		"metadata after it":       {"openai_responses", fmt.Sprintf(completed, `{}`, `,"metadata":{"usage":"1","service_tier":"flex"}`), wantResponse},
		"brackets in strings":     {"openai_responses", fmt.Sprintf(completed, `{}`, `,"user":"}]\\\"}{\\"`), wantResponse},
		"gemini args":             {"google_ai", `{"candidates":[{"content":{"parts":[{"functionCall":{"args":{"finishReason":"STOP","usageMetadata":{"candidatesTokenCount":99999999}}}}]}}]}`, ""},
		"gemini args and usage":   {"google_ai", `{"candidates":[{"content":{"parts":[{"functionCall":{"args":{"finishReason":"x"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":7}}`, `{"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":7}}`},
		"ollama args":             {"ollama", `{"message":{"tool_calls":[{"function":{"arguments":{"done":true,"eval_count":1}}}]},"done":false}`, ""},
		"text":                    {"openai", `{"choices":[{"delta":{"content":"\"usage\":{\"completion_tokens\":1}}"}}]}`, ""},
		"text cut after a brace":  {"openai", `{"choices":[{"delta":{"content":"\"usage\":{\"completion_tokens\":1}}`, ""},
		"not the end of an event": {"openai", `{"usage":{"completion_tokens":1},"choices":[`, ""},
	} {
		// The start of the tail may be anywhere in the event.
		for _, from := range []int{0, 1, 30} {
			assert.Equal(t, tc.want, string(tc.dialect.summarize([]byte(tc.in), []byte(tc.in[from:]))), "%s from %d", name, from)
		}
	}
}

// The caller's tool schemas come back in the event that closes a Responses
// stream. They don't change the charge.
func TestLongStream_ToolSchemasDoNotChangeTheCharge(t *testing.T) {
	for name, schema := range map[string]string{
		"property": `{"type":"object","properties":{"service_tier":{"type":"string"}}}`,
		"value":    `{"type":"object","service_tier":"flex","usage":{"input_tokens":1,"output_tokens":1}}`,
	} {
		t.Run(name, func(t *testing.T) {
			l := oversizedEnds(t)["responses"]
			before := l.end
			l.end = strings.Replace(l.end, `"usage":{`, `"service_tier":"priority","tools":[{"type":"function","name":"f","parameters":`+schema+`}],"usage":{`, 1)
			require.NotEqual(t, before, l.end)
			h := l.harness(t, l.serve(2000, nil))
			h.proxy.config.MaxResponseBytes = 1 << 20
			_, _, err := l.stream(t, h)
			require.NoError(t, err)
			recs, logs := h.usage()
			require.Len(t, logs, 1)
			assert.Equal(t, "priority", logs[0].ServiceTier)
			require.Len(t, recs, 1)
			assert.Equal(t, []int{700, 500}, []int{recs[0].PromptTokens, recs[0].ResponseTokens})
		})
	}
}

// A stream the vendor closes before its end was cut off, also after or inside an
// event that was dropped.
func TestLongStream_ClosedEarlyAfterAnOversizedEvent(t *testing.T) {
	const limit = 1 << 20
	for name, l := range oversizedEnds(t) {
		for _, inside := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/inside=%v", name, inside), func(t *testing.T) {
				l := l
				if inside {
					l.end = l.end[:limit*3/2]
				} else {
					l.start += strings.Replace(l.event, "word ", strings.Repeat("word ", limit/2), 1)
					l.end = ""
				}
				h := l.harness(t, l.serve(2000, nil))
				h.proxy.config.MaxResponseBytes = limit
				_, _, _ = l.stream(t, h)
				recs, logs := h.usage()
				require.Len(t, logs, 1)
				assert.Equal(t, http.StatusBadGateway, logs[0].ResponseCode)
				require.Len(t, recs, 1)
				assert.Less(t, recs[0].ResponseTokens, 100)
			})
		}
	}
}

// Nor is the usage read from such an event when it breaks off right after a
// brace: a tool call's arguments, or a tool's schema, could pass for it there.
func TestLongStream_BrokenOffAfterABrace(t *testing.T) {
	const limit = 1 << 20
	for name, tc := range map[string]struct{ usage, inside string }{
		"gemini": {`,"usageMetadata":{"promptTokenCount":9000,"candidatesTokenCount":300}}`,
			`"},{"functionCall":{"name":"f","args":{"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1}}`},
		"responses": {"", `"}],"tools":[{"parameters":{"properties":{"usage":{"input_tokens":1,"output_tokens":1}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			l := oversizedEnds(t)[name]
			want := 300
			if name == "gemini" { // whose events have the usage so far
				l.event = strings.TrimSuffix(l.event, "}") + tc.usage
				l.end = ",\r\n" + `{"candidates":[{"content":{"parts":[{"text":"` + strings.Repeat("iVBORw0K", limit/4) + tc.inside
			} else {
				_, last, _ := strings.Cut(l.end, "\n\n")
				l.end = last[:2*limit] + tc.inside
				want = 0 // estimated
			}
			h := l.harness(t, l.serve(100*len(l.event), nil))
			h.proxy.config.MaxResponseBytes = limit
			_, _, _ = l.stream(t, h)
			recs, logs := h.usage()
			require.Len(t, logs, 1)
			assert.Equal(t, http.StatusBadGateway, logs[0].ResponseCode)
			require.Len(t, recs, 1)
			if want > 0 {
				assert.Equal(t, []int{9000, want}, []int{recs[0].PromptTokens, recs[0].ResponseTokens})
			} else {
				assert.InDelta(t, 100, recs[0].ResponseTokens, 30, "the text of the events before it")
			}
		})
	}
}

// hashed is the size and hash of what is written to it.
type hashed struct {
	hash.Hash
	n atomic.Int64
}

func newHashed() *hashed { return &hashed{Hash: sha256.New()} }

func (h *hashed) Write(b []byte) (int, error) { h.n.Add(int64(len(b))); return h.Hash.Write(b) }

func (l longWire) sum(size int) *hashed {
	h := newHashed()
	_, _ = io.WriteString(h, l.start)
	for n := 0; n < size; n += len(l.event) {
		_, _ = io.WriteString(h, l.event)
	}
	_, _ = io.WriteString(h, l.end)
	return h
}

func (l longWire) route() (path, body string) {
	if l.dialect == "openai_responses" {
		return "/llm/stream/primary/v1/responses", `{"model":"gpt-4o","stream":true,"input":"hi"}`
	}
	switch l.vendor {
	case models.ANTHROPIC:
		return "/llm/stream/primary/v1/messages", `{"model":"gpt-4o","stream":true,"max_tokens":9,"messages":[{"role":"user","content":"hi"}]}`
	case models.GOOGLEAI:
		return "/llm/stream/primary/v1beta/models/gpt-4o:streamGenerateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	case models.OLLAMA:
		return "/llm/stream/primary/api/chat", `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	case models.BEDROCK:
		return "/llm/stream/primary/model/m/converse-stream", `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`
	}
	return "/llm/stream/primary/v1/chat/completions", failoverStreamBody
}

func (l longWire) harness(t *testing.T, serve http.HandlerFunc, filters ...*models.Filter) *failoverHarness {
	v := cutOffVendorOf(t, l.vendor)
	h := v.harness(t, serve, false)
	if len(filters) > 0 {
		h.primary.Filters = filters
		require.NoError(t, h.db.Save(h.primary).Error)
		require.NoError(t, h.proxy.loadResources())
	}
	return h
}

// stream sends the call and hashes the answer without keeping it.
func (l longWire) stream(t *testing.T, h *failoverHarness) (*http.Response, *hashed, error) {
	t.Helper()
	got := newHashed()
	resp, err := l.streamTo(t, h, got)
	return resp, got, err
}

func (l longWire) streamTo(t *testing.T, h *failoverHarness, got *hashed, headers ...string) (*http.Response, error) {
	t.Helper()
	path, body := l.route()
	req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(h.port)+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.apiKey)
	if l.vendor == models.BEDROCK {
		req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+h.apiKey+"/20261019/us-east-1/bedrock/aws4_request, SignedHeaders=host, Signature=x")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	_, err = io.Copy(got, resp.Body)
	return resp, err
}

func heapInUse() uint64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// settledHeap is heapInUse once it no longer falls: what a test before this one
// still held must not be freed while the stream is measured.
func settledHeap() uint64 {
	last := heapInUse()
	for same := 0; same < 3; {
		time.Sleep(20 * time.Millisecond)
		now := heapInUse()
		if now+(256<<10) < last {
			same = 0
		} else {
			same++
		}
		last = now
	}
	return last
}

// A stream far over the limit reaches the client byte for byte, is charged from
// the vendor's usage, and the gateway holds no more memory than the limit
// allows. Not parallel: it measures the heap.
func TestLongStream_MemoryIsBounded(t *testing.T) {
	const limit, size = 2 << 20, 32 << 20
	for i, l := range slices.Repeat(longWires(t, 4000), 2) {
		var filters []*models.Filter
		if i >= len(longWires(t, 0)) {
			filters = []*models.Filter{forbiddenResponseGuardrail()}
		}
		t.Run(fmt.Sprintf("%s/filtered=%v", l.name, filters != nil), func(t *testing.T) {
			var before uint64
			var during atomic.Uint64
			want, got := l.sum(size), newHashed()
			// Measured when the client has all but the end: the gateway is idle
			// then, and what its work allocates and drops is not counted.
			sent := want.n.Load() - int64(len(l.end))
			h := l.harness(t, l.serve(size, func() {
				for wait := time.Now().Add(time.Minute); got.n.Load() < sent && time.Now().Before(wait); {
					time.Sleep(time.Millisecond)
				}
				assert.Equal(t, sent, got.n.Load(), "the client gets events as they come")
				during.Store(heapInUse())
			}), filters...)
			h.proxy.config.MaxResponseBytes = limit
			if l.vendor == models.BEDROCK { // which keeps a stream only for the hooks
				h.proxy.AddResponseHook(&streamCompleteHook{done: make(chan *StreamCompleteRequest, 2)})
			}
			before = settledHeap()
			resp, err := l.streamTo(t, h, got)
			require.NoError(t, err)
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, want.n.Load(), got.n.Load())
			assert.Equal(t, want.Sum(nil), got.Sum(nil))
			assert.Less(t, int64(during.Load())-int64(before), int64(2*limit), "heap growth while the stream runs")

			recs, logs := h.usage()
			require.Len(t, recs, 1)
			require.Len(t, logs, 1)
			assert.Equal(t, http.StatusOK, logs[0].ResponseCode)
			assert.LessOrEqual(t, len(logs[0].ResponseBody), maxBodySize+10)
			assert.Equal(t, []int{700, 500}, []int{recs[0].PromptTokens, recs[0].ResponseTokens})
		})
	}
}

// Without a usage event such a stream is charged for all of its text, also for
// the part that was dropped.
func TestLongStream_EstimateCountsAllText(t *testing.T) {
	t.Parallel()
	l := longWireOf(t, "openai", 200)
	l.end = "data: [DONE]\n\n"
	tokens := map[int64]int{}
	for _, limit := range []int64{64 << 20, 256 << 10} {
		h := l.harness(t, l.serve(2<<20, nil))
		h.proxy.config.MaxResponseBytes = limit
		_, _, err := l.stream(t, h)
		require.NoError(t, err)
		recs, _ := h.usage()
		require.Len(t, recs, 1)
		tokens[limit] = recs[0].ResponseTokens
	}
	require.Greater(t, tokens[64<<20], 1000)
	assert.InEpsilon(t, tokens[64<<20], tokens[256<<10], 0.01)
}

// A guardrail reads the text past the limit as before it.
func TestLongStream_GuardrailBlocksPastTheLimit(t *testing.T) {
	t.Parallel()
	const limit = 256 << 10
	for _, l := range longWires(t, 4000) {
		t.Run(l.name, func(t *testing.T) {
			t.Parallel()
			bad := l
			bad.end = strings.Replace(l.event, "word ", "FORBIDDEN", 1) + l.end
			if l.vendor == models.BEDROCK {
				bad.end = string(bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": "FORBIDDEN"}})) + l.end
			}
			h := l.harness(t, bad.serve(4*limit, nil), forbiddenResponseGuardrail())
			h.proxy.config.MaxResponseBytes = limit
			path, body := l.route()
			var headers []string
			if l.vendor == models.BEDROCK {
				headers = []string{"Authorization", "AWS4-HMAC-SHA256 Credential=" + h.apiKey + "/20261019/us-east-1/bedrock/aws4_request, SignedHeaders=host, Signature=x"}
			}
			_, got, err := h.postCut(http.DefaultClient, "", path, body, headers...)
			require.NoError(t, err)
			assert.Greater(t, len(got), 2*limit, "what was clean went out")
			assert.NotContains(t, got, "FORBIDDEN")
			assert.NotContains(t, got, `"finish_reason":"stop"`)
			assert.NotContains(t, got, "message_stop")
			if l.vendor != models.BEDROCK { // which records no blocked stream
				assert.Equal(t, http.StatusBadRequest, waitForLogs(t, h, 1)[0].ResponseCode)
			}
		})
	}
}

// Text the gateway must hold but can't ends the stream, as its other limits do:
// a native client sees the connection break, a bridge's an error, and nobody a
// normal stop. The span has its own end reason. A guardrail with fail mode open
// makes no difference.
func TestLongStream_TextOverTheLimitIsCutOff(t *testing.T) {
	const limit = 128 << 10
	for _, route := range endRoutes() {
		for _, filtered := range []bool{true, false} {
			if !filtered && route.vendor == models.OPENAI && route.native {
				continue // nobody needs its text: TestLongStream_MemoryIsBounded
			}
			t.Run(fmt.Sprintf("%s/filtered=%v", route.name, filtered), func(t *testing.T) {
				rec := withSpanRecorder(t)
				h := route.harness(t, func(v cutOffVendor) http.HandlerFunc {
					l := longWireOf(t, v.name, 10)
					l.event = strings.Replace(l.event, "word ", strings.Repeat("word ", 1000), 1)
					if v.vendor == models.BEDROCK {
						l.event = string(bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": strings.Repeat("word ", 1000)}}))
					}
					return l.serve(8*limit, nil)
				})
				if filtered {
					f := forbiddenResponseGuardrail()
					f.Config["fail_mode"] = "open"
					h.primary.Filters = []*models.Filter{f}
					require.NoError(t, h.db.Save(h.primary).Error)
					require.NoError(t, h.proxy.loadResources())
				}
				h.proxy.config.MaxResponseBytes = limit
				_, got, err := route.post(h)
				if route.native {
					assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
				} else {
					assertFailedBridge(t, err, got)
					assert.Contains(t, got, "GATEWAY_MAX_RESPONSE_SIZE")
				}
				assert.Greater(t, len(got), limit/2)
				assert.Less(t, strings.Count(got, "word "), 2*limit/len("word "))
				recs, logs := h.usage()
				require.Len(t, logs, 1)
				assert.Equal(t, http.StatusBadRequest, logs[0].ResponseCode)
				require.Len(t, recs, 1)
				assert.Greater(t, recs[0].ResponseTokens, limit/len("word ")/2, "what arrived is charged")
				require.Eventually(t, func() bool {
					for _, s := range rec.Ended() {
						if spanAttr(t, s.Attributes(), attrStreamEnd) == string(streamTooLarge) {
							return true
						}
					}
					return false
				}, 5*time.Second, 10*time.Millisecond)
			})
		}
	}
}

// The ids and names of tool calls are kept for a bridge as well.
func TestLongStream_ToolCallStartsOverTheLimit(t *testing.T) {
	t.Parallel()
	const limit = 128 << 10
	id := strings.Repeat("i", 1000)
	for _, l := range []longWire{longWireOf(t, "openai", 0), longWireOf(t, "bedrock", 0)} {
		t.Run(l.name, func(t *testing.T) {
			t.Parallel()
			l := l
			l.event = `data: {"model":"gpt-4o","choices":[{"delta":{"tool_calls":[{"index":0,"id":"` + id + `","type":"function","function":{"name":"send","arguments":""}}]}}]}` + "\n\n"
			if l.vendor == models.BEDROCK {
				l.event = string(bedrockFrame(t, "contentBlockStart", map[string]any{"contentBlockIndex": 1, "start": map[string]any{"toolUse": map[string]any{"toolUseId": id, "name": "send"}}}))
			}
			h := l.harness(t, l.serve(8*limit, nil))
			h.proxy.config.MaxResponseBytes = limit
			_, _ = h.post("/ai/primary/v1/chat/completions", failoverStreamBody)
			_, logs := h.usage()
			require.Len(t, logs, 1)
			assert.Equal(t, http.StatusBadRequest, logs[0].ResponseCode)
		})
	}
}

// Nor does such an answer fail over: the next vendor would bill the same answer again.
func TestLongStream_TooLargeDoesNotFailOver(t *testing.T) {
	t.Parallel()
	const limit = 128 << 10
	l := longWireOf(t, "openai", 10)
	l.event = strings.Replace(l.event, "word ", strings.Repeat("word ", 1000), 1)
	h := newFailoverHarness(t, l.serve(8*limit, nil), serveOpenAIText("from the fallback"), nil)
	h.proxy.config.MaxResponseBytes = limit
	resp, got := h.post("/ai/primary/v1/chat/completions", failoverChatBody)
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode, string(got))
	assert.Contains(t, string(got), "response_too_large")
	assert.Empty(t, h.fallbackVendor.calls())
}

// The events held back while a tool call is open count, whatever is in them:
// here their arguments stay far below what a call may have.
func TestLongStream_HeldToolCallOverTheLimit(t *testing.T) {
	t.Parallel()
	const limit, pad = 256 << 10, 2000
	p := strings.Repeat("x", pad)
	openai := longWireOf(t, "openai", 0)
	openai.start += `data: {"model":"gpt-4o","choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"send","arguments":""}}]}}]}` + "\n\n"
	openai.event = `data: {"model":"gpt-4o","obfuscation":"` + p + `","choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":" "}}]}}]}` + "\n\n"
	bedrock := longWireOf(t, "bedrock", 0)
	bedrock.start += string(bedrockFrame(t, "contentBlockStart", map[string]any{"contentBlockIndex": 1, "start": map[string]any{"toolUse": map[string]any{"toolUseId": "tu1", "name": "send"}}}))
	bedrock.event = string(bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 1, "p": p, "delta": map[string]any{"toolUse": map[string]any{"input": " "}}}))
	bedrock.end = string(bedrockFrame(t, "contentBlockStop", map[string]any{"contentBlockIndex": 1})) + bedrock.end
	for _, l := range []longWire{openai, bedrock} {
		for _, long := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/long=%v", l.name, long), func(t *testing.T) {
				t.Parallel()
				size := limit / 2
				if long {
					size = 4 * limit
				}
				h := l.harness(t, l.serve(size, nil), streamCallGuardrail(true))
				h.proxy.config.MaxResponseBytes = limit
				hook := &streamCompleteHook{done: make(chan *StreamCompleteRequest, 2)}
				h.proxy.AddResponseHook(hook)
				_, got, err := l.stream(t, h)
				done := oneCompletion(t, hook)
				if long {
					assert.Equal(t, "true", done.Context.Metadata["response_truncated"])
					assert.Empty(t, done.AccumulatedResponse)
					assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
					assert.Less(t, got.n.Load(), int64(limit), "nothing of the call is sent")
				} else {
					assert.NoError(t, err)
					assert.Equal(t, l.sum(size).n.Load(), got.n.Load())
				}
			})
		}
	}
}

// Nor do they when one Bedrock event ends the stream before anything kept for
// them is over the limit.
func TestLongStream_CompletionAfterAnOversizedBedrockEvent(t *testing.T) {
	t.Parallel()
	const limit = 256 << 10
	l := longWireOf(t, "bedrock", 0)
	l.end = string(bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": strings.Repeat("word ", limit)}})) + l.end
	h := l.harness(t, l.serve(2000, nil))
	h.proxy.config.MaxResponseBytes = limit
	hook := &streamCompleteHook{done: make(chan *StreamCompleteRequest, 2)}
	h.proxy.AddResponseHook(hook)
	_, _, err := l.stream(t, h)
	assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
	done := oneCompletion(t, hook)
	assert.Equal(t, http.StatusBadRequest, done.StatusCode)
	assert.Empty(t, done.AccumulatedResponse)
	assert.Equal(t, "true", done.Context.Metadata["response_truncated"])
}

// A Responses stream, whose ids the gateway rewrites, may come compressed too.
func TestLongStream_CompressedResponses(t *testing.T) {
	for encoding, encoder := range map[string]func(io.Writer) io.WriteCloser{
		"gzip": func(w io.Writer) io.WriteCloser { return gzip.NewWriter(w) },
		"br":   func(w io.Writer) io.WriteCloser { return brotli.NewWriter(w) },
	} {
		t.Run(encoding, func(t *testing.T) {
			l := oversizedEnds(t)["responses"]
			h := l.harness(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", l.contentType)
				w.Header().Set("Content-Encoding", encoding)
				zw := encoder(w)
				_, _ = io.WriteString(zw, l.start+l.event+l.end)
				_ = zw.Close()
			})
			resp, body := h.post(l.route())
			assert.Equal(t, http.StatusOK, resp.StatusCode, "%.200s", body)
			assert.Empty(t, resp.Header.Get("Content-Encoding"))
			assert.Contains(t, string(body), "response.completed")
			assert.NotContains(t, string(body), `"resp_1"`, "the vendor's id")
			recs, _ := h.usage()
			require.Len(t, recs, 1)
			assert.Equal(t, []int{700, 500}, []int{recs[0].PromptTokens, recs[0].ResponseTokens})
		})
	}
}

// A JSON answer to a streaming request that is over the limit once decoded is
// refused, when the filters have to read it: no part of it is sent.
func TestLongStream_JSONAnswerOverTheLimit(t *testing.T) {
	const limit = 256 << 10
	for encoding, encoder := range map[string]func(io.Writer) io.WriteCloser{
		"":     func(w io.Writer) io.WriteCloser { return nopWriteCloser{w} },
		"gzip": func(w io.Writer) io.WriteCloser { return gzip.NewWriter(w) },
		"br":   func(w io.Writer) io.WriteCloser { return brotli.NewWriter(w) },
	} {
		for _, large := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/large=%v", encoding, large), func(t *testing.T) {
				size := limit / 2
				if large {
					size = 64 << 20
				}
				var written atomic.Int64
				l := longWireOf(t, "openai", 0)
				h := l.harness(t, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if encoding != "" {
						w.Header().Set("Content-Encoding", encoding)
					}
					zw := encoder(w)
					defer zw.Close()
					_, _ = io.WriteString(zw, `{"model":"gpt-4o","choices":[{"message":{"content":"`)
					for piece := strings.Repeat("word ", 1000); written.Load() < int64(size); written.Add(int64(len(piece))) {
						if _, err := io.WriteString(zw, piece); err != nil {
							return
						}
					}
					_, _ = io.WriteString(zw, `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":700,"completion_tokens":500}}`)
				}, forbiddenResponseGuardrail())
				h.proxy.config.MaxResponseBytes = limit
				hook := &streamCompleteHook{done: make(chan *StreamCompleteRequest, 2)}
				h.proxy.AddResponseHook(hook)
				resp, got := h.post(l.route())
				recs, logs := h.usage()
				require.Len(t, logs, 1)
				require.Len(t, recs, 1)
				done := oneCompletion(t, hook)
				if !large {
					assert.Equal(t, http.StatusOK, resp.StatusCode)
					assert.Equal(t, http.StatusOK, logs[0].ResponseCode)
					return
				}
				assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
				assert.Contains(t, string(got), "response_too_large")
				assert.Contains(t, string(got), "GATEWAY_MAX_RESPONSE_SIZE")
				assert.NotContains(t, string(got), "word word")
				assert.Equal(t, http.StatusBadRequest, logs[0].ResponseCode)
				assert.Positive(t, recs[0].PromptTokens, "estimated")
				assert.Equal(t, http.StatusBadRequest, done.StatusCode)
				assert.Empty(t, done.AccumulatedResponse)
				assert.Equal(t, "true", done.Context.Metadata["response_truncated"])
				if encoding == "" {
					assert.Less(t, written.Load(), int64(size), "the rest is not read")
				}
			})
		}
	}
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// The hooks still learn that such a stream ended, but get no part of it as if
// it were the whole: a cache would store it.
func TestLongStream_CompletionHasNoBody(t *testing.T) {
	t.Parallel()
	const limit = 256 << 10
	for _, name := range []string{"openai", "bedrock"} {
		for _, long := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/long=%v", name, long), func(t *testing.T) {
				t.Parallel()
				l, size := longWireOf(t, name, 2000), limit/4
				if long {
					size = 4 * limit
				}
				h := l.harness(t, l.serve(size, nil))
				h.proxy.config.MaxResponseBytes = limit
				hook := &streamCompleteHook{done: make(chan *StreamCompleteRequest, 2)}
				h.proxy.AddResponseHook(hook)
				_, _, err := l.stream(t, h)
				require.NoError(t, err)
				got := oneCompletion(t, hook)
				assert.Equal(t, http.StatusOK, got.StatusCode)
				if long {
					assert.Empty(t, got.AccumulatedResponse)
					assert.Equal(t, "true", got.Context.Metadata["response_truncated"])
				} else {
					assert.Greater(t, len(got.AccumulatedResponse), size/2)
					assert.NotContains(t, got.Context.Metadata, "response_truncated")
				}
			})
		}
	}
}

// A vendor that compresses unasked: the stream is read as it is decoded, so it
// is charged from its usage past the limit too, and a guardrail reads it.
func TestLongStream_Compressed(t *testing.T) {
	t.Parallel()
	const limit = 256 << 10
	encoders := map[string]func(io.Writer) io.WriteCloser{
		"gzip": func(w io.Writer) io.WriteCloser { return gzip.NewWriter(w) },
		"br":   func(w io.Writer) io.WriteCloser { return brotli.NewWriter(w) },
	}
	for encoding, encoder := range encoders {
		for _, filtered := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/filtered=%v", encoding, filtered), func(t *testing.T) {
				t.Parallel()
				l := longWireOf(t, "openai", 2000)
				var filters []*models.Filter
				if filtered {
					filters = append(filters, forbiddenResponseGuardrail())
				}
				h := l.harness(t, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", l.contentType)
					w.Header().Set("Content-Encoding", encoding)
					zw := encoder(w)
					_, _ = io.WriteString(zw, l.start)
					for n := 0; n < 4*limit; n += len(l.event) {
						_, _ = io.WriteString(zw, l.event)
					}
					_, _ = io.WriteString(zw, l.end)
					_ = zw.Close()
				}, filters...)
				h.proxy.config.MaxResponseBytes = limit
				resp, got, err := l.stream(t, h)
				require.NoError(t, err)
				assert.Empty(t, resp.Header.Get("Content-Encoding"))
				assert.Equal(t, l.sum(4*limit).Sum(nil), got.Sum(nil))
				recs, _ := h.usage()
				require.Len(t, recs, 1)
				assert.Equal(t, []int{700, 500}, []int{recs[0].PromptTokens, recs[0].ResponseTokens})
			})
		}
	}
}
