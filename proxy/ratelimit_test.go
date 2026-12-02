package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
)

// testLimiter is the Microgateway's limiter as the proxy sees it: rules per
// LLM over a ratelimit.Limiter, recording the requests it was asked about.
type testLimiter struct {
	lim   *ratelimit.Limiter
	store ratelimit.Store
	mu    sync.Mutex
	rules map[uint][]ratelimit.Rule
	seen  []ratelimitCall
}

type ratelimitCall struct {
	llm string
	req ratelimit.Request
}

func newTestLimiter(t *testing.T, failOpen bool, store ratelimit.Store) *testLimiter {
	if store == nil {
		ms := ratelimit.NewMemoryStore()
		t.Cleanup(func() { _ = ms.Close() })
		store = ms
	}
	return &testLimiter{lim: ratelimit.New(store, failOpen), store: store, rules: map[uint][]ratelimit.Rule{}}
}

func (l *testLimiter) Evaluate(ctx context.Context, llm *models.LLM, req ratelimit.Request) *ratelimit.Result {
	l.mu.Lock()
	l.seen = append(l.seen, ratelimitCall{llm: llm.Name, req: req})
	rules := l.rules[llm.ID]
	l.mu.Unlock()
	return l.lim.Evaluate(ctx, rules, req)
}

func (l *testLimiter) set(llmID uint, rules ...ratelimit.Rule) {
	l.mu.Lock()
	l.rules[llmID] = rules
	l.mu.Unlock()
}

func (l *testLimiter) calls() []ratelimitCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]ratelimitCall(nil), l.seen...)
}

// slotsInUse is the concurrent counter of a global rule.
func (l *testLimiter) slotsInUse(t *testing.T, group string) int {
	t.Helper()
	key := "rl:c:" + group + ":global:_"
	n, ok, err := l.store.IncrementIfBelow(context.Background(), key, 1<<30, time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	_, err = l.store.DecrementCounter(context.Background(), key, time.Minute)
	require.NoError(t, err)
	return n
}

func rlRule(name string, typ ratelimit.LimitType, limit int) ratelimit.Rule {
	return ratelimit.Rule{
		Name: name, Enabled: true, LimitType: typ, LimitValue: limit, WindowSeconds: 60,
		Dimensions: []string{ratelimit.DimGlobal}, CounterGroup: "group-" + name,
	}
}

func assertLimitHeaders(t *testing.T, h http.Header, limit, remaining string) {
	t.Helper()
	assert.Equal(t, limit, h.Get("X-RateLimit-Limit"))
	assert.Equal(t, remaining, h.Get("X-RateLimit-Remaining"))
	reset, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64)
	require.NoError(t, err, "X-RateLimit-Reset %q", h.Get("X-RateLimit-Reset"))
	assert.InDelta(t, time.Now().Add(time.Minute).Unix(), reset, 5)
}

// A request over a requests limit gets 429 with Retry-After and the
// X-RateLimit-* headers on /llm/ directly and through every endpoint that
// loops back to it; through the loopback, in an OpenAI envelope with code
// rate_limit_exceeded. The refused request never reaches the vendor. The
// primary has no waterfall: a 429 is a default failover trigger.
func TestRateLimit_RefusedOnEveryEndpoint(t *testing.T) {
	t.Parallel()
	endpoints := []struct {
		name, path, body string
		loopback         bool
		headers          []string
	}{
		{"llm rest", "/llm/rest/primary/v1/chat/completions", failoverChatBody, false, nil},
		{"llm stream", "/llm/stream/primary/v1/chat/completions", failoverStreamBody, false, nil},
		{"llm call", "/llm/call/primary/v1/chat/completions", failoverChatBody, false, nil},
		{"ai", "/ai/primary/v1/chat/completions", failoverChatBody, true, nil},
		{"ai stream", "/ai/primary/v1/chat/completions", failoverStreamBody, true, nil},
		{"unified v1", "/v1/chat/completions", `{"model":"primary/gpt-4o","messages":[{"role":"user","content":"hi"}]}`, true, nil},
	}
	for _, ep := range endpoints {
		t.Run(ep.name, func(t *testing.T) {
			t.Parallel()
			h := newFailoverHarness(t, serveOpenAIText("answer"), serveOpenAIText("never"), noFailover)
			rl := newTestLimiter(t, true, nil)
			rl.set(h.primary.ID, rlRule("rpm", ratelimit.LimitRequests, 1))
			h.proxy.SetRateLimiter(rl)

			resp, body := h.post(ep.path, ep.body, ep.headers...)
			require.Equal(t, http.StatusOK, resp.StatusCode, "first request: %s", body)
			assertLimitHeaders(t, resp.Header, "1", "0")

			resp, body = h.post(ep.path, ep.body, ep.headers...)
			require.Equal(t, http.StatusTooManyRequests, resp.StatusCode, "body: %s", body)
			assertLimitHeaders(t, resp.Header, "1", "0")
			assert.Equal(t, "60", resp.Header.Get("Retry-After"))
			if ep.loopback {
				apiErr := decodeOAIError(t, body)
				assert.Equal(t, "Rate limit exceeded: rpm", apiErr.Message)
				assert.Equal(t, "rate_limit_exceeded", apiErr.Code)
				assert.Equal(t, "rate_limit_error", apiErr.Type)
			} else {
				var out ErrorResponse
				require.NoError(t, json.Unmarshal(body, &out), "body: %s", body)
				assert.Equal(t, http.StatusTooManyRequests, out.Status)
				assert.Equal(t, "Rate limit exceeded: rpm", out.Message)
			}
			assert.Len(t, h.primaryVendor.calls(), 1, "the refused request never reaches the vendor")
		})
	}
}

