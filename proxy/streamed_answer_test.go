package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
)

// streamedCall is a call whose answer is a stream though the gateway takes it
// for a buffered one: Bedrock's path is not refused on /llm/rest, and a second
// "Stream" member hides the first from the gateway, not from a vendor that
// matches names exactly.
type streamedCall struct {
	name       string
	vendor     models.Vendor
	path, body string
	open       string // the same call as the gateway knows it for a stream
	text       string // the answer's start, with the text "hello"
	end        string // with the usage, 700 and 500
	estimated  bool   // no usage in it
}

func (c streamedCall) contentType(t *testing.T) string {
	return cutOffVendorOf(t, c.vendor).contentType
}

func streamedCalls(t *testing.T) []streamedCall {
	const (
		messages = `"messages":[{"role":"user","content":"Say this is a test!"}]}`
		open     = `{"model":"gpt-4o","max_tokens":9,"stream":true,` + messages
		hidden   = `{"model":"gpt-4o","max_tokens":9,"stream":true,"Stream":false,` + messages
		unasked  = `{"model":"gpt-4o","max_tokens":9,` + messages // a second "Stream" is refused for Anthropic
		converse = `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`
		invoke   = `{"anthropic_version":"bedrock-2023-05-31","max_tokens":9,` + messages
		stop     = `data: {"model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n"
	)
	text := func(v models.Vendor) string { return cutOffVendorOf(t, v).text }
	return []streamedCall{
		{name: "openai", vendor: models.OPENAI, path: "/v1/chat/completions", body: hidden, open: open, text: text(models.OPENAI),
			end: stop + `data: {"model":"gpt-4o","choices":[],"usage":{"prompt_tokens":700,"completion_tokens":500,"total_tokens":1200}}` + "\n\ndata: [DONE]\n\n"},
		{name: "openai, no usage", vendor: models.OPENAI, path: "/v1/chat/completions", body: hidden, open: open, text: text(models.OPENAI),
			end: stop + "data: [DONE]\n\n", estimated: true},
		{name: "openai responses", vendor: models.OPENAI, path: "/v1/responses",
			body: `{"model":"gpt-4o","input":"hi","stream":true,"Stream":false}`, open: `{"model":"gpt-4o","input":"hi","stream":true}`,
			text: `data: {"type":"response.output_text.delta","delta":"hello"}` + "\n\n",
			end:  `data: {"type":"response.completed","response":{"id":"resp_abc123","status":"completed","model":"gpt-4o","usage":{"input_tokens":700,"output_tokens":500,"total_tokens":1200}}}` + "\n\n"},
		{name: "anthropic", vendor: models.ANTHROPIC, path: "/v1/messages", body: unasked, open: open,
			text: strings.Replace(text(models.ANTHROPIC), `"input_tokens":1`, `"input_tokens":700`, 1),
			end: "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":500}}\n\n" +
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"},
		{name: "ollama", vendor: models.OLLAMA, path: "/api/chat", body: hidden, open: open, text: text(models.OLLAMA),
			end: `{"model":"gpt-4o","message":{"role":"assistant","content":""},"done":true,"prompt_eval_count":700,"eval_count":500}` + "\n"},
		{name: "bedrock converse", vendor: models.BEDROCK, path: "/model/m/converse-stream", body: converse, open: converse, text: text(models.BEDROCK),
			end: string(bedrockFrame(t, "messageStop", map[string]any{"stopReason": "end_turn"})) +
				string(bedrockFrame(t, "metadata", map[string]any{"usage": map[string]any{"inputTokens": 700, "outputTokens": 500, "totalTokens": 1200}}))},
		{name: "bedrock converse, no usage", vendor: models.BEDROCK, path: "/model/m/converse-stream", body: converse, open: converse, text: text(models.BEDROCK),
			end: string(bedrockFrame(t, "messageStop", map[string]any{"stopReason": "end_turn"})), estimated: true},
		{name: "bedrock invoke, claude", vendor: models.BEDROCK, path: "/model/m/invoke-with-response-stream", body: invoke, open: invoke,
			text: string(invokeChunk(t, `{"type":"message_start","message":{"usage":{"input_tokens":700,"output_tokens":1}}}`)) +
				string(invokeChunk(t, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}`)),
			end: string(invokeChunk(t, `{"type":"message_stop","amazon-bedrock-invocationMetrics":{"inputTokenCount":700,"outputTokenCount":500}}`))},
		{name: "bedrock invoke, nova", vendor: models.BEDROCK, path: "/model/m/invoke-with-response-stream", body: converse, open: converse,
			text: string(invokeChunk(t, `{"contentBlockDelta":{"delta":{"text":"hello"},"contentBlockIndex":0}}`)),
			end:  string(invokeChunk(t, `{"metadata":{"usage":{"inputTokens":700,"outputTokens":500}},"amazon-bedrock-invocationMetrics":{"inputTokenCount":0,"outputTokenCount":0}}`))},
	}
}

