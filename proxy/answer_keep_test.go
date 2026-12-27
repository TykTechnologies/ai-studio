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
	"net/http/httptest"
	"net/http/httputil"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/analytics"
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
	h := cutOffVendor{vendor: a.vendor}.harness(t, func(w http.ResponseWriter, _ *http.Request) {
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

// An answer that fits only compressed is decoded once: the part up to the limit
// and the rest are read as one.
func TestAnswerBuffer_PlainOverTheLimit(t *testing.T) {
	t.Parallel()
	const limit = 64 << 10
	plain := []byte(`{"model":"m","content":"` + strings.Repeat("a", 3*limit) + `","usage":{"n":2}}`)
	for _, encoding := range []string{"gzip", "br"} {
		a := newAnswerBuffer()
		a.limit = limit
		a.add(compressed(t, encoding, plain), encoding)
		require.Nil(t, a.large)
		_, err := a.plain(encoding)
		assert.ErrorIs(t, err, errAnswerTooLarge)
		require.NotNil(t, a.large)
		a.close()
		assert.Zero(t, a.buffer.Len())
		assert.Equal(t, len(plain), a.large.size)
		assert.Equal(t, 3*limit, a.large.text.n)
		assert.False(t, a.large.cut)
		body, usage := a.large.charged()
		assert.Equal(t, `{"model":"m","usage":{"n":2}}`, string(body))
		assert.True(t, usage)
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

// The usage is read from the end of an answer only when that is its end: right
// after a brace somewhere in it, a tool call's arguments could pass for it.
func TestLargeAnswer_ChargedWhenCut(t *testing.T) {
	t.Parallel()
	const limit = 64 << 10
	for name, tc := range map[string]struct{ start, inside, want string }{
		"gemini": {`{"modelVersion":"m","candidates":[{"content":{"parts":[{"text":"`,
			`"},{"functionCall":{"args":{"usageMetadata":{"promptTokenCount":1}}`, `{"modelVersion":"m"}`},
		"responses": {`{"model":"m","output":[{"text":"`, `"}],"tools":[{"parameters":{"usage":{"input_tokens":1}}`, `{"model":"m"}`},
	} {
		upTo := func(size int) string {
			return tc.start + strings.Repeat("a", size-len(tc.start)-len(tc.inside)) + tc.inside
		}
		for _, encoding := range []string{"gzip", "br"} {
			l := newLargeAnswer(encoding, limit)
			_, _ = l.Write(compressed(t, encoding, []byte(upTo(maxExpansion*limit)+"}}]}")))
			l.close()
			got, usage := l.charged()
			assert.Equal(t, tc.want, string(got), "%s, %s: too large to decode", name, encoding)
			assert.False(t, usage)
		}
		var broken bytes.Buffer
		zw := gzip.NewWriter(&broken)
		_, _ = io.WriteString(zw, upTo(2*limit))
		require.NoError(t, zw.Flush())
		l := newLargeAnswer("gzip", limit)
		_, _ = l.Write(broken.Bytes())
		l.close()
		got, _ := l.charged()
		assert.Equal(t, tc.want, string(got), "%s: broken off", name)

		_, l, whole, err := plainJSONAnswer(&http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(upTo(maxExpansion*limit+1) + "}}]}"))}, limit)
		require.NoError(t, err)
		require.True(t, whole)
		got, _ = l.charged()
		assert.Equal(t, tc.want, string(got), "%s: to a streaming request", name)
	}
}

// No call passes uncharged because its usage lies past what is decoded: the
// prompt is estimated, and the text of one passed on. A vendor's error is not billed, nor a background
// response, which the native reconciler charges.
func TestLongAnswer_WithoutUsageToRead(t *testing.T) {
	t.Parallel()
	const limit = 16 << 10
	chat, responses := longAnswers()[0], longAnswers()[1]
	background := responses
	background.body = `{"model":"gpt-4o","input":"hi","background":true}`
	background.start = `{"background":true,` + responses.start[1:]
	unread, zero := chat, chat
	unread.end = strings.Replace(chat.end, ":700", `:"many"`, 1)
	zero.end = `"}}],"usage":{"total_tokens":1200}}`
	image := chat
	image.path = "/v1/images/generations"
	past := strings.Repeat("word ", limit*maxExpansion/5)
	for name, tc := range map[string]struct {
		longAnswer
		text          string
		status        int
		refused       bool
		wantEstimated bool
	}{
		"passed on":               {chat, past, 200, false, true},
		"refused":                 {chat, past, 200, true, true},
		"vendor error":            {chat, past, 500, false, false},
		"vendor error, refused":   {chat, past, 500, true, false},
		"unreadable, refused":     {unread, noise(4 * limit), 200, true, true},
		"no counts, refused":      {zero, noise(4 * limit), 200, true, true},
		"image":                   {image, past, 200, false, false},
		"background, usage":       {background, noise(4 * limit), 200, false, false},
		"background, refused":     {background, noise(4 * limit), 200, true, false},
		"background, not decoded": {background, past, 200, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sent := compressed(t, "gzip", []byte(tc.start+tc.text+tc.end))
			h := cutOffVendorOf(t, tc.vendor).harness(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Encoding", "gzip")
				w.WriteHeader(tc.status)
				_, _ = w.Write(sent)
			}, false)
			h.proxy.config.MaxResponseBytes = limit
			h.proxy.AddResponseHook(scopedBodyHook{applies: tc.refused})
			resp, _ := tc.send(t, h, "/llm/rest/primary", "gzip")
			want := tc.status
			if tc.refused {
				want = http.StatusBadRequest
			}
			assert.Equal(t, want, resp.StatusCode)
			recs, logs := h.usage()
			require.Len(t, logs, 1)
			assert.Equal(t, want, logs[0].ResponseCode)
			if !tc.wantEstimated {
				for _, rec := range recs { // an error has one, without tokens
					assert.Zero(t, rec.PromptTokens+rec.ResponseTokens)
				}
				return
			}
			require.Len(t, recs, 1)
			assert.Positive(t, recs[0].PromptTokens)
			if tc.refused { // the client got nothing of it
				assert.Zero(t, recs[0].ResponseTokens)
			} else {
				assert.InDelta(t, len(past)/4, recs[0].ResponseTokens, 100)
			}
		})
	}
}

