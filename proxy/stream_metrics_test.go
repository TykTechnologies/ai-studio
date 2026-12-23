package proxy

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
)

// histogram is one series of a scraped histogram: its sum and count, and
// the label set it was found under.
type histogram struct {
	sum    float64
	count  int
	labels string
}

// scrapeHistogram finds name's series whose labels hold every one of with.
func scrapeHistogram(t *testing.T, body, name string, with ...string) (histogram, bool) {
	t.Helper()
	var h histogram
	found := false
	for _, line := range strings.Split(body, "\n") {
		var isSum bool
		switch {
		case strings.HasPrefix(line, name+"_sum{"):
			isSum = true
		case strings.HasPrefix(line, name+"_count{"):
		default:
			continue
		}
		match := true
		for _, w := range with {
			if !strings.Contains(line, w) {
				match = false
			}
		}
		if !match {
			continue
		}
		found = true
		v := line[strings.LastIndex(line, " ")+1:]
		if isSum {
			f, err := strconv.ParseFloat(v, 64)
			require.NoError(t, err)
			h.sum += f
			h.labels = line[len(name+"_sum"):strings.LastIndex(line, " ")]
		} else {
			n, err := strconv.Atoi(v)
			require.NoError(t, err)
			h.count += n
		}
	}
	return h, found
}

const (
	metricTTFT          = "gen_ai_server_time_to_first_token_seconds"
	metricFirstAnswer   = "aistudio_llm_time_to_first_answer_token_seconds"
	metricFirstChunk    = "gen_ai_client_inference_time_to_first_chunk_seconds"
	metricInferenceTime = "gen_ai_client_inference_duration_seconds"
)

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

// The OTel landmarks (TAS-135 LP5): a vendor that opens with message_start at
// once and sends its first text 800 ms later reads that time on the
// corrected time to first token, and the same on the first answer token and
// the provider's first chunk; the provider's duration is recorded too. Every
// series carries the required gen_ai.* attributes. Not parallel:
// metrics.Init resets the process-wide registry.
func TestLandmarkMetrics_MockVendor(t *testing.T) {
	metrics.Init()
	clock := &callClock{}
	h := newFailoverHarness(t, clock.vendor(slowAnthropic(800*time.Millisecond)), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.ANTHROPIC
		primary.Failover = models.LLMFailover{}
		primary.DefaultModel = "lp5-mock-model"
	})
	resp, body := clock.call(func() (*http.Response, []byte) {
		return h.post("/llm/stream/primary/v1/messages", anthropicStreamReq)
	})
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))

	scraped := scrapePrometheusMetrics(t)
	attrs := []string{`gen_ai_operation_name="chat"`, `gen_ai_provider_name="anthropic"`, `gen_ai_request_model="`}
	for _, name := range []string{metricTTFT, metricFirstAnswer, metricFirstChunk} {
		got, ok := scrapeHistogram(t, scraped, name, `gen_ai_provider_name="anthropic"`)
		require.True(t, ok, "%s missing", name)
		assert.Equal(t, 1, got.count, name)
		assertBetween(t, clock.vendorTook(t, 2), seconds(got.sum), clock.whole(), name)
		for _, a := range attrs {
			assert.Contains(t, got.labels, a, name)
		}
	}
	got, ok := scrapeHistogram(t, scraped, metricInferenceTime, `gen_ai_provider_name="anthropic"`)
	require.True(t, ok, "provider duration missing")
	assert.Equal(t, 1, got.count)
	assert.GreaterOrEqual(t, got.sum, 0.8)
	assert.NotContains(t, got.labels, "error_type")
}

// A non-streaming request records the provider's duration but no first
// token, first answer or first chunk.
func TestLandmarkMetrics_NonStreaming(t *testing.T) {
	metrics.Init()
	h := newFailoverHarness(t, serveOpenAIText("hello"), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Failover = models.LLMFailover{}
	})
	resp, body := h.post("/llm/rest/primary/v1/chat/completions", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))

	scraped := scrapePrometheusMetrics(t)
	for _, name := range []string{metricTTFT, metricFirstAnswer, metricFirstChunk} {
		_, ok := scrapeHistogram(t, scraped, name)
		assert.False(t, ok, "%s recorded for a non-streaming request", name)
	}
	got, ok := scrapeHistogram(t, scraped, metricInferenceTime, `gen_ai_provider_name="openai"`)
	require.True(t, ok, "provider duration missing")
	assert.Equal(t, 1, got.count)
}

// On the /ai/ bridge the caller's first token is recorded once, by the outer
// hop that writes the translated stream; the inner hop records the
// provider's first chunk.
func TestLandmarkMetrics_BridgeRecordsCallerOnce(t *testing.T) {
	metrics.Init()
	clock := &callClock{}
	serve := clock.vendor(pacedSSE("text/event-stream",
		"data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"\"}}]}\n\n",
		300*time.Millisecond,
		"data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hello\"}}]}\n\n",
		"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n",
		"data: [DONE]\n\n"))
	h := newFailoverHarness(t, serve, serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Failover = models.LLMFailover{}
	})
	resp, body := clock.call(func() (*http.Response, []byte) {
		return h.post("/ai/primary/v1/chat/completions", openAIStreamReq)
	})
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))

	scraped := scrapePrometheusMetrics(t)
	for _, name := range []string{metricTTFT, metricFirstAnswer, metricFirstChunk} {
		got, ok := scrapeHistogram(t, scraped, name, `gen_ai_provider_name="openai"`)
		require.True(t, ok, "%s missing", name)
		assert.Equal(t, 1, got.count, name)
		assertBetween(t, clock.vendorTook(t, 1), seconds(got.sum), clock.whole(), name)
		assert.Contains(t, got.labels, `gen_ai_request_model="gpt-4o"`, name)
	}
}
