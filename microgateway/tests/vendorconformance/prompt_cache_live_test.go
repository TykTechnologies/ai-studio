//go:build vendorlive

// The gateway must not cost a client its prompt cache: when the vendor has cached
// a prefix from a direct call, the next call of the conversation reads it from the
// cache through the gateway. The offline part, with more routes and settings, is
// proxy/prompt_cache_test.go.
//
// Every conversation has a prefix of its own, 9,000 to 11,000 tokens: another with
// the same one would hit what the first has written. A vendor that does not cache a
// direct call, or has no capacity, proves nothing: the case is skipped.
//
//	make test-vendors-cache
package vendorconformance

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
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

// cachePause is how long to wait after a call: its cache entry can be read only a
// moment later.
var cachePause = 2 * time.Second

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
	if limited, _ := isRateLimited(resp.Status, resp.Body); limited && resp.Status != http.StatusOK { // through the gateway it has another status
		t.Skipf("the vendor's rate limit, not a conformance signal:\n%s", bodyExcerpt(resp.Body))
	}
	require.Equal(t, http.StatusOK, resp.Status, bodyExcerpt(resp.Body))
	time.Sleep(cachePause)
	return resp.Body, cachedTokens(t, resp.Body)
}

// cacheUntilHit sends a body until the vendor reads most of it from its cache, and returns
// that answer and its cached tokens.
func cacheUntilHit(t *testing.T, h *harness, url, body string, headers map[string]string) ([]byte, int) {
	t.Helper()
	for range 4 {
		if answer, cached := cachePost(t, h, url, body, headers); cached > minCached {
			return answer, cached
		}
	}
	t.Skip("inconclusive: the prefix was not cached")
	return nil, 0
}