// The Bedrock bridges: /ai/, unified /v1 and /anthropic/ (which serves only
// Bedrock LLMs), buffered and streamed.
func TestRateLimit_RefusedThroughTheBedrockBridges(t *testing.T) {
	for _, b := range bedrockBridges {
		t.Run(b.name, func(t *testing.T) {
			h, _ := converseHarness(t, false)
			rl := newTestLimiter(t, true, nil)
			rl.set(h.primary.ID, rlRule("rpm", ratelimit.LimitRequests, 1))
			h.proxy.SetRateLimiter(rl)

			resp, body := b.post(h)
			require.Equal(t, http.StatusOK, resp.StatusCode, "first request: %s", body)
			assertLimitHeaders(t, resp.Header, "1", "0")
			resp, body = b.post(h)
			require.Equal(t, http.StatusTooManyRequests, resp.StatusCode, "body: %s", body)
			assertLimitHeaders(t, resp.Header, "1", "0")
			assert.Equal(t, "60", resp.Header.Get("Retry-After"))
			assert.Contains(t, string(body), "Rate limit exceeded: rpm")
			if !b.anthropic {
				assert.Equal(t, "rate_limit_exceeded", decodeOAIError(t, body).Code)
			}
		})
	}
}

// Through a Model Router the rules of the LLM the router picked apply.
func TestRateLimit_RefusedThroughARouter(t *testing.T) {
	t.Parallel()
	h := newRouterHarness(t, routerHarnessOpts{grantRouter: true})
	rl := newTestLimiter(t, true, nil)
	rl.set(h.big.ID, rlRule("rpm", ratelimit.LimitRequests, 1))
	h.proxy.SetRateLimiter(rl)

	resp, body := h.do(http.MethodPost, "/v1/chat/completions", chatBody("smart/big", false))
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
	resp, body = h.do(http.MethodPost, "/v1/chat/completions", chatBody("smart/big", false))
	require.Equal(t, http.StatusTooManyRequests, resp.StatusCode, "body: %s", body)
	assert.Equal(t, "rate_limit_exceeded", decodeOAIError(t, body).Code)
	assert.Equal(t, "60", resp.Header.Get("Retry-After"))
	assert.Equal(t, "0", resp.Header.Get("X-RateLimit-Remaining"))
	// The router's other route has no rules
	resp, body = h.do(http.MethodPost, "/v1/chat/completions", chatBody("smart/fast", false))
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
}