// Hugging Face reports no usage: the whole answer is counted, over the limit too.
func TestLongAnswer_HuggingFace(t *testing.T) {
	t.Parallel()
	a := longAnswer{"hugging face", models.HUGGINGFACE, "/models/gpt-4o", `{"inputs":"hi"}`, `[{"generated_text":"`, `"}]`}
	const limit = 128 << 10
	for _, size := range []int{limit / 2, 3 * limit} {
		for _, end := range []string{a.end, `","usage":{"total_tokens":1}}]`} {
			sent := []byte(a.start + strings.Repeat("word ", size/5) + end)
			h := a.harness(t, limit, "", sent)
			resp, got := a.send(t, h, "/llm/rest/primary", "")
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.True(t, bytes.Equal(sent, got))
			recs, logs := h.usage()
			require.Len(t, logs, 1)
			require.Len(t, recs, 1)
			assert.Equal(t, "gpt-4o", recs[0].RequestedModel) // which prices it
			if size > limit {                                 // below it, the parser finds the request already read
				assert.Positive(t, recs[0].PromptTokens)
			}
			assert.InDelta(t, size/4, recs[0].ResponseTokens, float64(size/15), "%d bytes", size)
		}
	}
}

// It is counted too when it is refused, as other vendors' usage is charged.
func TestLongAnswer_HuggingFaceRefused(t *testing.T) {
	t.Parallel()
	a := longAnswer{vendor: models.HUGGINGFACE, path: "/models/gpt-4o", body: `{"inputs":"hi"}`}
	const size = 400_000
	h := a.harness(t, 128<<10, "", []byte(`[{"generated_text":"`+strings.Repeat("word ", size/5)+`"}]`))
	h.proxy.AddResponseHook(scopedBodyHook{applies: true})
	resp, got := a.send(t, h, "/llm/rest/primary", "")
	assertRefusedAsTooLarge(t, resp, got)
	recs, logs := h.usage()
	require.Len(t, logs, 1)
	assert.Equal(t, http.StatusBadRequest, logs[0].ResponseCode)
	require.Len(t, recs, 1)
	assert.Positive(t, recs[0].PromptTokens)
	assert.InDelta(t, size/4, recs[0].ResponseTokens, 100)
}