func (c streamedCall) harness(t *testing.T, serve http.HandlerFunc) *failoverHarness {
	return cutOffVendorOf(t, c.vendor).harness(t, serve, false)
}

// answers sends body, in a content encoding, as the vendor's stream.
func (c streamedCall) answers(t *testing.T, contentEncoding, body string) http.HandlerFunc {
	contentType, sent := c.contentType(t), compressed(t, contentEncoding, []byte(body))
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		if contentEncoding != "" {
			w.Header().Set("Content-Encoding", contentEncoding)
		}
		_, _ = w.Write(sent)
	}
}

func (c streamedCall) send(t *testing.T, h *failoverHarness, prefix, body string) (*http.Response, []byte) {
	return c.sendAccepting(t, h, prefix, body, "")
}

// sendAccepting asks for a content encoding, so the gateway does not ask for
// gzip itself and gets the answer decoded.
func (c streamedCall) sendAccepting(t *testing.T, h *failoverHarness, prefix, body, encoding string) (*http.Response, []byte) {
	return longAnswer{vendor: c.vendor, path: c.path, body: body}.send(t, h, prefix, encoding)
}

func tokensOf(t *testing.T, h *failoverHarness) ([]int, models.ProxyLog) {
	t.Helper()
	recs, logs := h.usage()
	require.Len(t, logs, 1)
	require.Len(t, recs, 1, "charged once")
	return []int{recs[0].PromptTokens, recs[0].ResponseTokens}, logs[0]
}

// charge is what the call costs on the streaming route.
func (c streamedCall) charge(t *testing.T, body string) []int {
	t.Helper()
	h := c.harness(t, c.answers(t, "", body))
	resp, _ := c.send(t, h, "/llm/stream/primary", c.open)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	tokens, l := tokensOf(t, h)
	require.Equal(t, http.StatusOK, l.ResponseCode)
	if c.estimated {
		require.Positive(t, tokens[0])
		require.Positive(t, tokens[1])
	} else {
		require.Equal(t, []int{700, 500}, tokens)
	}
	return tokens
}

