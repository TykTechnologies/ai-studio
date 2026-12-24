package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// These tests check that the gateway keeps what a vendor's prompt cache goes by:
// the start of a conversation reaches the vendor as the caller sent it, and as it
// did with the call before.
//
// What a vendor takes for the same prefix was measured in December 2026 (8,000 to
// 10,000 tokens, each change against an unchanged control):
//
//	change                              Anthropic   OpenAI   Gemini
//	whitespace, \u escapes              hit         hit      -
//	key order in a tool's schema        hit         miss     taken for a miss
//	key order in a tool_use's input     miss        -        -
//	system blocks merged into one       miss        -        -
//	cache_control removed               no caching  -        -
//	prompt_cache_key dropped or other   -           miss     -
//	metadata.user_id, safety_identifier hit         hit      -
//
// A script filter that returns messages is the known exception: the body is built
// again from the text (docs/site/docs/filters.md).
//
// `make test-vendors-cache` checks a few routes against the vendors themselves.

// cachePrefix is what the vendor's cache goes by in a request body, piece by
// piece in the order the vendor reads it.
func cachePrefix(t *testing.T, format string, body []byte) []string {
	t.Helper()
	var req map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(body, &req), string(body))
	var out []string
	add := func(name string, raw json.RawMessage, sortKeys bool) {
		if raw != nil {
			out = append(out, name+" "+sameJSON(t, raw, sortKeys))
		}
	}
	each := func(name string, raw json.RawMessage, sortKeys bool) {
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			add(name, raw, sortKeys) // a string
			return
		}
		for _, item := range items {
			add(name, item, sortKeys)
		}
	}
	switch format {
	case "anthropic":
		each("tool", req["tools"], true)
		each("system", req["system"], true)
		var messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		require.NoError(t, json.Unmarshal(req["messages"], &messages))
		for _, m := range messages {
			each(m.Role, m.Content, false)
		}
	case "openai":
		add("prompt_cache_key", req["prompt_cache_key"], false)
		each("tool", req["tools"], false)
		each("message", req["messages"], false)
	case "responses":
		add("prompt_cache_key", req["prompt_cache_key"], false)
		each("tool", req["tools"], false)
		add("instructions", req["instructions"], false)
		each("input", req["input"], false)
	case "google":
		add("system", req["systemInstruction"], false)
		each("tool", req["tools"], false)
		each("content", req["contents"], false)
	case "converse":
		var tools struct {
			Tools json.RawMessage `json:"tools"`
		}
		if req["toolConfig"] != nil {
			require.NoError(t, json.Unmarshal(req["toolConfig"], &tools))
		}
		each("tool", tools.Tools, false)
		each("system", req["system"], false)
		var messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		require.NoError(t, json.Unmarshal(req["messages"], &messages))
		for _, m := range messages {
			each(m.Role, m.Content, false)
		}
	default:
		t.Fatalf("no rules for %q", format)
	}
	return out
}

// sameJSON writes a value without what no vendor's cache looks at: whitespace
// and how a string is escaped, and with sortKeys the order of keys.
func sameJSON(t *testing.T, raw json.RawMessage, sortKeys bool) string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value func() string
	value = func() string {
		tok, err := dec.Token()
		require.NoError(t, err, string(raw))
		if tok != json.Delim('{') && tok != json.Delim('[') {
			return fmt.Sprintf("%#v", tok)
		}
		var items []string
		for dec.More() {
			item := ""
			if tok == json.Delim('{') {
				key, err := dec.Token()
				require.NoError(t, err)
				item = fmt.Sprintf("%q:", key)
			}
			items = append(items, item+value())
		}
		end, err := dec.Token()
		require.NoError(t, err)
		if tok == json.Delim('{') && sortKeys {
			slices.Sort(items)
		}
		return fmt.Sprint(tok) + strings.Join(items, ",") + fmt.Sprint(end)
	}
	return value()
}

// withoutMarkers drops the cache_control members: a client moves them on with
// every call, which costs nothing.
func withoutMarkers(body []byte) []byte {
	return []byte(strings.NewReplacer(
		`,"cache_control":{"type":"ephemeral"}`, "",
		`,"cache_control":{"type":"ephemeral","ttl":"1h"}`, "",
		`,{"cachePoint":{"type":"default"}}`, "",
	).Replace(string(body)))
}

// extends reports whether the vendor finds all of prefix at the start of body.
func extends(prefix, body []string) bool {
	return len(body) >= len(prefix) && slices.Equal(prefix, body[:len(prefix)])
}