// Allowed responses carry the headers, buffered and streamed, directly and
// through /ai/. They replace a vendor header of the same name, leave the
// vendor's other rate limit headers alone, and never go to the vendor.
func TestRateLimit_HeadersOnAllowedResponses(t *testing.T) {
	t.Parallel()
	vendor := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "999")
		w.Header().Set("X-Ratelimit-Limit-Requests", "10000")
		serveOpenAIText("answer")(w, r)
	}
	for _, tc := range []struct{ name, path, body string }{
		{"llm rest", "/llm/rest/primary/v1/chat/completions", failoverChatBody},
		{"llm stream", "/llm/stream/primary/v1/chat/completions", failoverStreamBody},
		{"ai", "/ai/primary/v1/chat/completions", failoverChatBody},
		{"ai stream", "/ai/primary/v1/chat/completions", failoverStreamBody},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newFailoverHarness(t, vendor, serveOpenAIText("never"), noFailover)
			rl := newTestLimiter(t, true, nil)
			rl.set(h.primary.ID, rlRule("rpm", ratelimit.LimitRequests, 5), rlRule("wide", ratelimit.LimitRequests, 100))
			h.proxy.SetRateLimiter(rl)

			for i := 1; i <= 2; i++ {
				resp, body := h.post(tc.path, tc.body)
				require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
				assertLimitHeaders(t, resp.Header, "5", strconv.Itoa(5-i))
				assert.Len(t, resp.Header.Values("X-RateLimit-Limit"), 1, "the vendor's same-name header is replaced")
				if !strings.HasPrefix(tc.path, "/ai/") {
					assert.Equal(t, "10000", resp.Header.Get("X-Ratelimit-Limit-Requests"), "other vendor headers pass")
				}
			}
			for _, call := range h.primaryVendor.calls() {
				for k := range call.Headers {
					assert.False(t, strings.HasPrefix(strings.ToLower(k), "x-ratelimit"), "the vendor got %s", k)
				}
			}
		})
	}
}

// fail_open: a storage error lets the request through with
// X-RateLimit-Error; without it, 503.
func TestRateLimit_StorageErrorFollowsFailOpen(t *testing.T) {
	t.Parallel()
	for _, failOpen := range []bool{true, false} {
		t.Run(fmt.Sprintf("fail_open=%v", failOpen), func(t *testing.T) {
			t.Parallel()
			h := newFailoverHarness(t, serveOpenAIText("answer"), serveOpenAIText("never"), noFailover)
			rl := newTestLimiter(t, failOpen, failingStore{})
			rl.set(h.primary.ID, rlRule("rpm", ratelimit.LimitRequests, 5))
			h.proxy.SetRateLimiter(rl)

			for _, path := range []string{"/llm/rest/primary/v1/chat/completions", "/ai/primary/v1/chat/completions"} {
				resp, body := h.post(path, failoverChatBody)
				if failOpen {
					require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", path, body)
					assert.Equal(t, "storage_unavailable", resp.Header.Get("X-RateLimit-Error"), path)
					continue
				}
				require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, "%s: %s", path, body)
				if strings.HasPrefix(path, "/ai/") {
					apiErr := decodeOAIError(t, body)
					assert.Equal(t, "rate limiter storage unavailable", apiErr.Message)
					assert.Equal(t, "api_error", apiErr.Type)
				} else {
					assert.JSONEq(t, ratelimit.StorageUnavailableBody, string(body))
				}
			}
		})
	}
}

type failingStore struct{}

var errStoreDown = errors.New("store down")

func (failingStore) EvalSlidingWindow(context.Context, string, string, int, int64, int, time.Duration) (int, error) {
	return 0, errStoreDown
}
func (failingStore) IncrementIfBelow(context.Context, string, int, time.Duration) (int, bool, error) {
	return 0, false, errStoreDown
}
func (failingStore) DecrementCounter(context.Context, string, time.Duration) (int, error) {
	return 0, errStoreDown
}
func (failingStore) Close() error { return nil }