// So is what had arrived of a stream whose client leaves, below the limit too.
func TestServeUpstream_HuggingFaceStream(t *testing.T) {
	t.Parallel()
	a := longAnswer{vendor: models.HUGGINGFACE, path: "/models/gpt-4o", body: `{"inputs":"hi","stream":true}`}
	const takes = 400_000
	stream := strings.NewReader(strings.Repeat(`data: {"token":{"text":"hello"}}`+"\n\n", 60_000))
	h := a.sendTo(t, &failingWriter{ResponseWriter: httptest.NewRecorder(), left: takes}, false, int(DefaultMaxResponseBytes), "text/event-stream", "", stream)
	recs, logs := h.usage()
	require.Len(t, logs, 1)
	assert.Equal(t, http.StatusOK, logs[0].ResponseCode)
	require.Len(t, recs, 1)
	assert.Positive(t, recs[0].PromptTokens)
	assert.GreaterOrEqual(t, recs[0].ResponseTokens, takes/4)
	assert.LessOrEqual(t, recs[0].ResponseTokens, (takes+64<<10)/4) // and one read more
}

// encodingHook notes the encoding a header plugin is shown.
type encodingHook struct {
	bodyHook
	saw chan string
}

func (h encodingHook) OnBeforeWriteHeaders(_ context.Context, r *HeadersRequest) (*HeadersResponse, error) {
	h.saw <- r.Headers["Content-Encoding"]
	return &HeadersResponse{}, nil
}

// A compressed answer is decoded once for the plugins, the filters and the
// client, who get what they got when each had it decoded.
func TestBufferedResponse_DecodedOnce(t *testing.T) {
	t.Parallel()
	a := longAnswers()[0]
	plain := []byte(a.start + "hello" + a.end)
	for _, encoding := range []string{"gzip", "br"} {
		c := newBufferedResponseCapture(httptest.NewRecorder())
		c.Header().Set("Content-Encoding", encoding)
		_, _ = c.Write(compressed(t, encoding, plain))
		first, err := c.plain(encoding)
		require.NoError(t, err)
		assert.Same(t, &first[0], &c.CapturedBody()[0])
		c.ModifyBody(compressed(t, encoding, []byte("changed")))
		assert.Equal(t, "changed", string(c.CapturedBody()), "not the body it replaced")
		c.ModifyBody(compressed(t, encoding, plain))
		first, err = c.plain(encoding)
		require.NoError(t, err)
		require.NoError(t, c.tryDecompression())
		assert.Same(t, &first[0], &c.buffer.Bytes()[0])
		assert.Nil(t, c.decoded, "kept twice")

		h := a.harness(t, 1<<20, encoding, compressed(t, encoding, plain))
		hook := encodingHook{saw: make(chan string, 1)}
		h.proxy.AddResponseHook(hook)
		resp, got := a.send(t, h, "/llm/rest/primary", encoding)
		assert.Equal(t, string(plain), string(got))
		assert.Empty(t, resp.Header.Get("Content-Encoding"))
		assert.Equal(t, encoding, <-hook.saw)
		assertCharged(t, h, http.StatusOK)
	}
}

