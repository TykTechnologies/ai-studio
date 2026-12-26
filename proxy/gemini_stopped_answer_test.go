package proxy

import (
	"io"
	"net/http"
	"strconv"
	"testing"

	"cloud.google.com/go/ai/generativelanguage/apiv1beta/generativelanguagepb"
	"cloud.google.com/go/aiplatform/apiv1beta1/aiplatformpb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	vc "github.com/TykTechnologies/midsommar/v2/pkg/testinfra/vendorconformance"
)

// A Gemini or Vertex answer that max tokens or a safety stop cut short says so
// on /ai/ and /v1, streamed and buffered, with the text and the usage that
// came. The Google AI client asks for enums as numbers, which the two vendors
// assign differently, but a name counts too. A reason that is not known stays
// a stop.
func TestGeminiStoppedAnswer_FinishReason(t *testing.T) {
	t.Parallel()
	const model = "gemini-2.5-flash"
	const chat = `"messages":[{"role":"user","content":"hi"}]}`
	routes := []struct{ name, path, body string }{
		{"ai", "/ai/primary/v1/chat/completions", `{"model":"` + model + `",` + chat},
		{"ai stream", "/ai/primary/v1/chat/completions", `{"model":"` + model + `","stream":true,` + chat},
		{"v1", "/v1/chat/completions", `{"model":"primary/` + model + `",` + chat},
		{"v1 stream", "/v1/chat/completions", `{"model":"primary/` + model + `","stream":true,` + chat},
	}
	type reasons map[string]map[string]string // OpenAI's reason: what the vendor sends, by its name
	for vendor, byReason := range map[models.Vendor]reasons{
		models.GOOGLEAI: {
			"length": {"MAX_TOKENS": "2", "MAX_TOKENS name": `"MAX_TOKENS"`},
			"content_filter": {"SAFETY": "3", "BLOCKLIST": "7", "PROHIBITED_CONTENT": "8", "SPII": "9", "IMAGE_SAFETY": "11", "IMAGE_PROHIBITED_CONTENT": "14",
				"LANGUAGE": "6", "IMAGE_RECITATION": "17",
				"SAFETY name": `"SAFETY"`, "SPII name": `"SPII"`},
			"stop": {"STOP": "1", "OTHER": "5", "added later": "99", "added later, name": `"ADDED_LATER"`},
		},
		models.VERTEX: {
			"length": {"MAX_TOKENS": "2"},
			"content_filter": {"SAFETY": "3", "BLOCKLIST": "6", "PROHIBITED_CONTENT": "7", "SPII": "8", "MODEL_ARMOR": "10", "BLOCKLIST name": `"BLOCKLIST"`,
				"IMAGE_SAFETY name": `"IMAGE_SAFETY"`, "IMAGE_PROHIBITED_CONTENT name": `"IMAGE_PROHIBITED_CONTENT"`, "IMAGE_RECITATION name": `"IMAGE_RECITATION"`},
			"stop": {"STOP": "1", "OTHER": "5", "MALFORMED_FUNCTION_CALL": "9", "added later": "99"},
		},
	} {
		for want, sent := range byReason {
			for name, finish := range sent {
				t.Run(string(vendor)+"/"+name, func(t *testing.T) {
					t.Parallel()
					serve := func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, `[{"candidates":[{"content":{"role":"model","parts":[{"text":"hel"}]}}]},`+"\r\n"+
							`{"candidates":[{"content":{"role":"model","parts":[{"text":"lo"}]},"finishReason":`+finish+`}],`+
							`"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":3,"totalTokenCount":10}}]`)
					}
					h := newFailoverHarness(t, serve, serveOpenAIText("never"), func(primary, _ *models.LLM) {
						primary.Vendor, primary.DefaultModel = vendor, model
						primary.Failover = models.LLMFailover{}
						if vendor == models.VERTEX {
							primary.APIKey = vertexTestToken
							primary.APIEndpoint += vertexEndpointSuffix
						}
					})
					for i, route := range routes {
						resp, body := h.post(route.path, route.body)
						require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", route.name, body)
						assert.Contains(t, string(body), `"finish_reason":"`+want+`"`, route.name)
						assert.NotContains(t, string(body), `"error"`, route.name)
						stream := i%2 == 1
						if stream {
							text, _ := streamedText(t, body)
							assert.Equal(t, "hello", text, route.name)
						} else {
							assert.Contains(t, string(body), `"content":"hello"`, route.name)
						}
						usage := usageOf(t, body, stream)
						assert.Equal(t, []int{7, 3}, []int{usage.PromptTokens, usage.CompletionTokens}, route.name)
					}
				})
			}
		}
	}
}