// A concurrent slot is free as soon as the request ends, however it ends.
func TestRateLimit_ConcurrentSlotReleasedOnEveryExit(t *testing.T) {
	t.Parallel()
	blockRequests := func(h *failoverHarness) {
		guard := forbiddenResponseGuardrail()
		guard.ResponseFilter = false
		require.NoError(t, h.db.Model(h.primary).Association("Filters").Replace([]*models.Filter{guard}))
		require.NoError(t, h.proxy.loadResources())
	}
	const forbidden = `{"model":"gpt-4o","messages":[{"role":"user","content":"FORBIDDEN"}]}`
	const forbiddenStream = `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"FORBIDDEN"}]}`
	cases := []struct {
		name   string
		serve  http.HandlerFunc
		setup  func(h *failoverHarness)
		path   string
		body   string
		status int
	}{
		{"completed buffered", serveOpenAIText("answer"), nil, "/llm/rest/primary/v1/chat/completions", failoverChatBody, http.StatusOK},
		{"completed streamed", serveOpenAIText("answer"), nil, "/llm/stream/primary/v1/chat/completions", failoverStreamBody, http.StatusOK},
		{"completed via ai", serveOpenAIText("answer"), nil, "/ai/primary/v1/chat/completions", failoverStreamBody, http.StatusOK},
		{"filter block", serveOpenAIText("never"), blockRequests, "/llm/rest/primary/v1/chat/completions", forbidden, http.StatusBadRequest},
		{"filter block streamed", serveOpenAIText("never"), blockRequests, "/llm/stream/primary/v1/chat/completions", forbiddenStream, http.StatusBadRequest},
		{"upstream error", serveStatus(http.StatusInternalServerError), nil, "/llm/rest/primary/v1/chat/completions", failoverChatBody, http.StatusInternalServerError},
		{"upstream error streamed", serveStatus(http.StatusInternalServerError), nil, "/llm/stream/primary/v1/chat/completions", failoverStreamBody, http.StatusInternalServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newFailoverHarness(t, tc.serve, serveOpenAIText("never"), noFailover)
			if tc.setup != nil {
				tc.setup(h)
			}
			rl := newTestLimiter(t, true, nil)
			rl.set(h.primary.ID, rlRule("conc", ratelimit.LimitConcurrent, 1))
			h.proxy.SetRateLimiter(rl)

			for i := 0; i < 3; i++ { // a leaked slot would refuse the second
				resp, body := h.post(tc.path, tc.body)
				require.Equal(t, tc.status, resp.StatusCode, "request %d: %s", i+1, body)
				require.Eventually(t, func() bool { return rl.slotsInUse(t, "group-conc") == 0 },
					5*time.Second, 10*time.Millisecond, "the slot was not given back")
			}
			if tc.setup != nil {
				assert.Empty(t, h.primaryVendor.calls(), "blocked before the vendor")
			}
		})
	}
}

// A client that goes away mid-stream gives its slot back.
func TestRateLimit_ConcurrentSlotReleasedOnClientDisconnect(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	vendor := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", openAIChunk("partial", nil))
		w.(http.Flusher).Flush()
		select { // hold the stream open until the client is gone
		case <-r.Context().Done():
		case <-release:
		}
	}
	h := newFailoverHarness(t, vendor, serveOpenAIText("never"), noFailover)
	t.Cleanup(func() { close(release) })
	rl := newTestLimiter(t, true, nil)
	rl.set(h.primary.ID, rlRule("conc", ratelimit.LimitConcurrent, 1))
	h.proxy.SetRateLimiter(rl)

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"http://127.0.0.1:"+strconv.Itoa(h.port)+"/llm/stream/primary/v1/chat/completions", strings.NewReader(failoverStreamBody))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+h.apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	buf := make([]byte, 16)
	_, err = io.ReadAtLeast(resp.Body, buf, 1) // the stream started
	require.NoError(t, err)
	assert.Equal(t, 1, rl.slotsInUse(t, "group-conc"), "the stream holds the slot")

	cancel()
	_ = resp.Body.Close()
	require.Eventually(t, func() bool { return rl.slotsInUse(t, "group-conc") == 0 },
		5*time.Second, 10*time.Millisecond, "the slot was not given back after the client left")
}

// A request that fails over is checked once per attempt, on each LLM's inner
// hop, as the Rate Limiter plugin counted it.
func TestRateLimit_FailoverCountsOncePerAttempt(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveStatus(http.StatusServiceUnavailable), serveOpenAIText("fallback"), nil)
	rl := newTestLimiter(t, true, nil)
	rpm := rlRule("rpm", ratelimit.LimitRequests, 10)
	rl.set(h.primary.ID, rpm)
	fallbackRule := rpm
	fallbackRule.CounterGroup = "group-fallback"
	rl.set(h.fallback.ID, fallbackRule)
	h.proxy.SetRateLimiter(rl)

	resp, body := h.post("/ai/primary/v1/chat/completions", failoverChatBody)
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
	var llms []string
	for _, c := range rl.calls() {
		llms = append(llms, c.llm)
	}
	assert.Equal(t, []string{"Primary", "Fallback"}, llms, "one check per attempt")
	// The client sees the attempt that answered
	assertLimitHeaders(t, resp.Header, "10", "9")
}