// A stream that answers a buffered call reaches the client as the vendor sent it
// and costs what it does on the streaming route: on Studio's gateway, on a
// Microgateway, with a response plugin and with a response filter.
func TestStreamedAnswer_Charged(t *testing.T) {
	t.Parallel()
	for _, c := range streamedCalls(t) {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			want := c.charge(t, c.text+c.end)
			for name, setUp := range map[string]func(h *failoverHarness){
				"embedded":     func(*failoverHarness) {},
				"microgateway": func(h *failoverHarness) { h.proxy.AddResponseHook(scopedBodyHook{applies: false}) },
				"plugin":       func(h *failoverHarness) { h.proxy.AddResponseHook(scopedBodyHook{applies: true}) },
				"filter": func(h *failoverHarness) {
					f := forbiddenResponseGuardrail()
					f.Config["fail_mode"] = "open" // no filter can read a stream here
					h.filterResponses(f)
				},
			} {
				if name == "filter" && c.vendor == models.BEDROCK {
					continue // served by the streaming handler, or refused
				}
				for _, prefix := range []string{"/llm/rest/primary", "/llm/call/primary"} {
					for _, encoding := range []string{"", "gzip", "br"} {
						if encoding == "br" && c.vendor == models.BEDROCK && prefix == "/llm/call/primary" {
							continue // the native stream handler asks for none and decodes none
						}
						if encoding == "br" && c.name == "openai responses" {
							continue // answered 502: the gateway replaces the ids in it
						}
						t.Run(name+prefix+encoding, func(t *testing.T) {
							t.Parallel()
							h := c.harness(t, c.answers(t, encoding, c.text+c.end))
							setUp(h)
							resp, got := c.sendAccepting(t, h, prefix, c.body, encoding)
							require.Equal(t, http.StatusOK, resp.StatusCode, "%s", got)
							if resp.Header.Get("Content-Encoding") == "" && c.name != "openai responses" {
								assert.Equal(t, c.text+c.end, string(got))
							}
							tokens, l := tokensOf(t, h)
							assert.Equal(t, want, tokens)
							assert.Equal(t, http.StatusOK, l.ResponseCode)
							assert.Contains(t, l.ResponseBody, "hello")
							assert.NotContains(t, l.ResponseBody, "\x00")
						})
					}
				}
			}
		})
	}
}

func (h *failoverHarness) filterResponses(f *models.Filter) {
	h.t.Helper()
	h.primary.Filters = []*models.Filter{f}
	require.NoError(h.t, h.db.Save(h.primary).Error)
	require.NoError(h.t, h.proxy.loadResources())
}

// The vendor bills a stream that a response filter then blocks.
func TestStreamedAnswer_BlockedIsCharged(t *testing.T) {
	t.Parallel()
	for _, c := range streamedCalls(t) {
		if c.vendor == models.BEDROCK {
			continue // with filters the streaming handler serves it
		}
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			text := strings.Replace(c.text, "hello", "forbidden", 1)
			want := c.charge(t, text+c.end)
			h := c.harness(t, c.answers(t, "", text+c.end))
			h.filterResponses(forbiddenResponseGuardrail())
			resp, _ := c.send(t, h, "/llm/rest/primary", c.body)
			assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
			tokens, l := tokensOf(t, h)
			assert.Equal(t, want, tokens)
			assert.Equal(t, http.StatusBadRequest, l.ResponseCode)
			assert.Contains(t, l.ResponseBody, `"filter_blocked":true`)
		})
	}
}

// A stream over the limit is charged like any other, whether it is passed on or
// refused because a plugin has to read it whole.
func TestStreamedAnswer_OverTheLimit(t *testing.T) {
	t.Parallel()
	const limit = 32 << 10
	for _, c := range streamedCalls(t) {
		for _, encoding := range []string{"", "gzip", "br"} {
			if encoding == "br" && c.name == "openai responses" {
				continue // answered 502
			}
			t.Run(c.name+encoding, func(t *testing.T) {
				t.Parallel()
				body := strings.Repeat(c.text, 600) + c.end
				want := c.charge(t, body)
				for _, plugin := range []bool{false, true} {
					h := c.harness(t, c.answers(t, encoding, body))
					h.proxy.config.MaxResponseBytes = limit
					h.proxy.AddResponseHook(scopedBodyHook{applies: plugin})
					resp, got := c.sendAccepting(t, h, "/llm/rest/primary", c.body, encoding)
					status := http.StatusOK
					if plugin {
						status = http.StatusBadRequest
						assertRefusedAsTooLarge(t, resp, got)
					}
					assert.Equal(t, status, resp.StatusCode)
					tokens, l := tokensOf(t, h)
					assert.Equal(t, status, l.ResponseCode)
					assert.NotContains(t, l.ResponseBody, "\x00")
					if c.estimated { // from a part of the text
						assert.Equal(t, want[0], tokens[0])
						assert.InEpsilon(t, want[1], tokens[1], 0.05)
					} else {
						assert.Equal(t, want, tokens)
					}
				}
			})
		}
	}
}

