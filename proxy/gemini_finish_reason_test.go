package proxy

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// Google's SDKs ask for enums as numbers, so on /ai and /v1 a Gemini answer
// ends with "finishReason":1. The call is a complete one: logged with the
// vendor's status and in the context ledger. A stream without a finish reason,
// or with the unspecified one (0), was cut off.
func TestGeminiFinishReasonNumber_TranslatedRoutes(t *testing.T) {
	const model = "gemini-2.5-flash"
	const chat = `"messages":[{"role":"user","content":"hi"}]}`
	routes := []struct{ name, path, body string }{
		{"ai", "/ai/primary/v1/chat/completions", `{"model":"` + model + `",` + chat},
		{"ai stream", "/ai/primary/v1/chat/completions", `{"model":"` + model + `","stream":true,` + chat},
		{"v1", "/v1/chat/completions", `{"model":"primary/` + model + `",` + chat},
		{"v1 stream", "/v1/chat/completions", `{"model":"primary/` + model + `","stream":true,` + chat},
	}
	for _, vendor := range []models.Vendor{models.GOOGLEAI, models.VERTEX} {
		for _, tc := range []struct {
			name, finish string
			ended        bool
		}{
			{"stop", `,"finishReason":1`, true},
			{"max tokens", `,"finishReason":2`, true},
			{"unspecified", `,"finishReason":0`, false},
			{"cut", ``, false},
		} {
			for _, route := range routes {
				t.Run(string(vendor)+"/"+tc.name+"/"+route.name, func(t *testing.T) {
					serve := func(w http.ResponseWriter, r *http.Request) {
						assert.Contains(t, r.URL.Query().Get("$alt"), "enum-encoding=int")
						chunk0 := `{"candidates":[{"content":{"role":"model","parts":[{"text":"hel"}]}}]}`
						chunk1 := `{"candidates":[{"content":{"role":"model","parts":[{"text":"lo"}]}` + tc.finish + `}],` + cachedGeminiUsage + `}`
						w.Header().Set("Content-Type", "application/json")
						if strings.Contains(r.URL.Path, ":streamGenerateContent") {
							chunk1 = "[" + chunk0 + ",\r\n" + chunk1 + "]"
						}
						_, _ = w.Write([]byte(chunk1))
					}
					h := newFailoverHarness(t, serve, serveOpenAIText("never"), func(primary, _ *models.LLM) {
						primary.Vendor, primary.DefaultModel = vendor, model
						primary.Failover = models.LLMFailover{}
						if vendor == models.VERTEX {
							primary.APIKey = vertexTestToken
							primary.APIEndpoint += vertexEndpointSuffix
						}
					})
					rows := ledgerRows(t, h)
					h.post(route.path, route.body, ledgerSession...)
					entries := rows()
					log := waitForLogs(t, h, 1)[0]
					if !tc.ended {
						assert.Equal(t, http.StatusBadGateway, log.ResponseCode)
						assert.Empty(t, entries)
						return
					}
					assert.Equal(t, http.StatusOK, log.ResponseCode)
					require.Len(t, entries, 1)
					assert.Equal(t, []int64{cachedGeminiUncached, cachedGeminiRead, 0, cachedGeminiOutput}, ledgerTokens(entries[0].Call))
					assert.Equal(t, "hello", ledgerText(entries[0], true))
					noLedgerHopsLeft(t)
				})
			}
		}
	}
}