// An answer that breaks off midway ends in an error for the client too, whether
// or not it has part of it already, and the log has the reason. The hook is one for
// another LLM, as on a Microgateway.
func TestLongAnswer_BreaksOff(t *testing.T) {
	t.Parallel()
	a := longAnswers()[0]
	for _, size := range []int{100_000, 600_000} { // below the limit and over it
		for name, want := range map[string]int{"vendor": http.StatusBadGateway, "time limit": http.StatusGatewayTimeout} {
			t.Run(fmt.Sprintf("%s/%d", name, size), func(t *testing.T) {
				t.Parallel()
				h := cutOffVendorOf(t, a.vendor).harness(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, a.start+noise(size))
					w.(http.Flusher).Flush()
					if want == http.StatusGatewayTimeout {
						<-r.Context().Done()
					}
					panic(http.ErrAbortHandler)
				}, false)
				h.proxy.config.MaxResponseBytes = 128 << 10
				if want == http.StatusGatewayTimeout {
					h.proxy.config.LLMTimeout = 2 * time.Second
				}
				h.proxy.AddResponseHook(scopedBodyHook{applies: false})
				req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(h.port)+"/llm/rest/primary"+a.path, strings.NewReader(a.body))
				require.NoError(t, err)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+h.apiKey)
				resp, err := http.DefaultClient.Do(req)
				if size > 128<<10 {
					require.NoError(t, err)
					defer resp.Body.Close()
					assert.Equal(t, http.StatusOK, resp.StatusCode)
					_, err = io.ReadAll(resp.Body)
				}
				assert.Error(t, err)
				recs, logs := h.usage()
				require.Len(t, logs, 1)
				assert.Equal(t, want, logs[0].ResponseCode)
				if size > 128<<10 && name == "time limit" { // as on a stream
					require.Len(t, recs, 1)
					assert.Positive(t, recs[0].PromptTokens)
				}
			})
		}
	}
}

// A client that takes part of an answer and leaves, or waits until the time limit
// has passed, is charged, and the call is in the log, once: from the vendor's
// usage if the answer had arrived whole, as one below the limit always has, else
// for the prompt and the text that had arrived. Not a background response, which the native reconciler charges.
func TestLongAnswer_ClientLeaves(t *testing.T) {
	t.Parallel()
	chat, background := longAnswers()[0], longAnswers()[1]
	background.body = `{"model":"gpt-4o","input":"hi","background":true}`
	background.start = `{"background":true,` + background.start[1:]
	const whole, estimated, none = 1, 2, 3
	for name, tc := range map[string]struct {
		longAnswer
		size     int
		limit    int64
		pauses   bool          // the vendor, before the end
		waits    time.Duration // the client, longer than the time limit
		embedded bool          // Studio's gateway, which has no response hooks
		want     int
	}{
		"below the limit":           {chat, 100_000, 1 << 20, false, 0, false, whole},
		"below the limit, embedded": {chat, 100_000, 1 << 20, false, 0, true, whole},
		"below the limit, waits":    {chat, 16 << 20, 32 << 20, false, 10 * time.Second, false, whole},
		"over the limit":            {chat, 64 << 20, 1 << 20, false, 0, false, estimated},
		"over the limit, embedded":  {chat, 64 << 20, 1 << 20, false, 0, true, estimated},
		"over the limit, pauses":    {chat, 600_000, 128 << 10, true, 0, false, estimated},
		// The gateway reads a Responses answer whole, for the ids in it.
		"background": {background, 15 << 20, 1 << 20, false, 0, false, none},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := tc.longAnswer
			h := cutOffVendorOf(t, a.vendor).harness(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, a.start+strings.Repeat("a", tc.size))
				w.(http.Flusher).Flush()
				if tc.pauses {
					<-r.Context().Done()
				}
				_, _ = io.WriteString(w, a.end)
			}, false)
			h.proxy.config.MaxResponseBytes = tc.limit
			if tc.waits > 0 {
				h.proxy.config.LLMTimeout = tc.waits - time.Second
			}
			if !tc.embedded {
				h.proxy.AddResponseHook(scopedBodyHook{applies: false})
			}
			req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(h.port)+"/llm/rest/primary"+a.path, strings.NewReader(a.body))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+h.apiKey)
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			_, err = io.CopyN(io.Discard, resp.Body, 50_000)
			require.NoError(t, err)
			time.Sleep(tc.waits)
			require.NoError(t, resp.Body.Close())
			recs, logs := h.usage()
			require.Len(t, logs, 1)
			assert.Equal(t, http.StatusOK, logs[0].ResponseCode)
			assert.True(t, strings.HasPrefix(logs[0].ResponseBody, a.start[:15]), "what was sent")
			if tc.want == none {
				assert.Empty(t, recs)
				return
			}
			require.Len(t, recs, 1)
			if tc.want == whole {
				assert.Equal(t, []int{700, 500}, []int{recs[0].PromptTokens, recs[0].ResponseTokens})
				return
			}
			assert.Positive(t, recs[0].PromptTokens)
			assert.GreaterOrEqual(t, recs[0].ResponseTokens, 50_000/4, "the text it took")
			assert.LessOrEqual(t, recs[0].ResponseTokens, tc.size/4+10)
		})
	}
}

