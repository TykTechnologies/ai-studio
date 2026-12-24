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
	"crypto/rand"
	"encoding/json"
	"fmt"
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

// minCached is less than the prefix of any case has.
const minCached = 8000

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

// cacheUntilHit sends a body until the vendor reads it from its cache, and returns
// that answer and its cached tokens.
func cacheUntilHit(t *testing.T, h *harness, url, body string, headers map[string]string) ([]byte, int) {
	t.Helper()
	for range 4 {
		if answer, cached := cachePost(t, h, url, body, headers); cached > 0 {
			assert.Greater(t, cached, minCached, "most of the prefix")
			return answer, cached
		}
	}
	t.Skip("inconclusive: the prefix was not cached")
	return nil, 0
}

// request is a call of a conversation, whose last message ends with end.
type request struct {
	url     string
	headers map[string]string
	body    func(end string) string
}

// checkHit checks that a call through the gateway reads what the calls before have
// cached. OpenAI misses its own cache at times: of 12 direct calls with a cached
// prefix, 2 read nothing, while the gateway sent the same bytes as the client
// (December 2026). So the call is made up to three times, and when all of them
// miss, direct decides, if there is one: it proves nothing when that misses too.
func checkHit(t *testing.T, h *harness, what string, gateway request, direct *request, cached int) {
	t.Helper()
	got := 0
	for i := range 3 {
		_, got = cachePost(t, h, gateway.url, gateway.body(fmt.Sprintf("Say no. %d", i)), gateway.headers)
		t.Logf("cached tokens: %d before, %d in %s", cached, got, what)
		if got >= cached-cacheSlack {
			return
		}
	}
	if direct != nil {
		if _, own := cachePost(t, h, direct.url, direct.body("Say no. 3"), direct.headers); own < cached-cacheSlack {
			t.Skipf("inconclusive: the vendor misses its cache without the gateway too (%d tokens)", own)
		}
	}
	assert.GreaterOrEqual(t, got, cached-cacheSlack, what)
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
	// check sends the first call directly and then through the gateway, and then
	// the next call of the conversation.
	check := func(t *testing.T, gateway, direct request, first string) {
		_, cached := cacheUntilHit(t, h, direct.url, first, direct.headers)
		same := func(string) string { return first }
		checkHit(t, h, "the same call", request{gateway.url, gateway.headers, same}, &request{direct.url, direct.headers, same}, cached)
		checkHit(t, h, "the next call", gateway, &direct, cached)
	}
	at := func(v vc.VendorConfig, path string) (route, direct string) {
		return fmt.Sprintf("%s/llm/call/%s/%s", h.baseURL, v.Slug(), path), strings.TrimSuffix(v.Endpoint, "/") + "/" + path
	}

	t.Run("anthropic", func(t *testing.T) {
		t.Parallel()
		v, nonce := vendor(t, "anthropic"), rand.Text()
		route, direct := at(v, nativePath(v))
		headers := vendorHeaders(vc.SurfaceSDK, v)
		withKey := map[string]string{"x-api-key": v.APIKey, "Authorization": ""}
		for k, value := range headers {
			withKey[k] = value
		}
		model := v.Models[vc.ModelLatest]
		next := func(end string) string {
			return anthropicCacheBody(model, nonce, `,{"role":"assistant","content":[{"type":"text","text":"Yes."}]},{"role":"user","content":[{"type":"text","text":"`+end+`"}]}`)
		}
		check(t, request{route, headers, next}, request{direct, withKey, next}, anthropicCacheBody(model, nonce, ""))
	})

	responses := func(model, nonce, more, input string) string {
		return `{"model":"` + model + `","store":true,"max_output_tokens":16,"prompt_cache_key":"` + nonce + `","instructions":"` + cachePrefixText(nonce) + `",` +
			`"tools":[{"type":"function",` + cacheTool + `,"strict":false,"parameters":` + cacheToolSchema + `}],` + more + `"input":[` + input + `]}`
	}
	say := func(text string) string {
		return `{"type":"message","role":"user","content":[{"type":"input_text","text":"` + text + `"}]}`
	}
	sayYes := say("Say yes.")
	t.Run("openai responses", func(t *testing.T) {
		t.Parallel()
		v, nonce := vendor(t, "openai"), rand.Text()
		route, direct := at(v, strings.TrimSuffix(nativePath(v), "chat/completions")+"responses")
		model := v.Models[vc.ModelLatest]
		next := func(end string) string { return responses(model, nonce, "", sayYes+","+say(end)) }
		check(t, request{route, nil, next}, request{direct, map[string]string{"Authorization": "Bearer " + v.APIKey}, next}, responses(model, nonce, "", sayYes))
	})
	// The gateway swaps its id of the stored response for the vendor's.
	t.Run("openai previous response", func(t *testing.T) {
		t.Parallel()
		v, nonce := vendor(t, "openai"), rand.Text()
		route, direct := at(v, strings.TrimSuffix(nativePath(v), "chat/completions")+"responses")
		model := v.Models[vc.ModelLatest]
		answer, cached := cacheUntilHit(t, h, route, responses(model, nonce, "", sayYes), nil)
		var first struct{ ID string }
		require.NoError(t, json.Unmarshal(answer, &first))
		// The vendor does not know the gateway's id, so the direct call has the
		// whole conversation. That is the same prefix.
		checkHit(t, h, "the continued call", request{route, nil, func(end string) string {
			return responses(model, nonce, `"previous_response_id":"`+first.ID+`",`, say(end))
		}}, &request{direct, map[string]string{"Authorization": "Bearer " + v.APIKey}, func(end string) string {
			return responses(model, nonce, "", sayYes+","+say(end))
		}}, cached)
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
		next := func(end string) string {
			return body(`,{"role":"model","parts":[{"text":"Yes."}]},{"role":"user","parts":[{"text":"` + end + `"}]}`)
		}
		check(t, request{route, nil, next}, request{direct, map[string]string{"x-goog-api-key": v.APIKey, "Authorization": ""}, next}, body(""))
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
		_, cached := cacheUntilHit(t, h, route, anthropicCacheBody("claude", nonce, ""), nil)
		checkHit(t, h, "the next call", request{route, nil, func(end string) string {
			return anthropicCacheBody("claude", nonce, `,{"role":"assistant","content":[{"type":"text","text":"Yes."}]},{"role":"user","content":[{"type":"text","text":"`+end+`"}]}`)
		}}, nil, cached)
	})
}
