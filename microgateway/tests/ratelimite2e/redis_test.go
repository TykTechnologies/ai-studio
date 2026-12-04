package ratelimite2e

import (
	"encoding/json"
	"net/http"
	"strings"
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
				res, err := send(e.baseURL, pathLLM, chat(pathLLM, "hi", false), appToken)
				if err != nil {
					other.Add(1)
					t.Logf("request failed: %v", err)
					return
				}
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
		// An hour's window, and no burst across a bucket boundary (see
		// clearOfBucketEdge).
		r := rule("shared-rpm", "requests", 20, "app_id")
		r.WindowSeconds = 3600
		rules := []*pb.RateLimitRule{r}
		a := startEdge(t, up, edgeOptions{rules: rules, settings: redisSettings(t, url)})
		b := startEdge(t, up, edgeOptions{rules: rules, settings: redisSettings(t, url)})
		for run := 0; run < runs; run++ {
			redisURL(t) // flushed: a fresh window each run
			clearOfBucketEdge(r.WindowSeconds, 10*time.Second)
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
		select {
		case <-up.gone:
		case <-time.After(5 * time.Second):
			t.Fatal("the upstream request was not cancelled")
		}
		var res result
		require.Eventually(t, func() bool { res = a.post(pathLLM, chat(pathLLM, "hi", false)); return res.status == http.StatusOK },
			2*time.Second, 20*time.Millisecond, "a slot freed on edge b is free on edge a: %d %s", res.status, res.body)
		leave[0]()
		leave[2]()
	})
	t.Run("tokens", func(t *testing.T) {
		// Each answer is 10 tokens; a limit of 100 admits 10. An hour's
		// window, so a run never straddles a bucket boundary in practice.
		r := rule("shared-tph", "tokens", 100, "app_id")
		r.WindowSeconds = 3600
		rules := []*pb.RateLimitRule{r}
		a := startEdge(t, up, edgeOptions{rules: rules, settings: redisSettings(t, url)})
		b := startEdge(t, up, edgeOptions{rules: rules, settings: redisSettings(t, url)})

		// One by one, alternating the edges, each response's tokens counted
		// in Redis before the next request: exactly 10 admitted in total.
		redisURL(t)
		clearOfBucketEdge(r.WindowSeconds, 30*time.Second)
		admitted, refused := 0, 0
		for i := 0; i < 14; i++ {
			e := []*edge{a, b}[i%2]
			res := e.post(pathLLM, chat(pathLLM, "hi", false))
			switch res.status {
			case http.StatusOK:
				admitted++
				total := 0
				require.Eventually(t, func() bool { total = redisWindowTotal(t); return total == 10*admitted }, 5*time.Second, 100*time.Millisecond,
					"the tokens of response %d were not counted in Redis", admitted)
				require.Equal(t, 10*admitted, total)
			case http.StatusTooManyRequests:
				refused++
				assert.Equal(t, "0", res.header.Get("X-RateLimit-Remaining"))
				assert.NotEmpty(t, res.header.Get("Retry-After"))
				assert.Contains(t, res.body, "shared-tph")
			default:
				t.Fatalf("unexpected %d: %s", res.status, res.body)
			}
		}
		require.Equal(t, 10, admitted, "edges a and b share the token count")
		require.Equal(t, 4, refused)

		// At once: the overshoot, recorded as the documented tolerance.
		worst := 0
		for run := 0; run < runs; run++ {
			redisURL(t)
			clearOfBucketEdge(r.WindowSeconds, 10*time.Second)
			admitted, _ := burst(t, []*edge{a, b}, 15)
			require.GreaterOrEqual(t, admitted, 10, "run %d", run)
			worst = max(worst, admitted)
			// Tokens are counted after the response is sent, so wait for
			// all of them before the next run's flush, or a late count
			// lands in that run's fresh window.
			require.Eventually(t, func() bool { return redisWindowTotal(t) == 10*admitted }, 5*time.Second, 50*time.Millisecond,
				"run %d: the tokens of the %d admitted responses were not counted in Redis", run, admitted)
		}
		t.Logf("tokens rule, limit 100 (10 per request), 30 concurrent requests over two edges: at most %d admitted in %d runs (exactly 10 one by one)", worst, runs)
	})
}

// clearOfBucketEdge waits for the next window bucket when less than need is
// left in the current one. A burst across a bucket boundary is counted over
// both buckets, and the sliding window rounds the previous bucket's weighted
// count down, which can admit one request more than the limit.
func clearOfBucketEdge(windowSeconds int32, need time.Duration) {
	w := time.Duration(windowSeconds) * time.Second
	now := time.Now()
	if left := w - time.Duration(now.UnixNano()%int64(w)); left < need {
		time.Sleep(left + 100*time.Millisecond)
	}
}

// redisWindowTotal is the sum of the window counters in Redis.
func redisWindowTotal(t *testing.T) int {
	t.Helper()
	total := 0
	keys := redisKeysMatching(t, "rl:w:*")
	for i, v := range redisValues(t, keys) {
		var c struct {
			Count int `json:"c"`
		}
		require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(v)), &c), "%s: %s", keys[i], v)
		total += c.Count
	}
	return total
}