const (
	cacheTools = `{"name":"Read","description":"Reads a <file> & returns it.","input_schema":{"type":"object","required":["path"],"properties":{"path":{"type":"string"},"limit":{"type":"integer","minimum":1}}}},` +
		`{"name":"mcp__git__log","description":"Log","input_schema":{"type":"object","properties":{"since":{"type":"string"},"all":{"type":"boolean"}}},"cache_control":{"type":"ephemeral"}}`
	cacheMark  = `,"cache_control":{"type":"ephemeral"}`
	cacheMark1 = `,"cache_control":{"type":"ephemeral","ttl":"1h"}`
)

// claudeTurns are two calls of a conversation, the way Claude Code sends them:
// the second has all of the first and one round more.
func claudeTurns() [2]string {
	head := `{"model":"claude-x","max_tokens":64,"metadata":{"user_id":"u-1"},"anthropic_beta":["b"],"system":[` +
		`{"type":"text","text":"x-anthropic-billing-header: v=1"},{"type":"text","text":"You are an agent."` + cacheMark1 + `},` +
		`{"type":"text","text":"Rules: a < b && c > d, \u00e9 \u2028"` + cacheMark + `}],"tools":[` + cacheTools + `],"messages":[`
	first := `{"role":"user","content":[{"type":"text","text":"Read both files. MASKME"}]},` +
		`{"role":"assistant","content":[{"type":"thinking","thinking":"Two reads.","signature":"c2ln"},` +
		`{"type":"tool_use","id":"toolu_1","name":"Read","input":{"path":"b.go","limit":20}},{"type":"tool_use","id":"toolu_2","name":"Read","input":{"path":"a.go"}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"if a < b && c {}"},{"type":"tool_result","tool_use_id":"toolu_2","content":[{"type":"text","text":"package a"}]`
	return [2]string{
		head + first + cacheMark + `}]}]}`,
		head + first + `}]},{"role":"assistant","content":[{"type":"text","text":"Both read."}]},{"role":"user","content":[{"type":"text","text":"Now fix it."` + cacheMark + `}]}]}`,
	}
}

func openAITool(name, schema string) string {
	return `{"type":"function","function":{"name":"` + name + `","description":"Does <it> & more","parameters":` + schema + `}}`
}

const cacheSchema = `{"type":"object","required":["path"],"properties":{"path":{"type":"string"},"limit":{"type":"integer"}},"additionalProperties":false}`

func chatTurns(model string) [2]string {
	head := `{"model":"` + model + `","prompt_cache_key":"session-1","safety_identifier":"u-1","tools":[` + openAITool("read", cacheSchema) + `,` + openAITool("alpha", cacheSchema) + `],"messages":[` +
		`{"role":"system","content":"You are an agent. a < b && c"},{"role":"user","content":"Read both files. MASKME"},` +
		`{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"read","arguments":"{\"path\":\"b.go\",\"limit\":20}"}},` +
		`{"id":"call_2","type":"function","function":{"name":"read","arguments":"{\"path\":\"a.go\"}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":"if a < b && c {}"},{"role":"tool","tool_call_id":"call_2","content":"package a"}`
	return [2]string{head + `]}`, head + `,{"role":"assistant","content":"Both read."},{"role":"user","content":"Now fix it."}]}`}
}

func responsesTurns() [2]string {
	head := `{"model":"gpt-4o","store":false,"prompt_cache_key":"session-1","instructions":"You are an agent. a < b && c","tools":[` +
		`{"type":"function","name":"read","description":"Reads <it>","strict":false,"parameters":` + cacheSchema + `}],"input":[` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"Read both files. MASKME"}]},` +
		`{"type":"reasoning","summary":[],"encrypted_content":"ZW5j"},` +
		`{"type":"function_call","call_id":"call_1","name":"read","arguments":"{\"path\":\"b.go\",\"limit\":20}"},` +
		`{"type":"function_call","call_id":"call_2","name":"read","arguments":"{\"path\":\"a.go\"}"},` +
		`{"type":"function_call_output","call_id":"call_1","output":"if a < b && c {}"},{"type":"function_call_output","call_id":"call_2","output":"package a"}`
	return [2]string{head + `]}`, head + `,{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Both read."}]},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"Now fix it."}]}]}`}
}