// A caller who leaves a stream before its end is charged for what had arrived,
// as on the streaming route, also when nothing had been passed on yet.
func TestStreamedAnswer_ClientLeaves(t *testing.T) {
	t.Parallel()
	for _, c := range streamedCalls(t) {
		if strings.HasSuffix(c.name, "no usage") {
			continue // the same until its end
		}
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			padding := ":" + strings.Repeat(" ", 1<<20) + "\n\n" // events without text
			switch c.vendor {
			case models.OLLAMA:
				padding = strings.Repeat(" ", 1<<20) + "\n"
			case models.BEDROCK:
				padding = string(bedrockFrame(t, "ping", map[string]string{"p": strings.Repeat(" ", 1<<20)}))
			}
			leave := func(t *testing.T, prefix, body string, setUp func(h *failoverHarness)) []int {
				arrived, gone := make(chan struct{}), make(chan struct{})
				contentType := c.contentType(t)
				h := c.harness(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", contentType)
					_, _ = io.WriteString(w, strings.Repeat(c.text, 20))
					// More than the connection holds, so once it is written the
					// gateway has read the text.
					for range 14 {
						_, _ = io.WriteString(w, padding)
					}
					w.(http.Flusher).Flush()
					close(arrived)
					<-r.Context().Done()
					close(gone)
				})
				setUp(h)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(h.port)+prefix+c.path, strings.NewReader(body))
				require.NoError(t, err)
				req.Header.Set("Authorization", "Bearer "+h.apiKey)
				if c.vendor == models.BEDROCK {
					req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+h.apiKey+"/20261019/us-east-1/bedrock/aws4_request, SignedHeaders=host, Signature=x")
				}
				go func() {
					<-arrived
					cancel()
				}()
				if resp, err := http.DefaultClient.Do(req); err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
				<-gone
				tokens, l := tokensOf(t, h)
				assert.Equal(t, http.StatusOK, l.ResponseCode)
				return tokens
			}
			none := func(*failoverHarness) {}
			want := leave(t, "/llm/stream/primary", c.open, none)
			require.Positive(t, want[0])
			require.Positive(t, want[1])
			assert.Equal(t, want, leave(t, "/llm/rest/primary", c.body, none), "embedded")
			for _, applies := range []bool{false, true} {
				assert.Equal(t, want, leave(t, "/llm/rest/primary", c.body, func(h *failoverHarness) {
					h.proxy.AddResponseHook(scopedBodyHook{applies: applies})
				}), "plugin applies: %v", applies)
			}
		})
	}
}

// A stream that ends without its usage, after an exception or with nothing more,
// costs what it does on the streaming route. Claude's has told the prompt by then.
func TestStreamedAnswer_EndsWithoutItsUsage(t *testing.T) {
	t.Parallel()
	exception := string(streamDialect("bedrock").errorEvent(newEventFramer("application/vnd.amazon.eventstream"), "broken", true))
	for _, c := range streamedCalls(t) {
		for name, end := range map[string]string{"closes": "", "exception": exception} {
			if end != "" && c.vendor != models.BEDROCK {
				continue
			}
			t.Run(c.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				body := strings.Repeat(c.text, 600) + end
				run := func(prefix, sent string, limit int64, plugin bool) []int {
					h := c.harness(t, c.answers(t, "", body))
					h.proxy.config.MaxResponseBytes = limit
					h.proxy.AddResponseHook(scopedBodyHook{applies: plugin})
					c.send(t, h, prefix, sent)
					tokens, _ := tokensOf(t, h)
					return tokens
				}
				want := run("/llm/stream/primary", c.open, 0, false)
				require.Positive(t, want[0])
				require.GreaterOrEqual(t, want[1], 600)
				assert.Equal(t, want, run("/llm/rest/primary", c.body, 0, false))
				assert.Equal(t, want, run("/llm/rest/primary", c.body, 0, true), "plugin")
				large := run("/llm/rest/primary", c.body, 32<<10, false)
				assert.Equal(t, want[0], large[0], "over the limit")
				assert.InEpsilon(t, want[1], large[1], 0.05, "over the limit")
			})
		}
	}
}

