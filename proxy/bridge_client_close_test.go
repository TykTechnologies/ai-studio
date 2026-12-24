package proxy

import (
	"fmt"
	"net/http"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// The bridge builds a vendor client for every attempt. Requests to Google AI
// and Vertex, served, streamed or refused by the vendor, leave no goroutines
// behind (they left 4 each, and a gRPC connection). Not parallel: it counts
// the goroutines of the whole process.
func TestBridgeLeavesNoClientsBehind(t *testing.T) {
	const requests = 40
	refuse := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":400,"message":"no","status":"INVALID_ARGUMENT"}}`))
	}
	for _, vendor := range []models.Vendor{models.GOOGLEAI, models.VERTEX} {
		for _, tc := range []struct {
			name   string
			serve  http.HandlerFunc
			stream bool
			ok     bool
		}{
			{"served", serveGeminiUsage(false), false, true},
			{"streamed", serveGeminiUsage(false), true, true},
			{"refused", refuse, false, false},
		} {
			t.Run(string(vendor)+"/"+tc.name, func(t *testing.T) {
				h := newFailoverHarness(t, tc.serve, serveOpenAIText("never"), func(primary, _ *models.LLM) {
					primary.Vendor = vendor
					primary.Failover = models.LLMFailover{}
					primary.DefaultModel = "gemini-2.5-flash"
					if vendor == models.VERTEX {
						primary.APIKey = vertexTestToken
						primary.APIEndpoint += vertexEndpointSuffix
					}
				})
				run := func(n int) {
					for i := 0; i < n; i++ {
						resp, body := h.post("/ai/primary/v1/chat/completions",
							fmt.Sprintf(`{"model":"gemini-2.5-flash","stream":%v,"messages":[{"role":"user","content":"hi"}]}`, tc.stream))
						require.Equal(t, tc.ok, resp.StatusCode == http.StatusOK, "%d: %s", resp.StatusCode, body)
						if tc.ok && tc.stream {
							require.Contains(t, string(body), "[DONE]")
						}
					}
				}
				run(3)
				before := runtime.NumGoroutine()
				run(requests)
				assert.Eventually(t, func() bool { return runtime.NumGoroutine() < before+requests }, 10*time.Second, 20*time.Millisecond,
					"each request leaves goroutines behind")
			})
		}
	}
}