// readsCache reports whether the call after a cached one reads the cache.
// conversation makes both, with a prefix that has the nonce, and returns their
// cached tokens.
//
// OpenAI misses its own cache at times: of 12 direct calls with a cached prefix, 2
// read nothing, while the gateway sent the same bytes as the client (December
// 2026). So a miss is tried again, in a new conversation: a gateway that changes
// the prefix in the same way each time hits in the old one what it has written
// itself.
func readsCache(t *testing.T, conversation func(nonce string) (before, after int)) bool {
	t.Helper()
	for range 3 {
		before, after := conversation(rand.Text())
		t.Logf("cached tokens: %d before, %d in the next call", before, after)
		if after >= before-cacheSlack {
			return true
		}
	}
	return false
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
	// check caches the first call directly and sends the next one through the
	// gateway.
	check := func(t *testing.T, route string, headers map[string]string, direct string, withKey map[string]string, first, next func(nonce string) string) {
		assert.True(t, readsCache(t, func(nonce string) (int, int) {
			_, before := cacheUntilHit(t, h, direct, first(nonce), withKey)
			_, after := cachePost(t, h, route, next(nonce), headers)
			return before, after
		}), "the gateway costs the client its cache")
	}
	at := func(v vc.VendorConfig, path string) (route, direct string) {
		return fmt.Sprintf("%s/llm/call/%s/%s", h.baseURL, v.Slug(), path), strings.TrimSuffix(v.Endpoint, "/") + "/" + path
	}

	const sayNo = `,{"role":"assistant","content":[{"type":"text","text":"Yes."}]},{"role":"user","content":[{"type":"text","text":"Say no."}]}`
	t.Run("anthropic", func(t *testing.T) {
		t.Parallel()
		v := vendor(t, "anthropic")
		route, direct := at(v, nativePath(v))
		headers := vendorHeaders(vc.SurfaceSDK, v)
		withKey := map[string]string{"x-api-key": v.APIKey, "Authorization": ""}
		for k, value := range headers {
			withKey[k] = value
		}
		model := v.Models[vc.ModelLatest]
		check(t, route, headers, direct, withKey,
			func(nonce string) string { return anthropicCacheBody(model, nonce, "") },
			func(nonce string) string { return anthropicCacheBody(model, nonce, sayNo) })
	})

	responses := func(model, nonce, more, input string) string {
		return `{"model":"` + model + `","store":true,"max_output_tokens":16,"prompt_cache_key":"` + nonce + `","instructions":"` + cachePrefixText(nonce) + `",` +
			`"tools":[{"type":"function",` + cacheTool + `,"strict":false,"parameters":` + cacheToolSchema + `}],` + more + `"input":[` + input + `]}`
	}
	say := func(text string) string {
		return `{"type":"message","role":"user","content":[{"type":"input_text","text":"` + text + `"}]}`
	}
	t.Run("openai responses", func(t *testing.T) {
		t.Parallel()
		v := vendor(t, "openai")
		route, direct := at(v, strings.TrimSuffix(nativePath(v), "chat/completions")+"responses")
		model := v.Models[vc.ModelLatest]
		check(t, route, nil, direct, map[string]string{"Authorization": "Bearer " + v.APIKey},
			func(nonce string) string { return responses(model, nonce, "", say("Say yes.")) },
			func(nonce string) string { return responses(model, nonce, "", say("Say yes.")+","+say("Say no.")) })
	})

	t.Run("google_ai", func(t *testing.T) {
		t.Parallel()
		v := vendor(t, "google_ai")
		route, direct := at(v, strings.Replace(nativePath(v), "{model}", v.Models[vc.ModelLatest], 1))
		body := func(nonce, more string) string {
			return `{"systemInstruction":{"parts":[{"text":"` + cachePrefixText(nonce) + `"}]},"tools":[{"functionDeclarations":[{` + cacheTool + `,"parameters":` + cacheToolSchema + `}]}],` +
				`"generationConfig":{"maxOutputTokens":64},"contents":[{"role":"user","parts":[{"text":"Say yes."}]}` + more + `]}`
		}
		check(t, route, nil, direct, map[string]string{"x-goog-api-key": v.APIKey, "Authorization": ""},
			func(nonce string) string { return body(nonce, "") },
			func(nonce string) string {
				return body(nonce, `,{"role":"model","parts":[{"text":"Yes."}]},{"role":"user","parts":[{"text":"Say no."}]}`)
			})
	})

	// The first call of the last two can't go out directly, so they don't notice a
	// prefix that is changed in the same way each time.

	// The gateway swaps its id of the stored response for the vendor's.
	t.Run("openai previous response", func(t *testing.T) {
		t.Parallel()
		v := vendor(t, "openai")
		route, _ := at(v, strings.TrimSuffix(nativePath(v), "chat/completions")+"responses")
		model := v.Models[vc.ModelLatest]
		assert.True(t, readsCache(t, func(nonce string) (int, int) {
			answer, before := cacheUntilHit(t, h, route, responses(model, nonce, "", say("Say yes.")), nil)
			var first struct{ ID string }
			require.NoError(t, json.Unmarshal(answer, &first))
			_, after := cachePost(t, h, route, responses(model, nonce, `"previous_response_id":"`+first.ID+`",`, say("Say no.")), nil)
			return before, after
		}))
	})

	// Bedrock's Converse body is the bridge's own.
	t.Run("anthropic bridge to bedrock", func(t *testing.T) {
		t.Parallel()
		v := vendor(t, "bedrock")
		if h.filteredBedrock == nil || v.Extra["anthropic_bridge_model"] == "" {
			t.Skip("VT_BEDROCK_ANTHROPIC_MODEL not set")
		}
		route := fmt.Sprintf("%s/anthropic/%s/v1/messages", h.baseURL, h.filteredBedrock.Slug)
		assert.True(t, readsCache(t, func(nonce string) (int, int) {
			_, before := cacheUntilHit(t, h, route, anthropicCacheBody("claude", nonce, ""), nil)
			_, after := cachePost(t, h, route, anthropicCacheBody("claude", nonce, sayNo), nil)
			return before, after
		}))
	})
}