// rewritingHook replaces the answer, usage and all.
type rewritingHook struct{ scopedBodyHook }

func (rewritingHook) OnBeforeWrite(context.Context, *ResponseWriteRequest) (*ResponseWriteResponse, error) {
	return &ResponseWriteResponse{Modified: true, Body: []byte("redacted"), Headers: map[string]string{"Content-Type": "application/json"}}, nil
}

// What a plugin makes of a stream is what the client gets and the log shows. The
// charge is the vendor's.
func TestStreamedAnswer_RewrittenByAPlugin(t *testing.T) {
	t.Parallel()
	for _, c := range streamedCalls(t) {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			want := c.charge(t, c.text+c.end)
			h := c.harness(t, c.answers(t, "", c.text+c.end))
			h.proxy.AddResponseHook(rewritingHook{scopedBodyHook{applies: true}})
			_, got := c.send(t, h, "/llm/rest/primary", c.body)
			assert.Equal(t, "redacted", string(got))
			tokens, l := tokensOf(t, h)
			assert.Equal(t, want, tokens)
			assert.Equal(t, "redacted", l.ResponseBody)
		})
	}
}

// The native reconciler charges a background response, so its stream is not.
func TestStreamedAnswer_BackgroundIsLeftToTheReconciler(t *testing.T) {
	t.Parallel()
	for _, c := range streamedCalls(t) {
		if c.name != "openai responses" {
			continue
		}
		for _, plugin := range []bool{false, true} {
			h := c.harness(t, c.answers(t, "", c.text+strings.Replace(c.end, `"id"`, `"background":true,"id"`, 1)))
			h.proxy.AddResponseHook(scopedBodyHook{applies: plugin})
			resp, _ := c.send(t, h, "/llm/rest/primary", strings.Replace(c.body, `{`, `{"background":true,`, 1))
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			recs, logs := h.usage()
			assert.Len(t, logs, 1)
			assert.Empty(t, recs)
		}
	}
}

// Hugging Face has no streaming route to compare with: the whole answer is
// counted, as for one that is not a stream.
func TestStreamedAnswer_HuggingFace(t *testing.T) {
	t.Parallel()
	body := strings.Repeat(`data: {"token":{"text":"hello"}}`+"\n\n", 100)
	h := newFailoverHarness(t, answerWith(http.StatusOK, "text/event-stream", body), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.HUGGINGFACE
		primary.Failover = models.LLMFailover{}
	})
	resp, got := h.post("/llm/rest/primary/models/gpt-4o", `{"inputs":"hi"}`)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", got)
	tokens, _ := tokensOf(t, h)
	assert.Greater(t, tokens[1], 100)
}

// A buffered answer is still charged once, from its usage.
func TestStreamedAnswer_OrdinaryAnswerOnce(t *testing.T) {
	t.Parallel()
	for _, a := range longAnswers() {
		for name, hook := range map[string]ResponseHook{"embedded": nil, "microgateway": scopedBodyHook{applies: false}, "plugin": scopedBodyHook{applies: true}} {
			t.Run(a.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				h := a.harness(t, 1<<20, "", []byte(a.start+"hello"+a.end))
				if hook != nil {
					h.proxy.AddResponseHook(hook)
				}
				resp, _ := a.send(t, h, "/llm/rest/primary", "")
				assert.Equal(t, http.StatusOK, resp.StatusCode)
				assertCharged(t, h, http.StatusOK)
			})
		}
	}
}

