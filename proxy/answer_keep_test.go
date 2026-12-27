package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
)

// longAnswer is a vendor's buffered answer: start, any text, end.
type longAnswer struct {
	name       string
	vendor     models.Vendor
	path, body string
	start, end string
}

func longAnswers() []longAnswer {
	const chat = `"messages":[{"role":"user","content":"hi"}]}`
	return []longAnswer{
		{"openai", models.OPENAI, "/v1/chat/completions", `{"model":"gpt-4o",` + chat,
			`{"id":"c","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"`,
			`"},"finish_reason":"stop"}],"usage":{"prompt_tokens":700,"completion_tokens":500,"total_tokens":1200}}`},
		{"openai responses", models.OPENAI, "/v1/responses", `{"model":"gpt-4o","input":"hi"}`,
			`{"id":"resp_abc123","object":"response","status":"completed","model":"gpt-4o","output":[{"type":"message","content":[{"type":"output_text","text":"`,
			`"}]}],"usage":{"input_tokens":700,"output_tokens":500,"total_tokens":1200}}`},
		{"anthropic", models.ANTHROPIC, "/v1/messages", `{"model":"gpt-4o","max_tokens":9,` + chat,
			`{"id":"m","type":"message","model":"gpt-4o","content":[{"type":"text","text":"`,
			`"}],"stop_reason":"end_turn","usage":{"input_tokens":700,"output_tokens":500}}`},
		{"google", models.GOOGLEAI, "/v1beta/models/gpt-4o:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			`{"candidates":[{"content":{"parts":[{"text":"`,
			`"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":700,"candidatesTokenCount":500},"modelVersion":"gpt-4o"}`},
		{"ollama", models.OLLAMA, "/api/chat", `{"model":"gpt-4o","stream":false,` + chat,
			`{"model":"gpt-4o","message":{"role":"assistant","content":"`,
			`"},"done":true,"prompt_eval_count":700,"eval_count":500}`},
		{"bedrock", models.BEDROCK, "/model/m/converse", `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`,
			`{"output":{"message":{"role":"assistant","content":[{"text":"`,
			`"}]}},"stopReason":"end_turn","usage":{"inputTokens":700,"outputTokens":500,"totalTokens":1200}}`},
	}
}

// unreadable: the gateway replaces the ids in a Responses answer. It asks for
// gzip, and answers 502 to anything else.
func (a longAnswer) unreadable(contentEncoding string) bool {
	return a.name == "openai responses" && contentEncoding == "br"
}

func (a longAnswer) harness(t *testing.T, limit int64, contentEncoding string, body []byte) *failoverHarness {
	h := cutOffVendorOf(t, a.vendor).harness(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if contentEncoding != "" {
			w.Header().Set("Content-Encoding", contentEncoding)
		}
		_, _ = w.Write(body)
	}, false)
	h.proxy.config.MaxResponseBytes = limit
	return h
}

// send makes the call and returns the answer as it came.
func (a longAnswer) send(t *testing.T, h *failoverHarness, prefix, acceptEncoding string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(h.port)+prefix+a.path, strings.NewReader(a.body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.apiKey)
	if a.vendor == models.BEDROCK {
		req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+h.apiKey+"/20261019/us-east-1/bedrock/aws4_request, SignedHeaders=host, Signature=x")
	}
	if acceptEncoding != "" {
		req.Header.Set("Accept-Encoding", acceptEncoding)
	}
	resp, err := (&http.Client{Transport: &http.Transport{DisableCompression: true, DisableKeepAlives: true}}).Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp, got
}

func compressed(t *testing.T, contentEncoding string, plain []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	var enc io.WriteCloser
	switch contentEncoding {
	case "":
		return plain
	case "gzip":
		enc = gzip.NewWriter(&buf)
	case "br":
		enc = brotli.NewWriterLevel(&buf, 1)
	}
	_, err := enc.Write(plain)
	require.NoError(t, err)
	require.NoError(t, enc.Close())
	return buf.Bytes()
}

// noise is text that does not compress to less than about three quarters.
func noise(n int) string {
	b := make([]byte, n*3/4)
	_, _ = rand.New(rand.NewSource(1)).Read(b)
	return base64.StdEncoding.EncodeToString(b)
}