// An answer stopped for recitation is an error, streamed and buffered.
func TestGeminiStoppedAnswer_RecitationIsAnError(t *testing.T) {
	t.Parallel()
	const model = "gemini-2.5-flash"
	for _, vendor := range []models.Vendor{models.GOOGLEAI, models.VERTEX} {
		for _, finish := range []string{"4", `"RECITATION"`} {
			t.Run(string(vendor)+"/"+finish, func(t *testing.T) {
				t.Parallel()
				h := newFailoverHarness(t, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `[{"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]},"finishReason":`+finish+`}]}]`)
				}, serveOpenAIText("never"), func(primary, _ *models.LLM) {
					primary.Vendor, primary.DefaultModel = vendor, model
					primary.Failover = models.LLMFailover{}
					if vendor == models.VERTEX {
						primary.APIKey = vertexTestToken
						primary.APIEndpoint += vertexEndpointSuffix
					}
				})
				for _, stream := range []string{"", `"stream":true,`} {
					resp, body := h.post("/ai/primary/v1/chat/completions", `{"model":"`+model+`",`+stream+`"messages":[{"role":"user","content":"hi"}]}`)
					assertNotComplete(t, resp.StatusCode, string(body))
				}
			})
		}
	}
}

// The safety stops are the reasons expected here, by name and by number, and
// every number is the one in the vendor's SDK, where the SDK has the reason.
func TestGeminiSafetyStops_MatchTheSDKs(t *testing.T) {
	t.Parallel()
	for vendor, tc := range map[models.Vendor]struct {
		sdk  map[string]int32
		want map[string]bool
	}{
		models.GOOGLEAI: {generativelanguagepb.Candidate_FinishReason_value, map[string]bool{
			"SAFETY": true, "3": true, "BLOCKLIST": true, "7": true, "PROHIBITED_CONTENT": true, "8": true, "SPII": true, "9": true,
			"IMAGE_SAFETY": true, "11": true, "IMAGE_PROHIBITED_CONTENT": true, "14": true,
			"LANGUAGE": true, "6": true, "IMAGE_RECITATION": true, "17": true,
		}},
		models.VERTEX: {aiplatformpb.Candidate_FinishReason_value, map[string]bool{
			"SAFETY": true, "3": true, "BLOCKLIST": true, "6": true, "PROHIBITED_CONTENT": true, "7": true, "SPII": true, "8": true,
			"MODEL_ARMOR": true, "10": true, "IMAGE_SAFETY": true, "IMAGE_PROHIBITED_CONTENT": true, "IMAGE_RECITATION": true,
		}},
	} {
		stops := geminiSafetyStops(vendor)
		assert.Equal(t, tc.want, stops, vendor)
		for name, number := range tc.sdk {
			assert.Equal(t, stops[name], stops[strconv.Itoa(int(number))], "%s: %s is %d in the SDK", vendor, name, number)
		}
	}
	assert.Nil(t, geminiSafetyStops(models.OPENAI))
}

// The conformance suite compares a vendor's own answer with the gateway's, so
// its normalizer has to read the vendor's finish reasons as /ai/ and /v1 do.
func TestFinishReasons_MatchTheConformanceNormalizer(t *testing.T) {
	t.Parallel()
	for _, vendor := range []models.Vendor{models.GOOGLEAI, models.VERTEX} {
		for reason := range geminiSafetyStops(vendor) {
			if _, err := strconv.Atoi(reason); err == nil {
				continue // the suite asks for names
			}
			env, err := vc.Normalize(vc.FormatGeminiGenerate, []byte(`{"candidates":[{"finishReason":"`+reason+`"}]}`))
			require.NoError(t, err)
			assert.Equal(t, "content_filter", env.FinishReason, "%s: %s", vendor, reason)
		}
	}
	for _, reason := range []string{"end_turn", "stop_sequence", "max_tokens", "model_context_window_exceeded", "tool_use", "refusal"} {
		env, err := vc.Normalize(vc.FormatAnthropicMessage, []byte(`{"stop_reason":"`+reason+`"}`))
		require.NoError(t, err)
		assert.Equal(t, convertFinishReason(reason), env.FinishReason, reason)
	}
}
