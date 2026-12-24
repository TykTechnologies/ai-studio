//go:build vendorlive

// The gateway must not cost a client its prompt cache: a prefix the vendor has
// cached from a direct call is read from the cache through the gateway, and the
// next call of the conversation reads at least as much. The offline part, with
// more routes and settings, is proxy/prompt_cache_test.go.
//
// Every case has a prefix of its own, 9,000 to 11,000 tokens: a second case with the
// same one would hit what the first has written. A vendor that does not cache a
// direct call, or has no capacity, proves nothing: the case is skipped.
//
//	make test-vendors-cache
package vendorconformance

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	vc "github.com/TykTechnologies/midsommar/v2/pkg/testinfra/vendorconformance"
)

// cacheSlack is how many tokens two reads of one prefix may differ by: vendors
// cache in steps.
const cacheSlack = 128

// cacheTool has the keys of its schema in an order that sorting would change.
const cacheTool = `"name":"read_file","description":"Reads a <file> & returns it."`
const cacheToolSchema = `{"type":"object","required":["path"],"properties":{"path":{"type":"string"},"limit":{"type":"integer"}}}`

// cachedTokens reads the tokens the vendor read from its cache, whichever of
// the vendors' formats body has.
func cachedTokens(t *testing.T, body []byte) int {
	t.Helper()
	var r struct {
		Usage struct {
			CacheRead int `json:"cache_read_input_tokens"`
			Details   struct {
				Cached int `json:"cached_tokens"`
			} `json:"input_tokens_details"`
		} `json:"usage"`
		Google struct {
			Cached int `json:"cachedContentTokenCount"`
		} `json:"usageMetadata"`
	}
	require.NoError(t, json.Unmarshal(body, &r), bodyExcerpt(body))
	return r.Usage.CacheRead + r.Usage.Details.Cached + r.Google.Cached
}

// cachePost sends a body and returns the answer and its cached tokens.
func cachePost(t *testing.T, h *harness, url, body string, headers map[string]string) ([]byte, int) {
	t.Helper()
	ctx, cancel := h.CallContext(t.Context())
	defer cancel()
	resp, err := h.post(ctx, url, []byte(body), headers)
	require.NoError(t, err)
	skipIfThrottled(t, resp)
	require.Equal(t, http.StatusOK, resp.Status, bodyExcerpt(resp.Body))
	time.Sleep(2 * time.Second) // a cache entry can be read only a moment later
	return resp.Body, cachedTokens(t, resp.Body)
}

// cacheDirect sends a body to the vendor itself until it reads it from the cache.
func cacheDirect(t *testing.T, h *harness, url, body string, headers map[string]string) int {
	t.Helper()
	for range 4 {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, bytes.NewReader([]byte(body)))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := h.client.Do(req)
		require.NoError(t, err)
		answer, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.NoError(t, err)
		skipIfThrottled(t, &response{Status: resp.StatusCode, Body: answer})
		require.Equal(t, http.StatusOK, resp.StatusCode, bodyExcerpt(answer))
		if cached := cachedTokens(t, answer); cached > 0 {
			return cached
		}
		time.Sleep(3 * time.Second)
	}
	t.Skip("inconclusive: the vendor did not cache the direct call")
	return 0
}

func cachePrefixText(nonce string) string {
	return nonce + " You are an agent. " + strings.Repeat("Rule: when a < b && c > d, read the file and give back its lines in order. ", 420)
}

func anthropicCacheBody(model, nonce, more string) string {
	const mark = `,"cache_control":{"type":"ephemeral"}`
	return `{"model":"` + model + `","max_tokens":16,"tools":[{` + cacheTool + `,"input_schema":` + cacheToolSchema + `}],` +
		`"system":[{"type":"text","text":"` + cachePrefixText(nonce) + `"` + mark + `}],"messages":[` +
		`{"role":"user","content":[{"type":"text","text":"Say yes."}]}` + more + `]}`
}

