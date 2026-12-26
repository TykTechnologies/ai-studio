package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// The usage of a long prompt that Gemini answered partly from its cache, as
// Google AI and Vertex report it: promptTokenCount includes the cached tokens.
const (
	cachedGeminiUsage = `"usageMetadata":{"promptTokenCount":8572,"cachedContentTokenCount":8142,"candidatesTokenCount":12,"thoughtsTokenCount":30,"totalTokenCount":8614}`

	cachedGeminiUncached, cachedGeminiRead, cachedGeminiOutput = 8572 - 8142, 8142, 12 + 30
	cachedGeminiTotal                                          = 8614
)

func serveCachedGeminiUsage(w http.ResponseWriter, r *http.Request) {
	finish := `"STOP"`
	if strings.Contains(r.URL.Query().Get("$alt"), "enum-encoding=int") {
		finish = "1"
	}
	chunk0 := `{"candidates":[{"content":{"role":"model","parts":[{"text":"o"}]}}],"modelVersion":"gemini-2.5-flash"}`
	chunk1 := `{"candidates":[{"content":{"role":"model","parts":[{"text":"k"}]},"finishReason":` + finish + `}],` + cachedGeminiUsage + `,"modelVersion":"gemini-2.5-flash"}`
	switch {
	case strings.Contains(r.URL.Path, ":streamGenerateContent") && r.URL.Query().Get("alt") == "sse":
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: " + chunk0 + "\r\n\r\ndata: " + chunk1 + "\r\n\r\n"))
	case strings.Contains(r.URL.Path, ":streamGenerateContent"):
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[" + chunk0 + ",\r\n" + chunk1 + "]"))
	default:
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(chunk1))
	}
}

// Cached prompt tokens are recorded apart from the prompt and counted once,
// for Vertex as for Google AI, on every route, buffered and streamed. The
// record adds up to the vendor's own total. Without a cache price the cached
// tokens cost the input price, as a prompt without a cache would.
func TestGeminiCachedTokens_RecordedOnce(t *testing.T) {
	const model, cpit, cpt, cacheRead = "gemini-2.5-flash", 0.30e-6, 2.50e-6, 0.03e-6
	const nativeBody = `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	const chat = `"messages":[{"role":"user","content":"hi"}]}`
	for _, vendor := range []models.Vendor{models.GOOGLEAI, models.VERTEX} {
		native := "/v1beta/models/" + model
		if vendor == models.VERTEX {
			native = vertexEndpointSuffix + "/publishers/google/models/" + model
		}
		for _, price := range []struct {
			name            string
			cacheRead, want float64
		}{
			{"cache price", cacheRead, cachedGeminiUncached*cpit + cachedGeminiRead*cacheRead + cachedGeminiOutput*cpt},
			{"no cache price", 0, (cachedGeminiUncached+cachedGeminiRead)*cpit + cachedGeminiOutput*cpt},
		} {
			t.Run(string(vendor)+"/"+price.name, func(t *testing.T) {
				t.Parallel()
				h := newFailoverHarness(t, serveCachedGeminiUsage, serveOpenAIText("never"), func(primary, _ *models.LLM) {
					primary.Vendor = vendor
					primary.DefaultModel = model
					primary.Failover = models.LLMFailover{}
					if vendor == models.VERTEX {
						primary.APIKey = vertexTestToken
						primary.APIEndpoint += vertexEndpointSuffix
					}
				})
				require.NoError(t, h.db.Create(&models.ModelPrice{ModelName: model, Vendor: string(vendor),
					CPIT: cpit, CPT: cpt, CacheReadPT: price.cacheRead, Currency: "USD"}).Error)

				for i, route := range []struct{ name, path, body string }{
					{"native", "/llm/rest/primary" + native + ":generateContent", nativeBody},
					{"native sse", "/llm/stream/primary" + native + ":streamGenerateContent?alt=sse", nativeBody},
					{"native json array", "/llm/stream/primary" + native + ":streamGenerateContent", nativeBody},
					{"ai", "/ai/primary/v1/chat/completions", `{"model":"` + model + `",` + chat},
					{"ai stream", "/ai/primary/v1/chat/completions", `{"model":"` + model + `","stream":true,` + chat},
					{"v1", "/v1/chat/completions", `{"model":"primary/` + model + `",` + chat},
					{"v1 stream", "/v1/chat/completions", `{"model":"primary/` + model + `","stream":true,` + chat},
				} {
					resp, body := h.post(route.path, route.body)
					require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", route.name, body)
					require.Eventually(t, func() bool { return len(h.chatRecords()) == i+1 }, 5*time.Second, 10*time.Millisecond, route.name)
					rec := h.chatRecords()[i]
					assert.Equal(t, cachedGeminiUncached, rec.PromptTokens, "%s: uncached prompt tokens", route.name)
					assert.Equal(t, cachedGeminiRead, rec.CacheReadPromptTokens, "%s: cached prompt tokens", route.name)
					assert.Equal(t, cachedGeminiOutput, rec.ResponseTokens, "%s: response tokens", route.name)
					assert.Equal(t, cachedGeminiTotal, rec.TotalTokens, "%s: the vendor's total", route.name)
					assert.InDelta(t, price.want*10000, rec.Cost, 1e-9, "%s: cost", route.name)
				}
			})
		}
	}
}

// A partner model on Vertex (Claude over rawPredict) reports its cache reads
// beside input_tokens, in a usage the Gemini parser does not read. Nothing is
// subtracted from such an answer.
func TestVertexPartnerModel_NothingSubtracted(t *testing.T) {
	t.Parallel()
	db, recorder := setupParallelTest(t)
	const path = "/llm/rest/x/v1/projects/p/locations/l/publishers/anthropic/models/claude-sonnet-4-5"
	r := httptest.NewRequest(http.MethodPost, path+":rawPredict", nil)
	r = r.WithContext(analytics.WithHandler(r.Context(), recorder))
	llm, app := &models.LLM{ID: 7, Name: "x", Vendor: models.VERTEX}, &models.App{ID: 3, UserID: 1}
	AnalyzeResponse(services.NewService(db), llm, app, http.StatusOK,
		[]byte(`{"id":"msg","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":20,"output_tokens":5,"cache_read_input_tokens":8142}}`), nil, r)

	var rec models.LLMChatRecord
	require.Eventually(t, func() bool { return db.Where("llm_id = ?", 7).First(&rec).Error == nil }, 5*time.Second, 10*time.Millisecond)
	assert.Zero(t, rec.PromptTokens)
	assert.Zero(t, rec.CacheReadPromptTokens)
	assert.Zero(t, rec.TotalTokens)
}