func assertCharged(t *testing.T, h *failoverHarness, status int) models.ProxyLog {
	t.Helper()
	recs, logs := h.usage()
	require.Len(t, logs, 1)
	assert.Equal(t, status, logs[0].ResponseCode)
	require.Len(t, recs, 1)
	assert.Equal(t, []int{700, 500}, []int{recs[0].PromptTokens, recs[0].ResponseTokens})
	return logs[0]
}

// An answer over the limit that nothing has to read reaches the client byte for
// byte, in the vendor's encoding, and is charged from the vendor's usage.
func TestLongAnswer_PassesOn(t *testing.T) {
	t.Parallel()
	const limit = 128 << 10
	for _, a := range longAnswers() {
		for name, text := range map[string]string{
			"noise": noise(1 << 20),                 // over the limit also when compressed
			"words": strings.Repeat("word ", 1<<17), // only when decoded
		} {
			for _, encoding := range []string{"", "gzip", "br"} {
				if a.unreadable(encoding) {
					continue
				}
				t.Run(a.name+"/"+name+"/"+encoding, func(t *testing.T) {
					t.Parallel()
					sent := compressed(t, encoding, []byte(a.start+text+a.end))
					assert.Equal(t, name == "noise" || encoding == "", len(sent) > limit)
					h := a.harness(t, limit, encoding, sent)
					h.proxy.AddResponseHook(scopedBodyHook{applies: false}) // as on a Microgateway
					resp, got := a.send(t, h, "/llm/rest/primary", encoding)
					assert.Equal(t, http.StatusOK, resp.StatusCode)
					l := assertCharged(t, h, http.StatusOK)
					if a.name == "openai responses" { // whose ids the gateway replaces
						assert.Contains(t, string(got), text)
						return
					}
					assert.Equal(t, encoding, resp.Header.Get("Content-Encoding"))
					assert.True(t, bytes.Equal(sent, got), "%d bytes sent, %d received", len(sent), len(got))
					assert.True(t, strings.HasPrefix(l.ResponseBody, a.start))
					assert.LessOrEqual(t, len(l.ResponseBody), maxBodySize)
				})
			}
		}
	}
}

// With a response plugin or filter on the LLM, which could not be given such an
// answer, the call is refused. The vendor's usage is still charged.
func TestLongAnswer_RefusedWhenItMustBeRead(t *testing.T) {
	t.Parallel()
	const limit = 128 << 10
	for _, a := range longAnswers() {
		for name, tc := range map[string]struct {
			hook     bool
			failMode string
			encoding string // sent by the vendor
			text     string
		}{
			"plugin":              {hook: true, text: noise(1 << 20)},
			"plugin, gzip":        {hook: true, encoding: "gzip", text: noise(1 << 20)},
			"plugin, small br":    {hook: true, encoding: "br", text: strings.Repeat("word ", 1<<17)},
			"filter":              {failMode: "closed", text: noise(1 << 20)},
			"filter that is open": {failMode: "open", text: noise(1 << 20)},
			"filter, small br":    {failMode: "open", encoding: "br", text: strings.Repeat("word ", 1<<17)},
		} {
			if a.unreadable(tc.encoding) {
				continue
			}
			t.Run(a.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				h := a.harness(t, limit, tc.encoding, compressed(t, tc.encoding, []byte(a.start+tc.text+a.end)))
				if tc.hook {
					h.proxy.AddResponseHook(scopedBodyHook{applies: true})
				} else {
					f := forbiddenResponseGuardrail()
					f.Config["fail_mode"] = tc.failMode
					h.primary.Filters = []*models.Filter{f}
					require.NoError(t, h.db.Save(h.primary).Error)
					require.NoError(t, h.proxy.loadResources())
				}
				resp, got := a.send(t, h, "/llm/rest/primary", tc.encoding)
				assertRefusedAsTooLarge(t, resp, got)
				l := assertCharged(t, h, http.StatusBadRequest)
				assert.Contains(t, l.ResponseBody, tc.text[:1000], "the start of the vendor's answer")
			})
		}
	}
}

