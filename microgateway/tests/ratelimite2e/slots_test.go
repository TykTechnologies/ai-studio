package ratelimite2e

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// forbiddenFlagger is a guardrail provider that flags "FORBIDDEN". A
// registered provider runs in either edition (script filters run in the
// Enterprise edition only), so the filter block is tested in both.
type forbiddenFlagger struct{}

func (forbiddenFlagger) Capabilities() guardrails.Capabilities { return guardrails.Capabilities{} }

func (forbiddenFlagger) Classify(_ context.Context, in guardrails.Input) (guardrails.Verdict, error) {
	v := guardrails.Verdict{}
	for _, s := range in.Segments {
		if strings.Contains(s.Text, "FORBIDDEN") {
			v.Flagged = true
			v.Findings = append(v.Findings, guardrails.Finding{Detector: "forbidden", Score: 1, SegmentIndex: s.Index})
		}
	}
	return v, nil
}

var registerForbidden sync.Once

// forbiddenGuardrail is a request filter that blocks "FORBIDDEN".
func forbiddenGuardrail() *pb.FilterConfig {
	registerForbidden.Do(func() {
		guardrails.RegisterSpec(guardrails.Spec{Name: "e2e_forbidden", DisplayName: "forbidden", OpenDetectors: true})
		guardrails.RegisterFactory("e2e_forbidden", func(guardrails.Config) (guardrails.Provider, error) { return forbiddenFlagger{}, nil })
	})
	return &pb.FilterConfig{Id: 1, Name: "forbidden", IsActive: true, Kind: "guardrail",
		Config: `{"provider":"e2e_forbidden","detectors":[{"name":"forbidden"}],"on_detect":"block"}`}
}

// concurrentAtLimit asserts a request is refused while the concurrent rule
// is at its limit.
func concurrentAtLimit(t *testing.T, e *edge) {
	t.Helper()
	res := e.post(pathLLM, chat(pathLLM, "not cached", false))
	require.Equal(t, http.StatusTooManyRequests, res.status, "the slot is taken: %s", res.body)
	assert.Contains(t, res.body, "conc")
}

// slotFree asserts the concurrent rule's slot is free right away: a request
// is admitted within a moment.
func slotFree(t *testing.T, e *edge) {
	t.Helper()
	var last result
	require.Eventually(t, func() bool {
		last = e.post(pathLLM, chat(pathLLM, "probe", false))
		return last.status == http.StatusOK
	}, 2*time.Second, 20*time.Millisecond, "the slot was not given back: %d %s", last.status, last.body)
}

// AC3: a request the LLM Cache plugin answers (a post_auth plugin, which
// runs before the limiter) never takes a concurrent slot: with the
// concurrent rule at its limit a cache hit is still served, and once the
// request holding the slot ends the slot is free (the hit took none).
func TestConcurrentSlot_CacheHitTakesNoSlot(t *testing.T) {
	cache := buildCommunityPlugin(t, "llm-cache", "")
	up := newUpstream(t)
	e := startEdge(t, up, edgeOptions{
		rules: []*pb.RateLimitRule{rule("conc", "concurrent", 1, "app_id")},
		plugins: []edgePlugin{{name: "llm-cache", bin: cache, hooks: []string{"post_auth", "on_response"},
			config: map[string]any{"enabled": true, "ttl_seconds": 600}}},
	})
	const cached = "what is the cached answer"
	var first result
	require.Eventually(t, func() bool { // the plugin loads on the first request
		first = e.post(pathLLM, chat(pathLLM, cached, false))
		return first.status == http.StatusOK
	}, 30*time.Second, 200*time.Millisecond)
	var hit result
	require.Eventually(t, func() bool { // the cache stores after the response
		hit = e.post(pathLLM, chat(pathLLM, cached, false))
		return hit.header.Get("X-Cache-Status") == "HIT"
	}, 10*time.Second, 100*time.Millisecond, "never a cache hit: %v", hit.header)
	calls := up.calls.Load()

	release := e.openHeld(up, pathLLMStream, true)
	concurrentAtLimit(t, e)
	hit = e.post(pathLLM, chat(pathLLM, cached, false))
	require.Equal(t, http.StatusOK, hit.status, "a cache hit is served at the limit: %s", hit.body)
	assert.Equal(t, "HIT", hit.header.Get("X-Cache-Status"))
	assert.Empty(t, hit.header.Get("X-RateLimit-Limit"), "the limiter never saw the hit")
	assert.Equal(t, calls+1, up.calls.Load(), "only the held request reached the upstream")
	concurrentAtLimit(t, e)

	release()
	slotFree(t, e)
}

// AC3: a request a filter blocks gives its slot back at once.
func TestConcurrentSlot_FreedAfterAFilterBlock(t *testing.T) {
	up := newUpstream(t)
	e := startEdge(t, up, edgeOptions{
		rules:   []*pb.RateLimitRule{rule("conc", "concurrent", 1, "app_id")},
		filters: []*pb.FilterConfig{forbiddenGuardrail()},
	})
	for i := 0; i < 3; i++ {
		res := e.post(pathLLM, chat(pathLLM, "FORBIDDEN words", false))
		require.NotEqual(t, http.StatusOK, res.status, "the filter blocks: %s", res.body)
		require.NotEqual(t, http.StatusTooManyRequests, res.status, "request %d: a blocked request kept its slot: %s", i+1, res.body)
	}
	assert.Zero(t, up.calls.Load(), "blocked before the upstream")
	release := e.openHeld(up, pathLLMStream, true)
	concurrentAtLimit(t, e)
	release()
	slotFree(t, e)
}

// AC3: a client that leaves gives its slot back at once, on /llm/ and
// through the loopback endpoints (/ai/, /v1), streamed and buffered. The
// upstream sees the request cancelled.
func TestConcurrentSlot_FreedWhenTheClientLeaves(t *testing.T) {
	up := newUpstream(t)
	e := startEdge(t, up, edgeOptions{rules: []*pb.RateLimitRule{rule("conc", "concurrent", 1, "app_id")}})
	for _, tc := range []struct {
		name, path string
		stream     bool
	}{
		{"llm stream", pathLLMStream, true},
		{"llm buffered", pathLLM, false},
		{"ai stream", pathAI, true},
		{"ai buffered", pathAI, false},
		{"v1 stream", pathV1, true},
		{"v1 buffered", pathV1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			leave := e.openHeld(up, tc.path, tc.stream)
			concurrentAtLimit(t, e)
			start := time.Now()
			leave()
			select {
			case <-up.gone:
			case <-time.After(5 * time.Second):
				t.Fatal("the upstream request was not cancelled")
			}
			slotFree(t, e)
			t.Logf("slot free %v after the client left", time.Since(start))
		})
	}
}