func TestPromptCacheLive(t *testing.T) {
	h := setup(t)
	vendor := func(t *testing.T, key string) vc.VendorConfig {
		v, ok := h.cfg.Vendor(key)
		if !ok {
			t.Skipf("no credentials for %s", key)
		}
		return v
	}
	// check compares a call through the gateway with the direct one, then sends
	// the next call of the conversation.
	check := func(t *testing.T, route, direct string, vendorHeaders, gatewayHeaders map[string]string, first, second string) {
		want := cacheDirect(t, h, direct, first, vendorHeaders)
		_, got := cachePost(t, h, route, first, gatewayHeaders)
		t.Logf("cached tokens: direct %d, gateway %d", want, got)
		assert.InDelta(t, want, got, cacheSlack, "the gateway's call must hit what the direct one cached")
		_, next := cachePost(t, h, route, second, gatewayHeaders)
		t.Logf("cached tokens of the next call: %d", next)
		assert.GreaterOrEqual(t, next, got-cacheSlack)
	}
	at := func(v vc.VendorConfig, path string) (route, direct string) {
		return fmt.Sprintf("%s/llm/call/%s/%s", h.baseURL, v.Slug(), path), strings.TrimSuffix(v.Endpoint, "/") + "/" + path
	}

	t.Run("anthropic", func(t *testing.T) {
		t.Parallel()
		v, nonce := vendor(t, "anthropic"), rand.Text()
		route, direct := at(v, nativePath(v))
		headers := vendorHeaders(vc.SurfaceSDK, v)
		withKey := map[string]string{"x-api-key": v.APIKey}
		for k, value := range headers {
			withKey[k] = value
		}
		model := v.Models[vc.ModelLatest]
		check(t, route, direct, withKey, headers, anthropicCacheBody(model, nonce, ""), anthropicCacheBody(model, nonce,
			`,{"role":"assistant","content":[{"type":"text","text":"Yes."}]},{"role":"user","content":[{"type":"text","text":"Say no."}]}`))
	})

	responses := func(model, nonce, more, input string) string {
		return `{"model":"` + model + `","store":true,"max_output_tokens":16,"prompt_cache_key":"` + nonce + `","instructions":"` + cachePrefixText(nonce) + `",` +
			`"tools":[{"type":"function",` + cacheTool + `,"strict":false,"parameters":` + cacheToolSchema + `}],` + more + `"input":[` + input + `]}`
	}
	const sayYes, sayNo = `{"type":"message","role":"user","content":[{"type":"input_text","text":"Say yes."}]}`, `{"type":"message","role":"user","content":[{"type":"input_text","text":"Say no."}]}`
	t.Run("openai responses", func(t *testing.T) {
		t.Parallel()
		v, nonce := vendor(t, "openai"), rand.Text()
		route, direct := at(v, strings.TrimSuffix(nativePath(v), "chat/completions")+"responses")
		model := v.Models[vc.ModelLatest]
		check(t, route, direct, map[string]string{"Authorization": "Bearer " + v.APIKey}, nil,
			responses(model, nonce, "", sayYes), responses(model, nonce, "", sayYes+","+sayNo))
	})
	// The gateway swaps its id of the stored response for the vendor's.
	t.Run("openai previous response", func(t *testing.T) {
		t.Parallel()
		v, nonce := vendor(t, "openai"), rand.Text()
		route, _ := at(v, strings.TrimSuffix(nativePath(v), "chat/completions")+"responses")
		model := v.Models[vc.ModelLatest]
		answer, cached := []byte(nil), 0
		for i := 0; i < 4 && cached == 0; i++ {
			answer, cached = cachePost(t, h, route, responses(model, nonce, "", sayYes), nil)
		}
		if cached == 0 {
			t.Skip("inconclusive: the vendor did not cache the first call")
		}
		var first struct{ ID string }
		require.NoError(t, json.Unmarshal(answer, &first))
		_, next := cachePost(t, h, route, responses(model, nonce, `"previous_response_id":"`+first.ID+`",`, sayNo), nil)
		t.Logf("cached tokens: first %d, continued %d", cached, next)
		assert.GreaterOrEqual(t, next, cached-cacheSlack)
	})

	t.Run("google_ai", func(t *testing.T) {
		t.Parallel()
		v, nonce := vendor(t, "google_ai"), rand.Text()
		path := strings.Replace(nativePath(v), "{model}", v.Models[vc.ModelLatest], 1)
		route, direct := at(v, path)
		body := func(more string) string {
			return `{"systemInstruction":{"parts":[{"text":"` + cachePrefixText(nonce) + `"}]},"tools":[{"functionDeclarations":[{` + cacheTool + `,"parameters":` + cacheToolSchema + `}]}],` +
				`"generationConfig":{"maxOutputTokens":64},"contents":[{"role":"user","parts":[{"text":"Say yes."}]}` + more + `]}`
		}
		check(t, route, direct, map[string]string{"x-goog-api-key": v.APIKey}, nil,
			body(""), body(`,{"role":"model","parts":[{"text":"Yes."}]},{"role":"user","parts":[{"text":"Say no."}]}`))
	})

	// Bedrock's Converse body is the bridge's own, so there is no direct call to
	// compare with: the bridge must hit what it has cached itself.
	t.Run("anthropic bridge to bedrock", func(t *testing.T) {
		t.Parallel()
		v, nonce := vendor(t, "bedrock"), rand.Text()
		if h.filteredBedrock == nil || v.Extra["anthropic_bridge_model"] == "" {
			t.Skip("VT_BEDROCK_ANTHROPIC_MODEL not set")
		}
		route := fmt.Sprintf("%s/anthropic/%s/v1/messages", h.baseURL, h.filteredBedrock.Slug)
		cached := 0
		for i := 0; i < 3 && cached == 0; i++ {
			_, cached = cachePost(t, h, route, anthropicCacheBody("claude", nonce, ""), nil)
		}
		if cached == 0 {
			t.Skip("inconclusive: Bedrock did not cache the prefix")
		}
		_, next := cachePost(t, h, route, anthropicCacheBody("claude", nonce,
			`,{"role":"assistant","content":[{"type":"text","text":"Yes."}]},{"role":"user","content":[{"type":"text","text":"Say no."}]}`), nil)
		t.Logf("cached tokens: first %d, next %d", cached, next)
		assert.GreaterOrEqual(t, next, cached-cacheSlack)
	})
}