func assertRefusedAsTooLarge(t *testing.T, resp *http.Response, got []byte) {
	t.Helper()
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	var e ErrorResponse
	require.NoError(t, json.Unmarshal(got, &e), "%.200s", got)
	assert.Equal(t, "response_too_large", e.Error)
	assert.Contains(t, e.Message, "GATEWAY_MAX_RESPONSE_SIZE")
}

// Below the limit nothing changes, also for a compressed answer.
func TestLongAnswer_AtTheLimit(t *testing.T) {
	t.Parallel()
	a := longAnswers()[0]
	plain := []byte(a.start + "word" + a.end)
	for _, over := range []int{0, 1} {
		h := a.harness(t, int64(len(plain)-over), "gzip", compressed(t, "gzip", plain))
		h.proxy.AddResponseHook(scopedBodyHook{applies: true})
		resp, got := a.send(t, h, "/llm/rest/primary", "gzip")
		if over == 1 {
			assertRefusedAsTooLarge(t, resp, got)
			continue
		}
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, string(plain), string(got))
		assertCharged(t, h, http.StatusOK)
	}
}

// A vendor may answer a streaming request with one JSON object, compressed or
// not, which the response filters read whole.
func TestLongAnswer_JSONToAStreamingRequest(t *testing.T) {
	t.Parallel()
	const limit = 128 << 10
	for _, encoding := range []string{"", "gzip", "br"} {
		t.Run(encoding, func(t *testing.T) {
			t.Parallel()
			a := longAnswers()[0]
			a.body = failoverStreamBody
			h := a.harness(t, limit, encoding, compressed(t, encoding, []byte(a.start+strings.Repeat("word ", 1<<17)+a.end)))
			h.primary.Filters = []*models.Filter{forbiddenResponseGuardrail()}
			require.NoError(t, h.db.Save(h.primary).Error)
			require.NoError(t, h.proxy.loadResources())
			hook := &streamCompleteHook{done: make(chan *StreamCompleteRequest, 2)}
			h.proxy.AddResponseHook(hook)
			resp, got := a.send(t, h, "/llm/stream/primary", "")
			assertRefusedAsTooLarge(t, resp, got)
			assertCharged(t, h, http.StatusBadRequest)
			end := oneCompletion(t, hook)
			assert.Equal(t, http.StatusBadRequest, end.StatusCode)
			assert.Empty(t, end.AccumulatedResponse)
		})
	}
}

// The token count header needs the usage before the answer goes out: one over
// the limit goes without it, and is counted.
func TestLongAnswer_NoTokensUsedHeader(t *testing.T) {
	t.Parallel()
	a := longAnswers()[0]
	sent := []byte(a.start + noise(1<<20) + a.end)
	h := a.harness(t, 128<<10, "", sent)
	rl := newTestLimiter(t, true, nil)
	rl.set(h.primary.ID, rlRule("tpm", ratelimit.LimitTokens, 5000))
	h.proxy.SetRateLimiter(rl)
	resp, got := a.send(t, h, "/llm/rest/primary", "")
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.True(t, bytes.Equal(sent, got))
	assert.Empty(t, resp.Header.Get("X-RateLimit-Tokens-Used"))
	assertCharged(t, h, http.StatusOK)
	require.Eventually(t, func() bool {
		return rl.lim.Evaluate(context.Background(), []ratelimit.Rule{rlRule("tpm", ratelimit.LimitTokens, 5000)},
			ratelimit.Request{}).Headers["X-RateLimit-Remaining"] == "3800"
	}, 5*time.Second, 20*time.Millisecond)
}

