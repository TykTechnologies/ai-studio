package ratelimite2e

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// AC1: an edge with no plugins enforces a requests rule synced from the
// hub: the requests within the limit reach the upstream, the next is
// refused with 429 and never reaches it, and the window moving on admits
// requests again. The rule has the shortest window (10 s), so a request
// soon after the next bucket starts is admitted.
func TestNoPluginEdge_RequestsRuleRefusesThenAdmitsInTheNextWindow(t *testing.T) {
	requireFull(t, "waiting for the next window takes up to 15 s")
	up := newUpstream(t)
	r := rule("rpm", "requests", 3, "app_id")
	r.WindowSeconds = 10
	e := startEdge(t, up, edgeOptions{rules: []*pb.RateLimitRule{r}})
	var plugins int64
	require.NoError(t, e.db.Model(&mgwdb.Plugin{}).Count(&plugins).Error)
	require.Zero(t, plugins, "no plugin installed")

	// Start right after a bucket boundary, so the first four requests fall
	// in one bucket.
	waitForBucketStart(10)
	for i := 1; i <= 3; i++ {
		res := e.post(pathLLM, chat(pathLLM, "hi", false))
		require.Equal(t, http.StatusOK, res.status, "request %d: %s", i, res.body)
		assert.Equal(t, fmt.Sprint(3-i), res.header.Get("X-RateLimit-Remaining"))
	}
	res := e.post(pathLLM, chat(pathLLM, "hi", false))
	require.Equal(t, http.StatusTooManyRequests, res.status, res.body)
	assert.Equal(t, "3", res.header.Get("X-RateLimit-Limit"))
	assert.Equal(t, "0", res.header.Get("X-RateLimit-Remaining"))
	assert.NotEmpty(t, res.header.Get("Retry-After"))
	assert.Contains(t, res.body, "Rate limit exceeded: rpm")
	assert.EqualValues(t, 3, up.calls.Load(), "the refused request never reaches the upstream")

	// The next bucket. The refused request was counted too, as the plugin
	// counted it: the previous bucket holds 4, which weigh
	// floor(4*(10-elapsed)/10), below the limit once 2.5 s have passed.
	waitForBucketStart(10)
	time.Sleep(3500 * time.Millisecond)
	res = e.post(pathLLM, chat(pathLLM, "hi", false))
	require.Equal(t, http.StatusOK, res.status, "admitted again in the next window: %s", res.body)
	assert.EqualValues(t, 4, up.calls.Load())
	assert.Empty(t, up.sawRateLimitHeaders(), "the upstream never gets the rate limit headers")
}

// waitForBucketStart sleeps until the next multiple of window seconds.
func waitForBucketStart(window int64) {
	now := time.Now()
	next := time.Unix((now.Unix()/window+1)*window, 0).Add(50 * time.Millisecond)
	time.Sleep(time.Until(next))
}

// AC8: a refusal shows in the edge's proxy log (analytics) with the rule's
// name, in aistudio_policy_blocks_total with block_type rate_limit and the
// rule's name, and in agent tracing as a rate_limit block gateway event.
func TestRefusalIsLoggedMeteredAndTraced(t *testing.T) {
	up := newUpstream(t)
	hub := &pulseHub{}
	e := startEdge(t, up, edgeOptions{rules: []*pb.RateLimitRule{rule("per-app-burst", "requests", 1, "app_id")}, trace: hub})

	require.Equal(t, http.StatusOK, e.post(pathLLM, chat(pathLLM, "first", false)).status)
	res := e.post(pathLLM, chat(pathLLM, "second", false))
	require.Equal(t, http.StatusTooManyRequests, res.status, res.body)

	var ev mgwdb.AnalyticsEvent
	require.Eventually(t, func() bool {
		return e.db.Where("status_code = ?", http.StatusTooManyRequests).First(&ev).Error == nil
	}, 10*time.Second, 50*time.Millisecond, "no proxy log row for the refusal")
	assert.Contains(t, ev.ResponseBody+ev.ErrorMessage, "per-app-burst", "the row names the rule")
	assert.EqualValues(t, appID, ev.AppID)
	t.Logf("proxy log: status %d endpoint %s error %q body %q", ev.StatusCode, ev.Endpoint, ev.ErrorMessage, ev.ResponseBody)

	resp, err := http.Get(e.baseURL + "/metrics")
	require.NoError(t, err)
	metrics, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var line string
	for _, l := range strings.Split(string(metrics), "\n") {
		if strings.HasPrefix(l, "aistudio_policy_blocks_total") && strings.Contains(l, `block_type="rate_limit"`) {
			line = l
		}
	}
	require.NotEmpty(t, line, "no rate_limit policy block metric")
	assert.Contains(t, line, `rule_name="per-app-burst"`)
	t.Logf("metric: %s", line)

	var block *agenttrace.GatewayEvent
	require.Eventually(t, func() bool {
		for _, ev := range hub.all() {
			for i, g := range ev.GatewayEvents {
				if g.Type == agenttrace.GatewayEventRateLimit {
					block = &ev.GatewayEvents[i]
					return true
				}
			}
		}
		return false
	}, 10*time.Second, 50*time.Millisecond, "no rate_limit gateway event reached the hub")
	assert.Equal(t, agenttrace.OutcomeBlock, block.Outcome)
	assert.Equal(t, "per-app-burst", block.Name)
}
