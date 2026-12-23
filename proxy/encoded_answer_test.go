package proxy

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/andybalholm/brotli"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// encodedAnswer is a chat answer with text in an encoding. The gateway can't
// decode "zstd".
func encodedAnswer(t *testing.T, encoding, text string) []byte {
	t.Helper()
	answer := []byte(`{"id":"c1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"` + text + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":3,"total_tokens":14}}`)
	var buf bytes.Buffer
	var enc io.WriteCloser
	switch encoding {
	case "":
		return answer
	case "gzip":
		enc = gzip.NewWriter(&buf)
	case "br":
		enc = brotli.NewWriter(&buf)
	default:
		return append([]byte("\x28\xb5\x2f\xfd"), text...)
	}
	_, err := enc.Write(answer)
	require.NoError(t, err)
	require.NoError(t, enc.Close())
	return buf.Bytes()
}

// The response filters read an answer whatever encoding the caller accepts or
// the vendor sends. One that can't be decoded is unreadable, so the guardrail's
// fail mode decides, and a refusal is logged.
func TestResponseFilters_EncodedAnswer(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		accept, sent string // "asked": as the request asks for
		text         string
		failMode     string
		status       int
	}{
		"not encoded, finding":           {"", "", "FORBIDDEN", "closed", http.StatusBadRequest},
		"gzip accepted, clean":           {"gzip", "asked", "hello", "closed", http.StatusOK},
		"gzip accepted, finding":         {"gzip", "asked", "FORBIDDEN", "closed", http.StatusBadRequest},
		"gzip accepted, finding, open":   {"gzip", "asked", "FORBIDDEN", "open", http.StatusBadRequest},
		"zstd accepted, clean":           {"zstd", "asked", "hello", "closed", http.StatusOK},
		"zstd accepted, finding, open":   {"zstd", "asked", "FORBIDDEN", "open", http.StatusBadRequest},
		"brotli unasked, clean":          {"", "br", "hello", "closed", http.StatusOK},
		"brotli unasked, finding, open":  {"", "br", "FORBIDDEN", "open", http.StatusBadRequest},
		"can't be decoded, fails closed": {"", "zstd", "hello", "closed", http.StatusBadRequest},
		"can't be decoded, fails open":   {"", "zstd", "hello", "open", http.StatusOK},
	} {
		for _, route := range []string{"/llm/rest", "/llm/call"} {
			t.Run(name+route, func(t *testing.T) {
				t.Parallel()
				vendor := func(w http.ResponseWriter, r *http.Request) {
					sent := c.sent
					if sent == "asked" {
						sent, _, _ = strings.Cut(r.Header.Get("Accept-Encoding"), ",")
					}
					w.Header().Set("Content-Type", "application/json")
					if sent != "" {
						w.Header().Set("Content-Encoding", sent)
					}
					_, _ = w.Write(encodedAnswer(t, sent, c.text))
				}
				h := newFailoverHarness(t, vendor, serveOpenAIText("never"), func(primary, _ *models.LLM) {
					primary.Failover = models.LLMFailover{}
					filter := forbiddenResponseGuardrail()
					filter.Config["fail_mode"] = c.failMode
					primary.Filters = []*models.Filter{filter}
				})
				req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(h.port)+route+"/primary/v1/chat/completions", strings.NewReader(failoverChatBody))
				require.NoError(t, err)
				req.Header.Set("Authorization", "Bearer "+h.apiKey)
				req.Header.Set("Content-Type", "application/json")
				if c.accept != "" {
					req.Header.Set("Accept-Encoding", c.accept)
				}
				resp, err := (&http.Client{Transport: &http.Transport{DisableCompression: true}}).Do(req)
				require.NoError(t, err)
				defer resp.Body.Close()
				got, err := io.ReadAll(resp.Body)
				require.NoError(t, err)

				assert.Equal(t, c.status, resp.StatusCode, string(got))
				if c.status == http.StatusOK && c.sent != "zstd" {
					assert.Empty(t, resp.Header.Get("Content-Encoding"))
					assert.Contains(t, string(got), c.text)
				}
				waitForProxyLogs(t, h.proxy, h.db, h.recorder)
				if name == "can't be decoded, fails open" {
					return // it can't be read for the log either
				}
				logs := h.proxyLogs()
				require.Len(t, logs, 1)
				assert.Equal(t, c.status, logs[0].ResponseCode)
				assert.True(t, json.Valid([]byte(logs[0].ResponseBody)), logs[0].ResponseBody)
			})
		}
	}
}