func googleTurns() [2]string {
	head := `{"systemInstruction":{"parts":[{"text":"You are an agent. a < b && c"}]},"tools":[{"functionDeclarations":[` +
		`{"name":"read","description":"Reads <it>","parameters":` + strings.Replace(cacheSchema, `,"additionalProperties":false`, "", 1) + `}]}],"contents":[` +
		`{"role":"user","parts":[{"text":"Read both files. MASKME"}]},` +
		`{"role":"model","parts":[{"functionCall":{"name":"read","args":{"path":"b.go","limit":20}},"thoughtSignature":"c2ln"},{"functionCall":{"name":"read","args":{"path":"a.go"}}}]},` +
		`{"role":"user","parts":[{"functionResponse":{"name":"read","response":{"output":"if a < b && c {}"}}},{"functionResponse":{"name":"read","response":{"output":"package a"}}}]}`
	return [2]string{head + `]}`, head + `,{"role":"model","parts":[{"text":"Both read."}]},{"role":"user","parts":[{"text":"Now fix it."}]}]}`}
}

// nativeCacheAPIs are the vendors' own APIs behind /llm/.
var nativeCacheAPIs = []struct {
	name, format string
	vendor       models.Vendor
	path, stream string // stream when that has a path of its own
	turns        [2]string
	answer       string
}{
	{"Anthropic", "anthropic", models.ANTHROPIC, "/v1/messages", "", claudeTurns(),
		`{"id":"m","type":"message","role":"assistant","model":"claude-x","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":6,"output_tokens":5}}`},
	{"OpenAI chat", "openai", models.OPENAI, "/v1/chat/completions", "", chatTurns("gpt-4o"),
		`{"id":"c","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":6,"completion_tokens":5,"total_tokens":11}}`},
	{"OpenAI Responses", "responses", models.OPENAI, "/v1/responses", "", responsesTurns(),
		`{"id":"resp_1","object":"response","status":"completed","model":"gpt-4o","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":6,"output_tokens":5,"total_tokens":11}}`},
	{"Gemini", "google", models.GOOGLEAI, "/v1beta/models/gemini-x:generateContent", "/v1beta/models/gemini-x:streamGenerateContent", googleTurns(),
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":6,"candidatesTokenCount":5,"totalTokenCount":11}}`},
}

var cacheHeaders = []string{"Anthropic-Version", "2023-06-01", "Anthropic-Beta", "extended-cache-ttl-2025-04-11,b", "Openai-Beta", "responses=v1"}

// checkNativeCache sends both turns of every API through mode ("call", "rest",
// "stream") and compares what the vendor got. want is what a filter is meant to
// make of a body.
func checkNativeCache(t *testing.T, mode string, set func(*failoverHarness, *models.LLM), want func(string) string) {
	for _, api := range nativeCacheAPIs {
		t.Run(api.name, func(t *testing.T) {
			h := newFailoverHarness(t, func(w http.ResponseWriter, r *http.Request) {
				if mode == "stream" {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprintf(w, "data: %s\n\n", api.answer)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(api.answer))
			}, serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor, primary.Failover = api.vendor, models.LLMFailover{}
				primary.DefaultModel = map[string]string{"anthropic": "claude-x", "google": "gemini-x"}[api.format]
				if primary.DefaultModel == "" {
					primary.DefaultModel = "gpt-4o"
				}
				if set != nil {
					set(nil, primary)
				}
			})
			if set != nil {
				set(h, h.primary)
			}
			var sent, got [2][]byte
			for i, body := range api.turns {
				path := api.path
				if mode == "stream" {
					if api.stream != "" {
						path = api.stream
					} else {
						body = `{"stream":true,` + body[1:]
					}
				}
				resp, answer := h.post("/llm/"+mode+"/primary"+path, body, cacheHeaders...)
				require.Equal(t, http.StatusOK, resp.StatusCode, string(answer))
				calls := h.primaryVendor.calls()
				require.Len(t, calls, i+1)
				if want != nil {
					body = want(body)
					assert.NotContains(t, string(calls[i].Body), "MASKME")
				}
				sent[i], got[i] = []byte(body), calls[i].Body
				for j := 0; j < len(cacheHeaders); j += 2 {
					assert.Equal(t, cacheHeaders[j+1], calls[i].Headers.Get(cacheHeaders[j]), cacheHeaders[j])
				}
				assert.Equal(t, cachePrefix(t, api.format, sent[i]), cachePrefix(t, api.format, got[i]), "turn %d", i+1)
			}
			checkAppends(t, api.format, got)
		})
	}
}