// Only a JSON answer waits until it is whole. A vendor that streams unasked, as
// Ollama does without a stream member, still streams, and so does audio.
func TestLongAnswer_OthersGoOutAsTheyArrive(t *testing.T) {
	t.Parallel()
	a := longAnswers()[0]
	for contentType, first := range map[string]string{
		"text/event-stream; charset=utf-8": "data: {\"model\":\"gpt-4o\",\"choices\":[]}\n\n",
		"application/x-ndjson":             "{\"model\":\"gpt-4o\",\"done\":false}\n",
		"audio/mpeg":                       "ID3",
	} {
		for _, embedded := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/embedded=%v", contentType, embedded), func(t *testing.T) {
				t.Parallel()
				got := make(chan struct{})
				h := cutOffVendorOf(t, a.vendor).harness(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", contentType)
					_, _ = io.WriteString(w, first+strings.Repeat("\n", 100_000)) // more than the buffers on the way
					w.(http.Flusher).Flush()
					select {
					case <-got:
					case <-r.Context().Done():
					case <-time.After(10 * time.Second):
						t.Error("the start did not reach the client")
					}
					_, _ = io.WriteString(w, first)
				}, false)
				if !embedded {
					h.proxy.AddResponseHook(scopedBodyHook{applies: false})
				}
				rl := newTestLimiter(t, true, nil) // whose header must not hold it either
				rl.set(h.primary.ID, rlRule("tpm", ratelimit.LimitTokens, 5000))
				h.proxy.SetRateLimiter(rl)
				req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(h.port)+"/llm/rest/primary"+a.path, strings.NewReader(a.body))
				require.NoError(t, err)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+h.apiKey)
				resp, err := http.DefaultClient.Do(req)
				require.NoError(t, err)
				defer resp.Body.Close()
				start := make([]byte, len(first))
				_, err = io.ReadFull(resp.Body, start)
				require.NoError(t, err)
				close(got)
				assert.Equal(t, first, string(start))
				rest, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				assert.True(t, strings.HasSuffix(string(rest), first))
				_, logs := h.usage()
				require.Len(t, logs, 1)
				assert.Equal(t, http.StatusOK, logs[0].ResponseCode)
			})
		}
	}
}

type answers func(*http.Request) (*http.Response, error)

func (f answers) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// failingWriter is a client's connection that breaks after some bytes, once
// until is over if it is set.
type failingWriter struct {
	http.ResponseWriter
	left  int
	until context.Context
}

func (w *failingWriter) Write(b []byte) (int, error) {
	n := min(len(b), w.left)
	w.left -= n
	if n < len(b) {
		if w.until != nil {
			<-w.until.Done()
		}
		return n, io.ErrClosedPipe
	}
	return n, nil
}

// sendTo sends a vendor's answer to client, whose write fails, through a gateway
// with the limit.
func (a longAnswer) sendTo(t *testing.T, client *failingWriter, waits bool, limit int, contentType, contentEncoding string, body io.Reader) *failoverHarness {
	t.Helper()
	h := a.harness(t, int64(limit), "", nil)
	ctx, cancel := context.WithTimeout(context.WithValue(analytics.WithHandler(context.Background(), h.recorder), http.ServerContextKey, &http.Server{}),
		map[bool]time.Duration{true: time.Second, false: time.Hour}[waits])
	defer cancel()
	if waits {
		client.until = ctx
	}
	c := newResponseCapture(ctx, client)
	c.limit = limit
	c.dialect = streamDialect(a.vendor)
	header := http.Header{"Content-Type": {contentType}}
	if contentEncoding != "" {
		header.Set("Content-Encoding", contentEncoding)
	}
	var read bodyReadError
	rp := &httputil.ReverseProxy{Director: func(*http.Request) {}, ModifyResponse: func(resp *http.Response) error { read.watch(resp); return nil },
		Transport: answers(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: header, Body: io.NopCloser(body)}, nil
		})}
	r := httptest.NewRequest(http.MethodPost, "/llm/rest/primary"+a.path, strings.NewReader(a.body)).WithContext(ctx)
	status := http.StatusOK
	assert.PanicsWithValue(t, http.ErrAbortHandler, func() {
		h.proxy.serveUpstream(rp, c, r, &read, h.primary, &models.App{ID: 1, UserID: 1}, []byte(a.body), &status)
	})
	return h
}