// A binary stream is not held back for a header it can't have.
func TestSetTokensUsedHeader_LeavesABinaryStream(t *testing.T) {
	body := io.NopCloser(strings.NewReader("x"))
	r, _ := http.NewRequestWithContext(context.WithValue(context.Background(), rateLimitResultKey{}, &ratelimit.Result{}), http.MethodPost, "/", nil)
	resp := &http.Response{StatusCode: 200, Body: body, Request: r, Header: http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}}}
	require.NoError(t, setTokensUsedHeader(resp, "bedrock", 10))
	assert.Equal(t, body, resp.Body)
}

// One event may be larger than what is kept of a stream over the limit, or than
// the limit itself. The events after it still count, the usage among them.
func TestStreamedAnswer_LargeBedrockEvents(t *testing.T) {
	t.Parallel()
	const limit = 32 << 10
	for _, c := range streamedCalls(t) {
		if c.vendor != models.BEDROCK || c.estimated {
			continue
		}
		event := func(size int) string {
			text := strings.Repeat("a ", size/2)
			switch c.name {
			case "bedrock converse":
				return string(bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": text}}))
			case "bedrock invoke, claude":
				return string(invokeChunk(t, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"`+text+`"}}`))
			}
			return string(invokeChunk(t, `{"contentBlockDelta":{"delta":{"text":"`+text+`"},"contentBlockIndex":0}}`))
		}
		for name, large := range map[string]string{
			"over a quarter of the limit": strings.Repeat(event(limit/2), 3),
			"over the limit":              event(3 * limit),
			"both":                        event(limit/2) + event(3*limit) + event(5*limit) + event(limit/2),
		} {
			for _, encoding := range []string{"", "gzip"} {
				t.Run(c.name+"/"+name+encoding, func(t *testing.T) {
					t.Parallel()
					body := strings.Repeat(c.text, 20) + large + c.text + c.end
					sent := compressed(t, encoding, []byte(body))
					h := c.harness(t, func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", c.contentType(t))
						if encoding != "" {
							w.Header().Set("Content-Encoding", encoding)
						}
						for b := sent; len(b) > 0; { // so that no read has a whole event
							n := min(5000, len(b))
							_, _ = w.Write(b[:n])
							w.(http.Flusher).Flush()
							b = b[n:]
						}
					})
					h.proxy.config.MaxResponseBytes = limit
					resp, got := c.sendAccepting(t, h, "/llm/rest/primary", c.body, encoding)
					require.Equal(t, http.StatusOK, resp.StatusCode)
					assert.True(t, string(sent) == string(got), "the client gets the vendor's bytes")
					tokens, l := tokensOf(t, h)
					assert.Equal(t, []int{700, 500}, tokens)
					assert.Equal(t, http.StatusOK, l.ResponseCode)
				})
			}
		}
	}
}

// Bedrock reports cached tokens apart from the prompt's. Nova names them
// differently on InvokeModelWithResponseStream (the counts are of a real
// answer), and Claude reports them twice, at the start and in Bedrock's metrics.
// OpenAI's formats count them in the prompt, where they are taken out.
func TestStreamedAnswer_CachedTokensOnce(t *testing.T) {
	t.Parallel()
	c := streamedCall{vendor: models.BEDROCK, path: "/model/m/invoke-with-response-stream", body: `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`}
	nova := func(read, write int) string {
		return string(invokeChunk(t, `{"contentBlockDelta":{"delta":{"text":"hello"},"contentBlockIndex":0}}`)) +
			string(invokeChunk(t, fmt.Sprintf(`{"metadata":{"usage":{"inputTokens":4,"outputTokens":3,"cacheReadInputTokenCount":%d,"cacheWriteInputTokenCount":%d}},`+
				`"amazon-bedrock-invocationMetrics":{"inputTokenCount":0,"outputTokenCount":0}}`, read, write)))
	}
	claude := string(invokeChunk(t, `{"type":"message_start","message":{"usage":{"input_tokens":4,"output_tokens":1,"cache_read_input_tokens":1871,"cache_creation_input_tokens":20,"cache_creation":{"ephemeral_5m_input_tokens":8,"ephemeral_1h_input_tokens":12}}}}`)) +
		string(invokeChunk(t, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}`)) +
		string(invokeChunk(t, `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`)) +
		string(invokeChunk(t, `{"type":"message_stop","amazon-bedrock-invocationMetrics":{"inputTokenCount":4,"outputTokenCount":3,"cacheReadInputTokenCount":1871,"cacheWriteInputTokenCount":20}}`))
	openAI := func(metrics string) string {
		return string(invokeChunk(t, `{"choices":[{"index":0,"delta":{"content":"hello"}}]}`)) +
			string(invokeChunk(t, `{"choices":[],"usage":{"prompt_tokens":1895,"completion_tokens":3,"total_tokens":1898,`+
				`"prompt_tokens_details":{"cached_tokens":1871,"cache_write_tokens":20}}`+metrics+`}`))
	}
	for name, a := range map[string]struct {
		body        string
		read, write int
	}{
		"nova writes": {nova(0, 1871), 0, 1871}, "nova reads": {nova(1871, 0), 1871, 0}, "claude": {claude, 1871, 20},
		"openai":                {openAI(""), 1871, 20},
		"openai, metrics":       {openAI(`,"amazon-bedrock-invocationMetrics":{"inputTokenCount":1895,"outputTokenCount":3}`), 1871, 20},
		"openai, metrics apart": {openAI(`,"amazon-bedrock-invocationMetrics":{"inputTokenCount":4,"outputTokenCount":3,"cacheReadInputTokenCount":1871,"cacheWriteInputTokenCount":20}`), 1871, 20},
		"openai responses": {string(invokeChunk(t, `{"type":"response.output_text.delta","delta":"hello"}`)) +
			string(invokeChunk(t, `{"type":"response.completed","response":{"usage":{"input_tokens":1895,"output_tokens":3,"input_tokens_details":{"cached_tokens":1871,"cache_write_tokens":20}}}}`)), 1871, 20},
	} {
		for _, prefix := range []string{"/llm/rest/primary", "/llm/stream/primary"} {
			t.Run(name+prefix, func(t *testing.T) {
				t.Parallel()
				h := c.harness(t, c.answers(t, "", a.body))
				c.send(t, h, prefix, c.body)
				tokens, _ := tokensOf(t, h)
				assert.Equal(t, []int{4, 3}, tokens)
				recs, _ := h.usage()
				assert.Equal(t, a.read, recs[0].CacheReadPromptTokens)
				assert.Equal(t, a.write, recs[0].CacheWritePromptTokens)
				hour := 0
				if name == "claude" {
					hour = 12
				}
				assert.Equal(t, hour, recs[0].CacheWrite1hPromptTokens)
			})
		}
	}
}

// Without alt=sse Gemini streams a JSON array, whose Content-Type does not say
// that it is a stream. The method in the path does, on every route.
func TestStreamedAnswer_GeminiArray(t *testing.T) {
	t.Parallel()
	const body = `[{"candidates":[{"content":{"parts":[{"text":"hel"}]}}],"usageMetadata":{"promptTokenCount":700,"candidatesTokenCount":1}}
,{"candidates":[{"content":{"parts":[{"text":"lo"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":700,"candidatesTokenCount":500,"totalTokenCount":1200}}]`
	for prefix, status := range map[string]int{"/llm/call/primary": http.StatusOK, "/llm/stream/primary": http.StatusOK, "/llm/rest/primary": http.StatusBadRequest} {
		t.Run(prefix, func(t *testing.T) {
			t.Parallel()
			var called atomic.Bool
			h := cutOffVendorOf(t, models.GOOGLEAI).harness(t, func(w http.ResponseWriter, r *http.Request) {
				called.Store(true)
				answerWith(http.StatusOK, "application/json", body)(w, r)
			}, false)
			resp, got := longAnswer{vendor: models.GOOGLEAI, path: "/v1beta/models/gpt-4o:streamGenerateContent", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`}.send(t, h, prefix, "")
			require.Equal(t, status, resp.StatusCode, "%s", got)
			if status != http.StatusOK {
				assert.False(t, called.Load(), "refused before the vendor is called")
				return
			}
			tokens, _ := tokensOf(t, h)
			assert.Equal(t, []int{700, 500}, tokens)
		})
	}
}

// A stream that reported only its output before it ended lacks the prompt, which
// is then estimated on every route.
func TestStreamedAnswer_OutputWithoutPrompt(t *testing.T) {
	t.Parallel()
	c := streamedCall{vendor: models.BEDROCK, path: "/model/m/invoke-with-response-stream",
		body: `{"anthropic_version":"bedrock-2023-05-31","max_tokens":9,"messages":[{"role":"user","content":"Say this is a test!"}]}`}
	body := string(invokeChunk(t, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}`)) +
		string(invokeChunk(t, `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":500}}`))
	charged := map[string][]int{}
	for _, prefix := range []string{"/llm/stream/primary", "/llm/rest/primary"} {
		h := c.harness(t, c.answers(t, "", body))
		c.send(t, h, prefix, c.body)
		charged[prefix], _ = tokensOf(t, h)
		assert.Positive(t, charged[prefix][0], prefix)
		assert.Equal(t, 500, charged[prefix][1], prefix)
	}
	assert.Equal(t, charged["/llm/stream/primary"], charged["/llm/rest/primary"])
}

// A caller who leaves a compressed stream pays what the plain one costs.
func TestStreamedAnswer_ClientLeavesCompressed(t *testing.T) {
	t.Parallel()
	for _, c := range streamedCalls(t) {
		if strings.HasSuffix(c.name, "no usage") {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			padding := ": " + noise(200_000) + "\n\n" // no text, and more than the server holds back
			switch c.vendor {
			case models.OLLAMA:
				padding = `{"p":"` + noise(200_000) + `"}` + "\n"
			case models.BEDROCK:
				padding = string(bedrockFrame(t, "ping", map[string]string{"p": noise(200_000)}))
			}
			leave := func(encoding string) ([]int, int) {
				var sent bytes.Buffer
				write, flush := io.Writer(&sent), func() error { return nil }
				if encoding != "" {
					z := gzip.NewWriter(&sent)
					write, flush = z, z.Flush
				}
				_, _ = io.WriteString(write, strings.Repeat(c.text, 20))
				require.NoError(t, flush())
				text := int64(sent.Len())
				_, _ = io.WriteString(write, padding)
				require.NoError(t, flush())
				h := c.harness(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", c.contentType(t))
					if encoding != "" {
						w.Header().Set("Content-Encoding", encoding)
					}
					_, _ = w.Write(sent.Bytes())
					w.(http.Flusher).Flush()
					<-r.Context().Done()
				})
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(h.port)+"/llm/rest/primary"+c.path, strings.NewReader(c.body))
				require.NoError(t, err)
				req.Header.Set("Accept-Encoding", "gzip")
				req.Header.Set("Authorization", "Bearer "+h.apiKey)
				if c.vendor == models.BEDROCK {
					req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+h.apiKey+"/20261019/us-east-1/bedrock/aws4_request, SignedHeaders=host, Signature=x")
				}
				resp, err := http.DefaultClient.Do(req)
				require.NoError(t, err)
				defer resp.Body.Close()
				_, err = io.CopyN(io.Discard, resp.Body, text) // what the client has, the gateway has read
				require.NoError(t, err)
				cancel()
				tokens, l := tokensOf(t, h)
				return tokens, l.ResponseCode
			}
			want, wantCode := leave("")
			require.Positive(t, want[1])
			got, code := leave("gzip")
			assert.Equal(t, want, got)
			assert.Equal(t, wantCode, code)
		})
	}
}
