package ratelimite2e

import (
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// redisSettings are storage settings naming url, as the hub sends them.
func redisSettings(t *testing.T, url string) *pb.RateLimitSettings {
	enc, err := services.NewCryptoService(encryptionKey).Encrypt(url)
	require.NoError(t, err)
	return &pb.RateLimitSettings{Backend: "redis", RedisUrlEncrypted: enc, FailOpen: false}
}

// burst sends n requests to each edge at once and returns how many were
// admitted and refused; anything else fails the test.
func burst(t *testing.T, edges []*edge, n int) (admitted, refused int) {
	t.Helper()
	var ok, no, other atomic.Int32
	var wg sync.WaitGroup
	for _, e := range edges {
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(e *edge) {
				defer wg.Done()
				res := postTo(t, e.baseURL, pathLLM, chat(pathLLM, "hi", false), appToken)
				switch res.status {
				case http.StatusOK:
					ok.Add(1)
				case http.StatusTooManyRequests:
					no.Add(1)
				default:
					other.Add(1)
					t.Logf("unexpected %d: %s", res.status, res.body)
				}
			}(e)
		}
	}
	wg.Wait()
	require.Zero(t, other.Load())
	return int(ok.Load()), int(no.Load())
}

// AC5: two edges counting in one Redis share their limits. Requests and
// concurrent rules are counted atomically (the plugin's Lua scripts), so N
// are admitted in total, exactly, however the load splits between the
// edges. Token rules are checked before the request and counted after the
// response, so requests in flight together may pass a token limit: the
// overshoot is at most the requests in flight, as with the plugin.
func TestTwoEdgesShareOneRedis(t *testing.T) {
	url := redisURL(t)
	up := newUpstream(t)
	const runs = 20
	t.Run("requests", func(t *testing.T) {
		rules := []*pb.RateLimitRule{rule("shared-rpm", "requests", 20, "app_id")}
		a := startEdge(t, up, edgeOptions{rules: rules, settings: redisSettings(t, url)})
		b := startEdge(t, up, edgeOptions{rules: rules, settings: redisSettings(t, url)})
		for run := 0; run < runs; run++ {
			redisURL(t) // flushed: a fresh window each run
			admitted, refused := burst(t, []*edge{a, b}, 30)
			require.Equal(t, 20, admitted, "run %d: refused %d", run, refused)
		}
		t.Logf("requests rule, limit 20, 60 concurrent requests over two edges: exactly 20 admitted in each of %d runs", runs)
	})
	t.Run("concurrent", func(t *testing.T) {
		rules := []*pb.RateLimitRule{rule("shared-conc", "concurrent", 3, "app_id")}
		a := startEdge(t, up, edgeOptions{rules: rules, settings: redisSettings(t, url)})
		b := startEdge(t, up, edgeOptions{rules: rules, settings: redisSettings(t, url)})
		redisURL(t)
		var leave []func()
		leave = append(leave, a.openHeld(up, pathLLMStream, true), b.openHeld(up, pathLLMStream, true), a.openHeld(up, pathLLMStream, true))
		for _, e := range []*edge{a, b} {
			res := e.post(pathLLM, chat(pathLLM, "hi", false))
			assert.Equal(t, http.StatusTooManyRequests, res.status, "the three slots are shared: %s", res.body)
		}
		leave[1]()
		<-up.gone
		var res result
		require.Eventually(t, func() bool { res = a.post(pathLLM, chat(pathLLM, "hi", false)); return res.status == http.StatusOK },
			2*time.Second, 20*time.Millisecond, "a slot freed on edge b is free on edge a: %d %s", res.status, res.body)
		leave[0]()
		leave[2]()
	})
	t.Run("tokens", func(t *testing.T) {
		// Each answer is 10 tokens; a limit of 100 admits 10 one by one.
		rules := []*pb.RateLimitRule{rule("shared-tpm", "tokens", 100, "app_id")}
		a := startEdge(t, up, edgeOptions{rules: rules, settings: redisSettings(t, url)})
		b := startEdge(t, up, edgeOptions{rules: rules, settings: redisSettings(t, url)})
		worst := 0
		for run := 0; run < runs; run++ {
			redisURL(t)
			admitted, _ := burst(t, []*edge{a, b}, 15)
			require.GreaterOrEqual(t, admitted, 10, "run %d", run)
			require.LessOrEqual(t, admitted, 30, "run %d: at most the requests in flight", run)
			worst = max(worst, admitted)
		}
		t.Logf("tokens rule, limit 100 (10 per request), 30 concurrent requests over two edges: at most %d admitted in %d runs (exact when sent one by one)", worst, runs)
	})
}