// ReverseProxy panics when the write to the client fails, which happens here for
// an answer over the limit. The call is recorded on the way out, and not at all
// if the client got nothing.
func TestServeUpstream_WriteFails(t *testing.T) {
	t.Parallel()
	a := longAnswers()[0]
	const size = 600_000
	for name, tc := range map[string]struct {
		takes int
		want  []int
	}{
		"at the end":   {len(a.start) + size + len(a.end) - 1, []int{700, 500}},
		"nothing sent": {0, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := a.sendTo(t, &failingWriter{ResponseWriter: httptest.NewRecorder(), left: tc.takes}, false, 128<<10, "application/json", "",
				iotest.DataErrReader(strings.NewReader(a.start+strings.Repeat("a", size)+a.end)))
			recs, logs := h.usage()
			if tc.want == nil {
				assert.Empty(t, recs)
				assert.Empty(t, logs)
				return
			}
			assertCharged(t, h, http.StatusOK)
		})
	}
}

// All of an answer just over the limit may have arrived before anything is sent.
// Then it is charged from its usage, also when the end of the body comes in a
// read of its own, which is not made once the client has left. One that lacks
// even the last brace is charged from the estimate.
func TestServeUpstream_JustOverTheLimit(t *testing.T) {
	t.Parallel()
	a := longAnswers()[0]
	const limit = 128 << 10
	for _, over := range []int{1, 100} {
		for _, waits := range []bool{false, true} {
			for _, end := range []string{"with it", "on its own", "missing"} {
				t.Run(fmt.Sprintf("%d/waits=%v/end %s", over, waits, end), func(t *testing.T) {
					t.Parallel()
					body := a.start + strings.Repeat("a", limit+over-len(a.start)-len(a.end)) + a.end
					var read io.Reader = strings.NewReader(body)
					switch end {
					case "with it":
						read = iotest.DataErrReader(read)
					case "missing":
						read = strings.NewReader(strings.Replace(body, "a", "aa", 1)[:len(body)])
					}
					h := a.sendTo(t, &failingWriter{ResponseWriter: httptest.NewRecorder(), left: 50_000}, waits, limit, "application/json", "", read)
					if end != "missing" {
						assertCharged(t, h, http.StatusOK)
						return
					}
					recs, _ := h.usage()
					require.Len(t, recs, 1)
					assert.NotEqual(t, 700, recs[0].PromptTokens)
					assert.Greater(t, recs[0].ResponseTokens, 500)
				})
			}
		}
	}
}