// The usage record has the tokens that a Responses call wrote to the cache and
// read from it, as OpenAI's answer has them.
func TestPromptCacheLive_ResponsesUsage(t *testing.T) {
	h := setup(t)
	v, ok := h.cfg.Vendor("openai")
	if !ok {
		t.Skip("no credentials for openai")
	}
	var llm mgwdb.LLM
	require.NoError(t, h.db.Where("slug = ?", v.Slug()).First(&llm).Error)
	url := fmt.Sprintf("%s/llm/call/%s/%sresponses", h.baseURL, v.Slug(), strings.TrimSuffix(nativePath(v), "chat/completions"))
	type usage struct {
		Input   int `json:"input_tokens"`
		Output  int `json:"output_tokens"`
		Details struct {
			Read  int `json:"cached_tokens"`
			Write int `json:"cache_write_tokens"`
		} `json:"input_tokens_details"`
	}
	prefix, wrote := rand.Text(), 0
	for _, stream := range []bool{false, true, true} { // the later ones may read what the first wrote
		nonce := rand.Text()
		body := fmt.Sprintf(`{"model":%q,"stream":%v,"max_output_tokens":16,"prompt_cache_key":%q,"instructions":%q,"input":"Say yes. %s"}`,
			v.Models[vc.ModelLatest], stream, prefix, cachePrefixText(prefix), nonce)
		ctx, cancel := h.CallContext(t.Context())
		defer cancel()
		var u usage
		if stream {
			got, resp, err := h.postStream(ctx, url, []byte(body), nil)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, resp.Status, bodyExcerpt(resp.Body))
			for _, f := range got.DataFrames() {
				var ev struct {
					Response struct{ Usage *usage } `json:"response"`
				}
				if json.Unmarshal(f.Raw, &ev) == nil && ev.Response.Usage != nil {
					u = *ev.Response.Usage
				}
			}
		} else {
			answer, _ := cachePost(t, h, url, body, nil)
			var r struct{ Usage usage }
			require.NoError(t, json.Unmarshal(answer, &r))
			u = r.Usage
		}
		require.Positive(t, u.Input, "the answer has its usage")
		t.Logf("stream=%v: %+v", stream, u)
		wrote += u.Details.Write
		ev := waitForLoggedRequestOn(t, h, llm.ID, nonce)
		assert.Equal(t, u.Details.Write, ev.CacheWritePromptTokens, "cache write")
		assert.Equal(t, u.Details.Read, ev.CacheReadPromptTokens, "cache read")
		assert.Equal(t, u.Input-u.Details.Write-u.Details.Read, ev.PromptTokens, "the rest of the prompt")
		assert.Equal(t, u.Output, ev.ResponseTokens, "output")
		time.Sleep(cachePause)
	}
	if wrote == 0 {
		t.Skip("inconclusive: OpenAI reported no cache write")
	}
}

// readsCache fails a gateway that changes the prefix in the same way each time,
// and not a vendor that misses now and then. It needs no vendor.
func TestPromptCacheLive_Check(t *testing.T) {
	defer func(d time.Duration) { cachePause = d }(cachePause)
	cachePause = 0
	run := func(t *testing.T, sorts bool, misses int) bool {
		var mu sync.Mutex
		seen := map[string]bool{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			prefix, _, _ := strings.Cut(string(body), `"input"`)
			mu.Lock()
			defer mu.Unlock()
			if r.URL.Path == "/gateway" && sorts {
				prefix = strings.Replace(prefix, `{"type":"object","required":["path"]`, `{"required":["path"],"type":"object"`, 1)
			}
			cached := 0
			if seen[prefix] {
				cached = 9000
			}
			seen[prefix] = true
			if r.URL.Path == "/gateway" && misses > 0 {
				misses--
				cached = 0
			}
			fmt.Fprintf(w, `{"usage":{"input_tokens_details":{"cached_tokens":%d}}}`, cached)
		}))
		defer srv.Close()
		h := &harness{cfg: &vc.Config{Timeout: time.Minute}, client: srv.Client(), inflight: make(chan struct{}, 4)}
		return readsCache(t, func(nonce string) (int, int) {
			body := `{"instructions":"` + nonce + `","parameters":` + cacheToolSchema + `,"input":["Say yes."`
			_, before := cacheUntilHit(t, h, srv.URL+"/direct", body+`]}`, nil)
			_, after := cachePost(t, h, srv.URL+"/gateway", body+`,"Say no."]}`, nil)
			return before, after
		})
	}
	assert.True(t, run(t, false, 0))
	assert.False(t, run(t, true, 0), "a gateway that sorts the keys")
	assert.True(t, run(t, false, 2), "a vendor that misses twice")
}