// A request with no App (none on the context) has no app or user id: rules
// on those dimensions are skipped, nothing panics.
func TestRateLimitRequest_NoApp(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/llm/rest/x/v1/chat/completions", nil)
	r.Header.Set("Authorization", "Bearer k")
	got := rateLimitRequest(r, nil)
	assert.Zero(t, got.AppID)
	assert.Zero(t, got.UserID)
	assert.Equal(t, "Bearer k", got.Authorization)
}

// A RateLimiter other than ratelimit.Limiter may refuse without naming the
// rule: the 429 still goes out, direct and on the loopback hop.
func TestRespondRateLimited_WithoutARule(t *testing.T) {
	res := &ratelimit.Result{Decision: ratelimit.Refuse, Headers: map[string]string{"Retry-After": "30"}}
	direct := httptest.NewRecorder()
	respondRateLimited(direct, httptest.NewRequest(http.MethodPost, "/llm/rest/x", nil), res)
	assert.Equal(t, http.StatusTooManyRequests, direct.Code)
	assert.Equal(t, "30", direct.Header().Get("Retry-After"))
	assert.Contains(t, direct.Body.String(), "Rate limit exceeded")

	loop := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/llm/call/x", nil)
	req.Header.Set(hdrInternalHop, "token")
	respondRateLimited(loop, req, res)
	assert.Equal(t, http.StatusTooManyRequests, loop.Code)
	assert.Equal(t, "Rate limit exceeded", decodeOAIError(t, loop.Body.Bytes()).Message)
}

// The model dimension gets the model the allowed-models check passed. A
// model the LLM does not allow is refused before the limiter, so it never
// makes a counter.
func TestRateLimit_RequestIdentity(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("answer"), serveOpenAIText("never"), func(primary, fallback *models.LLM) {
		noFailover(primary, fallback)
		primary.AllowedModels = []string{"^gpt-4o$"}
	})
	rl := newTestLimiter(t, true, nil)
	h.proxy.SetRateLimiter(rl)

	resp, body := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
	calls := rl.calls()
	require.Len(t, calls, 1)
	got := calls[0].req
	assert.Equal(t, h.app.ID, got.AppID)
	assert.Equal(t, h.app.UserID, got.UserID, "user_id is the App owner")
	assert.Equal(t, "Bearer "+h.apiKey, got.Authorization, "hashed by the limiter for api_key")
	assert.Equal(t, "primary", got.LLMSlug)
	assert.Equal(t, "gpt-4o", got.Model)

	resp, body = h.post("/llm/rest/primary/v1/chat/completions",
		`{"model":"made-up-model-123","messages":[{"role":"user","content":"hi"}]}`)
	require.Equal(t, http.StatusForbidden, resp.StatusCode, "body: %s", body)
	assert.Len(t, rl.calls(), 1, "an unknown model is refused before it is counted")
}

// A native create (an OpenAI batch) is checked beside its budget check.
func TestRateLimit_NativeCreate(t *testing.T) {
	t.Parallel()
	h := newBatchesHarness(t)
	rl := newTestLimiter(t, true, nil)
	rl.set(h.primary.ID, rlRule("rpm", ratelimit.LimitRequests, 1))
	h.proxy.SetRateLimiter(rl)

	resp, out := h.uploadFile(h.keyC, chatLine("r1", "gpt-4o", "hello"))
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", out)
	file := decodeObj(t, out)["id"].(string)
	create := `{"input_file_id":"` + file + `","endpoint":"/v1/chat/completions","completion_window":"24h"}`

	resp, out = h.do(h.keyC, http.MethodPost, "/llm/call/primary/v1/batches", create)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", out)
	assertLimitHeaders(t, resp.Header, "1", "0")
	resp, out = h.do(h.keyC, http.MethodPost, "/llm/call/primary/v1/batches", create)
	require.Equal(t, http.StatusTooManyRequests, resp.StatusCode, "%s", out)
	assert.Equal(t, "60", resp.Header.Get("Retry-After"))
	assert.Len(t, h.api.callsTo(http.MethodPost, "/v1/batches"), 1, "the refused create never reaches the vendor")
	require.Len(t, rl.calls(), 2, "only the creates are checked, not the upload")
	assert.Empty(t, rl.calls()[0].req.Model, "a native call names no validated model")
}