// The gateway holds no more than the limit allows of an answer far over it,
// whether it passes it on or refuses it. Not parallel: it measures the heap.
func TestLongAnswer_MemoryIsBounded(t *testing.T) {
	const limit, size = 2 << 20, 32 << 20
	a := longAnswers()[0]
	piece := strings.Repeat("word ", 1000)
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused=%v", refused), func(t *testing.T) {
			var before uint64
			var during atomic.Uint64
			h := cutOffVendorOf(t, a.vendor).harness(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, a.start)
				for n := 0; n < size; n += len(piece) {
					_, _ = io.WriteString(w, piece)
				}
				w.(http.Flusher).Flush()
				during.Store(settledHeap()) // the gateway has read what was sent
				_, _ = io.WriteString(w, a.end)
			}, false)
			h.proxy.config.MaxResponseBytes = limit
			h.proxy.AddResponseHook(scopedBodyHook{applies: refused})
			before = settledHeap()
			req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(h.port)+"/llm/rest/primary"+a.path, strings.NewReader(a.body))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+h.apiKey)
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			got := newHashed()
			_, err = io.Copy(got, resp.Body)
			require.NoError(t, err)
			status := http.StatusOK
			if refused {
				status = http.StatusBadRequest
			} else {
				assert.Greater(t, got.n.Load(), int64(size))
			}
			assert.Equal(t, status, resp.StatusCode)
			assert.Less(t, int64(during.Load())-int64(before), int64(2*limit), "heap growth while the answer is read")
			assertCharged(t, h, status)
		})
	}
}

// A small body that decodes to far more is given up on.
func TestLargeAnswer_DecodingIsBounded(t *testing.T) {
	t.Parallel()
	const limit = 64 << 10
	plain := []byte(`{"a":"` + strings.Repeat("a", 3*maxExpansion*limit) + `","usage":{}}`)
	for _, encoding := range []string{"gzip", "br"} {
		bomb := compressed(t, encoding, plain)
		require.Less(t, len(bomb), limit)
		got, err := decompressUpTo(bomb, encoding, limit)
		assert.ErrorIs(t, err, errAnswerTooLarge)
		assert.Empty(t, got)
		l := newLargeAnswer(encoding, limit)
		_, _ = l.Write(bomb)
		l.close()
		assert.LessOrEqual(t, l.size, maxExpansion*limit)
		body, _ := l.charged()
		assert.Nil(t, body)
		l.close()
	}
}

// An answer that can't be decoded is still read to its end, and closed.
func TestLargeAnswer_Undecodable(t *testing.T) {
	t.Parallel()
	for _, encoding := range []string{"gzip", "br", "zstd"} {
		l := newLargeAnswer(encoding, 1000)
		for range 100 {
			n, err := l.Write([]byte(noise(1000)))
			assert.Equal(t, len(noise(1000)), n)
			assert.NoError(t, err)
		}
		l.close()
		body, _ := l.charged()
		assert.Nil(t, body)
	}
}

func TestLargeAnswer_Logged(t *testing.T) {
	t.Parallel()
	l := newLargeAnswer("", 10)
	_, _ = l.Write([]byte("x" + strings.Repeat("é", maxBodySize)))
	assert.Equal(t, "x"+strings.Repeat("é", maxBodySize/2), l.logged())
	l = newLargeAnswer("", 10)
	_, _ = l.Write([]byte("ID3\x04\x00\x00\x00\x00\x00\x00\xff\xfb\x90" + strings.Repeat("\x00", 100_000)))
	assert.Equal(t, "not text: audio/mpeg, 100013 bytes", l.logged())
}

// The usage is found at either end of the answer, and a tool call's arguments
// don't pass for the model.
func TestLargeAnswer_Charged(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("z", 3*droppedTail)
	for in, want := range map[string]string{
		`{"model":"m","content":[{"input":{"model":"x"}},"` + big + `"],"usage":{"n":2}}`: `{"model":"m","usage":{"n":2}}`,
		`{"usage": {"n":2},"data":"` + big + `","model": "m"}`:                            `{"model":"m","usage":{"n":2}}`,
		`{"model":"m","text":"` + big + `\"usage\":{\"n\":9}"}`:                           `{"model":"m"}`,
		`{"data":"` + big + `"}`: ``,
		`{"data":"` + big + `","tools":[{"usage":{"n":9},"model":"x"}]}`: ``,
		`["` + big + `",{"usage":{"n":2}}]`:                              ``,
	} {
		for _, read := range []int{100, 10_000, len(in)} {
			l := newLargeAnswer("", 1000)
			for b := []byte(in); len(b) > 0; b = b[min(read, len(b)):] {
				_, _ = l.Write(b[:min(read, len(b))])
			}
			got, usage := l.charged()
			assert.Equal(t, want, string(got), "%.60s in writes of %d", in, read)
			assert.Equal(t, strings.Contains(want, "usage"), usage)
		}
	}
}