// checkAppends: the vendor finds the first call at the start of the second.
func checkAppends(t *testing.T, format string, got [2][]byte) {
	t.Helper()
	first, second := cachePrefix(t, format, withoutMarkers(got[0])), cachePrefix(t, format, withoutMarkers(got[1]))
	require.NotEmpty(t, first)
	assert.Greater(t, len(second), len(first))
	assert.True(t, extends(first, second), "the second call does not start with the first:\n%s\n\n%s",
		strings.Join(first, "\n"), strings.Join(second, "\n"))
}

func TestPromptCache_NativeRoutes(t *testing.T) {
	for _, mode := range []string{"call", "rest", "stream"} {
		t.Run(mode, func(t *testing.T) { checkNativeCache(t, mode, nil, nil) })
	}
}

func TestPromptCache_Settings(t *testing.T) {
	mask := maskFilter()
	filter := func(_ *failoverHarness, llm *models.LLM) { llm.Filters = []*models.Filter{mask} }
	t.Run("guardrail without a finding", func(t *testing.T) {
		quiet := maskFilter()
		quiet.Config["on_detect"] = "log"
		checkNativeCache(t, "call", func(_ *failoverHarness, llm *models.LLM) { llm.Filters = []*models.Filter{quiet} }, nil)
	})
	// The masked text is in both calls: the second must have it masked too.
	t.Run("guardrail that redacts", func(t *testing.T) {
		checkNativeCache(t, "call", filter, func(body string) string { return strings.ReplaceAll(body, "MASKME", "[masked]") })
	})
	t.Run("end-user id", func(t *testing.T) {
		checkNativeCache(t, "call", func(h *failoverHarness, llm *models.LLM) {
			llm.VendorEndUserID = true
			if h != nil {
				h.proxy.endUser = newEndUserHasher(testEndUserKey)
			}
		}, nil)
	})
}

// The bridges write the vendor's body themselves. They must write the same start
// again with the next call, and keep all that the caller's cache depends on.
func TestPromptCache_Bridges(t *testing.T) {
	for _, route := range []struct{ name, path, model string }{
		{"ai", "/ai/primary/v1/chat/completions", ""}, {"unified", "/v1/chat/completions", "primary/"},
	} {
		for _, api := range nativeCacheAPIs {
			if api.format == "responses" {
				continue
			}
			t.Run(route.name+" to "+api.name, func(t *testing.T) {
				model := map[string]string{"anthropic": "claude-x", "google": "gemini-x", "openai": "gpt-4o"}[api.format]
				serve := map[string]http.HandlerFunc{"anthropic": serveClaude("hello"), "google": serveGeminiAnyShape, "openai": serveOpenAIText("ok")}
				h := newFailoverHarness(t, serve[api.format], serveOpenAIText("never"), func(primary, _ *models.LLM) {
					primary.Vendor, primary.DefaultModel, primary.Failover = api.vendor, model, models.LLMFailover{}
				})
				var got [2][]byte
				for i, body := range chatTurns(route.model + model) {
					resp, answer := h.post(route.path, body)
					require.Equal(t, http.StatusOK, resp.StatusCode, string(answer))
					calls := h.primaryVendor.calls()
					require.Len(t, calls, i+1)
					got[i] = calls[i].Body
				}
				checkBridged(t, api.format, got)
				if api.format == "openai" {
					assert.Contains(t, string(got[0]), `"prompt_cache_key":"session-1"`)
				}
			})
		}
		t.Run(route.name+" to Bedrock", func(t *testing.T) {
			h, v := converseHarness(t, false)
			var got [2][]byte
			for i, body := range chatTurns(route.model + "anthropic.claude-3") {
				resp, answer := h.post(route.path, body)
				require.Equal(t, http.StatusOK, resp.StatusCode, string(answer))
				got[i] = v.calls()[i].Body
			}
			checkBridged(t, "converse", got)
		})
	}
	t.Run("anthropic to Bedrock", func(t *testing.T) {
		h, v := converseHarness(t, false)
		var got [2][]byte
		for i, body := range claudeTurns() {
			resp, answer := h.post("/anthropic/primary/v1/messages", body, "x-api-key", h.apiKey)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(answer))
			got[i] = v.calls()[i].Body
			assert.Equal(t, strings.Count(body, `"cache_control"`), strings.Count(string(got[i]), `"cachePoint"`), "a cache point for each marker")
		}
		checkBridged(t, "converse", got)
	})
}

func checkBridged(t *testing.T, format string, got [2][]byte) {
	t.Helper()
	checkAppends(t, format, got)
	all := strings.Join(cachePrefix(t, format, got[0]), "\n")
	for _, part := range []string{"You are an agent.", "Read both files.", "b.go", "a.go", "if a < b && c {}", "package a"} {
		assert.Contains(t, all, part)
	}
}