// What a client that leaves midway is charged is the text that had arrived, not
// what else is in the answer, and it is the same for one that takes no more
// until the time limit has passed. That is no vendor failure.
func TestServeUpstream_ChargesTheTextThatArrived(t *testing.T) {
	t.Parallel()
	const textSize, takes = 100_000, 400_000
	text, junk := strings.Repeat("word ", textSize/5), noise(2_000_000)
	all := longAnswers()
	chat, anthropic, google, ollama := all[0], all[2], all[3], all[4]
	embeddings := chat
	embeddings.path = "/v1/embeddings"
	lines := strings.Repeat(`{"model":"gpt-4o","message":{"role":"assistant","content":"`+strings.Repeat("word ", 20)+`"},"done":false}`+"\n", textSize/100)
	// Its closing events repeat the text.
	responses := strings.Repeat(`data: {"type":"response.output_text.delta","delta":"`+strings.Repeat("word ", 20)+`"}`+"\n\n", textSize/100) +
		`data: {"type":"response.output_text.done","text":"` + text + `"}` + "\n\n" +
		`data: {"type":"response.content_part.done","part":{"type":"output_text","text":"` + text + `"}}` + "\n\n"
	for name, tc := range map[string]struct {
		longAnswer
		contentType string
		limit       int
		body        string
		want        int // of text
	}{
		"logprobs": {chat, "application/json", 64 << 10, chat.start + text + `"},"logprobs":{"content":[` +
			strings.Repeat(`{"token":" word","logprob":-0.1,"bytes":[32,119],"top_logprobs":[{"token":" word","logprob":-0.1}]},`, 20_000) + junk, textSize},
		"a tool argument called data": {anthropic, "application/json", 64 << 10,
			`{"model":"gpt-4o","content":[{"type":"tool_use","id":"t","name":"f","input":{"data":"` + text + `"}},{"type":"x","data":"` + junk, textSize},
		"an image":               {google, "application/json", 64 << 10, google.start + text + `"},{"inlineData":{"mimeType":"image/png","data":"` + junk, textSize},
		"embeddings":             {embeddings, "application/json", 64 << 10, `{"object":"list","model":"gpt-4o","data":[{"object":"embedding","embedding":"` + junk, 0},
		"ndjson":                 {ollama, "application/x-ndjson", 50 << 20, lines + `{"images":["` + junk, textSize},
		"responses, streamed":    {all[1], "text/event-stream", 50 << 20, responses + `data: {"x":"` + junk, textSize},
		"ndjson, over the limit": {ollama, "application/x-ndjson", 64 << 10, lines + `{"images":["` + junk, textSize},
	} {
		for _, encoding := range []string{"", "gzip"} {
			if tc.unreadable("br") && encoding != "" {
				continue // the transport decodes it
			}
			for _, waits := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/waits=%v", name, encoding, waits), func(t *testing.T) {
					t.Parallel()
					h := tc.sendTo(t, &failingWriter{ResponseWriter: httptest.NewRecorder(), left: takes}, waits, tc.limit, tc.contentType, encoding, iotest.DataErrReader(bytes.NewReader(compressed(t, encoding, []byte(tc.body)))))
					recs, logs := h.usage()
					require.Len(t, logs, 1)
					assert.Equal(t, http.StatusOK, logs[0].ResponseCode)
					require.Len(t, recs, 1)
					assert.Positive(t, recs[0].PromptTokens)
					// A stream's text is estimated. Of a JSON answer only the size of
					// its text is known, which counts as that much of "text".
					want := estimateTokens(text[:tc.want])
					if isJSON(tc.contentType) {
						want = tc.want * estimateTokens("text") / len("text")
					}
					assert.InDelta(t, want, recs[0].ResponseTokens, 25)
				})
			}
		}
	}
}

func TestTextCounter(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]int{
		`{"id":"abc","choices":[{"message":{"role":"assistant","content":"12345","refusal":null}}]}`: 5,
		`{"content":"1\"3\n5\\"`: 6,
		`{"content":"12`:         2,
		`{"content" : "12", "x":"content", "y":{"content":"3"}}`:                                                       3,
		`{"content":[{"thinking":"12","signature":"zzz"},{"text":"34"}]}`:                                              4,
		`{"tool_calls":[{"function":{"name":"zz","arguments":"123"}}]}`:                                                3,
		`{"input":{"data":"12","l":[{"tools":"3"}]},"data":"zzz"}`:                                                     4 + 2 + 1 + 5 + 1,
		`{"tools":[{"name":"zz","parameters":{"text":"zz","input":{"type":"zz"}}}],"text":"1"}`:                        1,
		`{"text":{"format":{"schema":{"text":"zz"}}},"reasoning_details":[{"text":"zz"}],"reasoning":"1"}`:             1,
		`{"candidates":[{"logprobsResult":{"chosenCandidates":[{"token":"zz"}]},"content":{"parts":[{"text":"1"}]}}]}`: 1,
		`[{"generated_text":"12"},{"generation":"3","completion":"4"},{"results":[{"outputText":"5"}]}]`:               5,
		`{"reasoning_content_and_more":"zz"}` + "\n" + `{"response":"12"}`:                                             2,
	} {
		for _, read := range []int{1, 7, len(in)} {
			var c textCounter
			for b := []byte(in); len(b) > 0; b = b[min(read, len(b)):] {
				c.read(b[:min(read, len(b))])
			}
			assert.Equal(t, want, c.n, "%s in reads of %d", in, read)
		}
	}
}
