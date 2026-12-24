package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// Every answer is logged, on any path and in any format. It is charged for the
// token usage it reports, and has no chat record when it reports none.
func TestAnswer_LoggedAndChargedOnAnyPath(t *testing.T) {
	metrics.Init()
	const (
		html  = "<html>bad gateway</html>"
		audio = "ID3\x04\x00\x00\x00\x00\x00\x00\xff\xfb\x90"
		none  = -1
	)
	for _, tc := range []struct {
		name, path, contentType, body string
		status                        int
		prompt, completion            int // none: no chat record
		logged                        string
	}{
		{"completions", "/v1/completions", "application/json", `{"model":"gpt-4o","choices":[{"text":"hi"}],"usage":{"prompt_tokens":11,"completion_tokens":3}}`, 200, 11, 3, ""},
		{"completions, cached", "/v1/completions", "application/json", `{"model":"gpt-4o","usage":{"prompt_tokens":11,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":4}}}`, 200, 7, 3, ""},
		{"cut between characters", "/v1/new/things", "text/plain", strings.Repeat("é", maxBodySize), 200, none, 0, strings.Repeat("é", maxBodySize/2)},
		{"image with usage", "/v1/images/generations", "application/json", `{"data":[{"b64_json":"AAAA"}],"usage":{"input_tokens":11,"output_tokens":300,"input_tokens_details":{"text_tokens":11}}}`, 200, 11, 300, ""},
		{"image without usage", "/v1/images/generations", "application/json", `{"data":[{"url":"https://example.com/a.png"}]}`, 200, none, 0, ""},
		{"speech", "/v1/audio/speech", "audio/mpeg", audio, 200, none, 0, "not text: audio/mpeg, 13 bytes"},
		{"moderation", "/v1/moderations", "application/json", `{"model":"omni-moderation-latest","results":[]}`, 200, none, 0, ""},
		{"unknown path with usage", "/v1/new/things", "application/json", `{"usage":{"input_tokens":11,"output_tokens":3}}`, 200, 11, 3, ""},
		{"error on another path", "/v1/completions", "application/json", `{"error":{"message":"slow down"},"usage":{"prompt_tokens":11}}`, 429, none, 0, ""},
		{"chat, html error", "/v1/chat/completions", "text/html", html, 502, none, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newFailoverHarness(t, answerWith(tc.status, tc.contentType, tc.body), serveOpenAIText("never"), noFailover)
			h.addPrice("gpt-4o", models.OPENAI, 0.001)
			resp, got := h.post("/llm/rest/primary"+tc.path, `{"model":"gpt-4o","input":"Hi","prompt":"Hi"}`)
			require.Equal(t, tc.status, resp.StatusCode, string(got))
			assert.Equal(t, tc.body, string(got))

			recs, logs := h.usage()
			require.Len(t, logs, 1)
			assert.Equal(t, tc.status, logs[0].ResponseCode)
			if tc.logged == "" {
				tc.logged = tc.body
			}
			assert.Equal(t, tc.logged, logs[0].ResponseBody)
			if tc.prompt == none {
				assert.Empty(t, recs)
				return
			}
			require.Len(t, recs, 1)
			assert.Equal(t, "gpt-4o", recs[0].Name)
			assert.Equal(t, tc.prompt, recs[0].PromptTokens)
			assert.Equal(t, tc.completion, recs[0].ResponseTokens)
			assert.Positive(t, recs[0].Cost)
		})
	}
}

// The usage is read whatever encoding the caller accepts. The caller gets an
// encoding it accepts, and the one it asked for if the gateway can read it.
func TestAnswer_ChargedInAnyAcceptedEncoding(t *testing.T) {
	t.Parallel()
	for accept, c := range map[string]struct{ asked, got string }{
		"":                      {"gzip", ""}, // the transport asks and decodes
		"identity":              {"identity", ""},
		"gzip, br;q=0.5":        {"gzip, br;q=0.5", "gzip"},
		"BR":                    {"BR", "br"},
		"zstd, br, gzip;q=0.5":  {"gzip", "gzip"},
		"*":                     {"gzip", "gzip"},
		"zstd, deflate":         {"gzip", ""},
		"zstd, gzip;q=0":        {"gzip", ""},
		"*, gzip; q=0, br; q=0": {"gzip", ""},
	} {
		t.Run(accept, func(t *testing.T) {
			t.Parallel()
			var asked atomic.Value
			h := newFailoverHarness(t, func(w http.ResponseWriter, r *http.Request) {
				asked.Store(r.Header.Get("Accept-Encoding"))
				first, _, _ := strings.Cut(strings.ToLower(r.Header.Get("Accept-Encoding")), ",")
				w.Header().Set("Content-Type", "application/json")
				if first == "identity" {
					first = ""
				} else {
					w.Header().Set("Content-Encoding", first)
				}
				_, _ = w.Write(encodedAnswer(t, first, "hello"))
			}, serveOpenAIText("never"), noFailover)
			req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(h.port)+"/llm/rest/primary/v1/chat/completions", strings.NewReader(failoverChatBody))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+h.apiKey)
			req.Header.Set("Content-Type", "application/json")
			if accept != "" {
				req.Header.Set("Accept-Encoding", accept)
			}
			resp, err := (&http.Client{Transport: &http.Transport{DisableCompression: true}}).Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			got, err := io.ReadAll(resp.Body)
			require.NoError(t, err)

			assert.Equal(t, c.asked, asked.Load())
			assert.Equal(t, c.got, resp.Header.Get("Content-Encoding"))
			answer := string(encodedAnswer(t, "", "hello"))
			plain, err := decompressResponseBody(got, c.got)
			require.NoError(t, err)
			assert.Equal(t, answer, string(plain))
			recs, logs := h.usage()
			require.Len(t, logs, 1)
			assert.Equal(t, answer, logs[0].ResponseBody)
			require.Len(t, recs, 1)
			assert.Equal(t, 11, recs[0].PromptTokens)
			assert.Equal(t, 3, recs[0].ResponseTokens)
		})
	}
}

// An image or audio answer without token usage counts as unpriced usage.
func TestAnswer_BilledWithoutTokensIsUnpriced(t *testing.T) {
	metrics.Init()
	db, recorder := setupParallelTest(t)
	for path, unpriced := range map[string]bool{"/v1/images/generations": true, "/v1/audio/speech": true, "/v1/moderations": false} {
		llm := &models.LLM{Name: "unpriced " + path, Vendor: models.OPENAI}
		r := httptest.NewRequest(http.MethodPost, "/llm/rest/primary"+path, nil)
		r = r.WithContext(analytics.WithHandler(r.Context(), recorder))
		AnalyzeResponse(services.NewService(db), llm, &models.App{}, http.StatusOK, []byte(`{}`), nil, r)
		assert.Equal(t, unpriced, strings.Contains(scrapePrometheusMetrics(t), `aistudio_llm_unpriced_usage_total{llm="`+llm.Name+`"`), path)
	}
}

// A form or a GET is refused before the vendor is called: the model check
// reads the model from a JSON body.
func TestModelCheck_RefusesFormsAndGET(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("never"), serveOpenAIText("never"), noFailover)
	resp, body := h.post("/llm/rest/primary/v1/audio/transcriptions", "--b\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\ngpt-4o\r\n--b--\r\n", "Content-Type", "multipart/form-data; boundary=b")
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode, string(body))
	req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(h.port)+"/llm/rest/primary/v1/models", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+h.apiKey)
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
	assert.Empty(t, h.primaryVendor.calls())
}