// The comparison itself: each change that made a vendor miss must fail it, and
// each that did not must pass.
func TestPromptCache_Comparison(t *testing.T) {
	claude, chat, responses, google := claudeTurns()[0], chatTurns("gpt-4o")[0], responsesTurns()[0], googleTurns()[0]
	const required, properties = `"required":["path"],`, `"type":"object",`
	for _, tc := range []struct {
		name, format, body, from, to string
		same                         bool
	}{
		{"Anthropic: schema keys", "anthropic", claude, properties + required, required + properties, true},
		{"Anthropic: escapes", "anthropic", claude, "a < b", `a \u003c b`, true},
		{"Anthropic: user id", "anthropic", claude, `"u-1"`, `"u-2"`, true},
		{"Anthropic: tool input keys", "anthropic", claude, `"path":"b.go","limit":20`, `"limit":20,"path":"b.go"`, false},
		{"Anthropic: merged system", "anthropic", claude, `"},{"type":"text","text":"You are`, `You are`, false},
		{"Anthropic: marker removed", "anthropic", claude, cacheMark1, "", false},
		{"Anthropic: shorter marker", "anthropic", claude, cacheMark1, cacheMark, false},
		{"Anthropic: tools reordered", "anthropic", claude, `"name":"Read","description"`, `"name":"Other","description"`, false},
		{"OpenAI: escapes", "openai", chat, "a < b", `a \u003c b`, true},
		{"OpenAI: safety identifier", "openai", chat, `"u-1"`, `"u-2"`, true},
		{"OpenAI: schema keys", "openai", chat, properties + required, required + properties, false},
		{"OpenAI: cache key dropped", "openai", chat, `"prompt_cache_key":"session-1",`, "", false},
		{"OpenAI: cache key changed", "openai", chat, `session-1`, "session-2", false},
		{"Responses: schema keys", "responses", responses, properties + required, required + properties, false},
		{"Responses: cache key dropped", "responses", responses, `"prompt_cache_key":"session-1",`, "", false},
		{"Gemini: schema keys", "google", google, properties + required, required + properties, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := strings.Replace(tc.body, tc.from, tc.to, 1)
			require.NotEqual(t, tc.body, changed)
			assert.Equal(t, tc.same, slices.Equal(cachePrefix(t, tc.format, []byte(tc.body)), cachePrefix(t, tc.format, []byte(changed))))
		})
	}
	t.Run("a call that does not start with the one before", func(t *testing.T) {
		turns := claudeTurns()
		first, second := cachePrefix(t, "anthropic", withoutMarkers([]byte(turns[0]))), cachePrefix(t, "anthropic", withoutMarkers([]byte(turns[1])))
		assert.True(t, extends(first, second))
		assert.False(t, extends(second, first))
		assert.False(t, extends(first, cachePrefix(t, "anthropic", withoutMarkers([]byte(strings.Replace(turns[1], "package a", "package b", 1))))))
	})
}

// A client that continues a stored response sends the gateway's id of it, which
// the gateway swaps for the vendor's. The rest of the body must stay as it is.
func TestPromptCache_PreviousResponse(t *testing.T) {
	h := newFailoverHarness(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(nativeCacheAPIs[2].answer))
	}, serveOpenAIText("never"), func(primary, _ *models.LLM) { primary.Failover = models.LLMFailover{} })
	turn := strings.Replace(responsesTurns()[0], `"store":false`, `"store":true`, 1)
	resp, answer := h.post("/llm/call/primary/v1/responses", turn)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(answer))
	var first struct{ ID string }
	require.NoError(t, json.Unmarshal(answer, &first))
	require.NotEqual(t, "resp_1", first.ID)
	h.proxy.waitForAnalyzers()

	next := `{"previous_response_id":"` + first.ID + `",` + turn[1:]
	resp, answer = h.post("/llm/call/primary/v1/responses", next)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(answer))
	calls := h.primaryVendor.calls()
	require.Len(t, calls, 2)
	assert.Contains(t, string(calls[1].Body), `"previous_response_id":"resp_1"`)
	assert.Equal(t, strings.Replace(next, first.ID, "resp_1", 1), string(calls[1].Body), "every other byte is the client's")
	assert.Equal(t, cachePrefix(t, "responses", calls[0].Body), cachePrefix(t, "responses", calls[1].Body))
}
