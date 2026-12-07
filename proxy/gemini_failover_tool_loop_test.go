package proxy

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gosimple/slug"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms/googleai"
	bedrockVendor "github.com/TykTechnologies/midsommar/v2/vendors/bedrock"
)

// TAS-61: a Gemini 3 tool loop that fails over mid-loop and back. Turn 1 is
// served by Vertex, whose signed tool call ID comes back through the driver at
// its real size; turn 2 fails over to another vendor, which must see short,
// paired, valid IDs and never the signature; turn 3 is served by Vertex again
// with a history mixing Gemini-signed and other vendors' IDs, and must not be
// refused for a missing signature.

// realisticSignature is the size of a real Gemini 3 thought signature (about
// 600 base64 characters), so the signed tool call ID is 700-900 characters.
var realisticSignature = func() string {
	b := make([]byte, 441)
	for i := range b {
		b[i] = byte(i * 37)
	}
	return base64.StdEncoding.EncodeToString(b)
}()

// switchableVertex is a Gemini 3 Vertex fake that can be taken down (503).
// Up, it answers a first turn with two parallel calls, the first signed with
// realisticSignature, and refuses (400, as Gemini 3 does) a later turn whose
// model turns' first function call carries no signature.
type switchableVertex struct {
	down   atomic.Bool
	mu     sync.Mutex
	bodies []string
}

func (v *switchableVertex) handler(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	if v.down.Load() {
		serveStatus(http.StatusServiceUnavailable)(w, r)
		return
	}
	v.mu.Lock()
	v.bodies = append(v.bodies, string(raw))
	v.mu.Unlock()

	var req struct {
		Contents []struct {
			Role  string           `json:"role"`
			Parts []map[string]any `json:"parts"`
		} `json:"contents"`
	}
	_ = json.Unmarshal(raw, &req)
	w.Header().Set("Content-Type", "application/json")
	usage := `"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7}`
	if len(req.Contents) == 1 {
		_, _ = w.Write([]byte(`[{"candidates":[{"content":{"role":"model","parts":[` +
			`{"functionCall":{"name":"get_time","args":{"zone":"UTC"}},"thoughtSignature":"` + realisticSignature + `"},` +
			`{"functionCall":{"name":"get_weather","args":{"city":"Paris"}}}]},"finishReason":1}],` + usage + `}]`))
		return
	}
	for _, c := range req.Contents {
		if c.Role != "model" {
			continue
		}
		for _, p := range c.Parts {
			if _, ok := p["functionCall"]; ok {
				if sig, _ := p["thoughtSignature"].(string); sig == "" {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":{"code":400,"message":"Function call is missing a thought_signature in functionCall parts.","status":"INVALID_ARGUMENT"}}`))
					return
				}
				break // only the first call of a turn is signed
			}
		}
	}
	_, _ = w.Write([]byte(`[{"candidates":[{"content":{"role":"model","parts":[{"text":"from vertex"}]},"finishReason":1}],` + usage + `}]`))
}

func (v *switchableVertex) last(t *testing.T) string {
	t.Helper()
	v.mu.Lock()
	defer v.mu.Unlock()
	require.NotEmpty(t, v.bodies)
	return v.bodies[len(v.bodies)-1]
}

// failoverFallback is one vendor a Vertex primary fails over to: how the LLM
// is configured, what it answers, and the shape its tool call IDs must have.
type failoverFallback struct {
	vendor models.Vendor
	model  string
	serve  func(t *testing.T) http.HandlerFunc
	// maxID and idPattern are the vendor's limits for a tool call ID.
	maxID     int
	idPattern *regexp.Regexp
	// otherID is a tool call ID this vendor itself would hand out, for the
	// mixed history of the turn that fails back.
	otherID string
	// text is what the fake answers.
	text string
}

var toolIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

var failoverFallbacks = []failoverFallback{
	// OpenAI's live limit is 64 (checked against gpt-4o and gpt-5.5).
	{vendor: models.OPENAI, model: "gpt-4o", maxID: 64, idPattern: regexp.MustCompile(`^.+$`), otherID: "call_Xy12AbCdEf", text: "from fallback",
		serve: func(*testing.T) http.HandlerFunc { return serveOpenAIText("from fallback") }},
	{vendor: models.ANTHROPIC, model: "claude-sonnet-5", maxID: 64, idPattern: toolIDPattern, otherID: "toolu_01AbCdEfGh", text: "This is a test!",
		serve: serveAnthropicAnyPath},
	{vendor: models.BEDROCK, model: "anthropic.claude-3", maxID: 64, idPattern: toolIDPattern, otherID: "tooluse_AbCdEfGh01", text: "from fallback",
		serve: serveBedrockConverseText},
}

// serveAnthropicAnyPath is serveAnthropic for an LLM whose endpoint is the
// fake's root, whatever path the driver appends.
func serveAnthropicAnyPath(t *testing.T) http.HandlerFunc {
	inner := serveAnthropic(t)
	return func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = "/v1/messages"
		inner(w, r)
	}
}

// serveBedrockConverseText answers Converse and ConverseStream with text.
func serveBedrockConverseText(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/converse-stream") {
			w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
			var s []byte
			s = append(s, bedrockFrame(t, "messageStart", map[string]any{"role": "assistant"})...)
			s = append(s, bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": "from fallback"}})...)
			s = append(s, bedrockFrame(t, "contentBlockStop", map[string]any{"contentBlockIndex": 0})...)
			s = append(s, bedrockFrame(t, "messageStop", map[string]any{"stopReason": "end_turn"})...)
			s = append(s, bedrockFrame(t, "metadata", map[string]any{"usage": map[string]any{"inputTokens": 10, "outputTokens": 5, "totalTokens": 15}})...)
			_, _ = w.Write(s)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"output":{"message":{"role":"assistant","content":[{"text":"from fallback"}]}},"stopReason":"end_turn",` +
			`"usage":{"inputTokens":10,"outputTokens":5,"totalTokens":15},"metrics":{"latencyMs":1}}`))
	}
}

// configureFallback points llm at the fake fallback vendor at url.
func configureFallback(t *testing.T, llm *models.LLM, fb failoverFallback, url string) {
	llm.Vendor = fb.vendor
	llm.APIEndpoint = url
	llm.DefaultModel = fb.model
	if fb.vendor == models.BEDROCK {
		llm.Metadata = models.JSONMap{"aws_access_key_id": "AKIDTEST", "aws_secret_access_key": "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "aws_region": "us-east-1"}
	}
}

// configureVertexPrimary makes llm a Gemini 3 Vertex LLM served at url.
func configureVertexPrimary(llm *models.LLM, url string) {
	llm.Vendor = models.VERTEX
	llm.APIKey = vertexTestToken
	llm.APIEndpoint = url + vertexEndpointSuffix
	llm.DefaultModel = "gemini-3.5-flash"
}

// toolLoopRig is a live proxy with a Vertex primary that fails over to one
// fallback LLM, reached on one surface.
type toolLoopRig struct {
	vertex   *switchableVertex
	fallback *capturingVendor
	post     func(body string) (*http.Response, []byte)
	model    string // the request's model field
	served   string // hdrServedLLM of the fallback
}

func newDirectToolLoopRig(t *testing.T, fb failoverFallback, path, model string) *toolLoopRig {
	rig := &toolLoopRig{vertex: &switchableVertex{}, model: model, served: "fallback"}
	rig.fallback = &capturingVendor{serve: fb.serve(t)}
	h := newFailoverHarness(t, rig.vertex.handler, rig.fallback.handler, func(primary, fallback *models.LLM) {
		// The harness has pointed both LLMs at their fakes already.
		configureFallback(t, fallback, fb, fallback.APIEndpoint)
		configureVertexPrimary(primary, primary.APIEndpoint)
		primary.Failover = models.LLMFailover{Targets: []models.LLMFailoverTarget{{LLMID: fallback.ID, Model: fb.model}}}
	})
	if fb.vendor == models.BEDROCK {
		bedrockVendor.InvalidateClientCache(h.fallback.ID)
		t.Cleanup(func() { bedrockVendor.InvalidateClientCache(h.fallback.ID) })
	}
	rig.post = func(body string) (*http.Response, []byte) { return h.post(path, body) }
	return rig
}

// newRouterToolLoopRig serves the Vertex primary as route "big" of Model
// Router "smart"; it fails over to Spare, which the router cannot reach.
func newRouterToolLoopRig(t *testing.T, fb failoverFallback) *toolLoopRig {
	rig := &toolLoopRig{vertex: &switchableVertex{}, model: "smart/big"}
	rig.fallback = &capturingVendor{serve: fb.serve(t)}
	h := newRouterHarness(t, routerHarnessOpts{grantRouter: true, mutate: func(h *routerHarness) {
		h.bigV.server.Config.Handler = http.HandlerFunc(rig.vertex.handler)
		h.spareV.server.Config.Handler = http.HandlerFunc(rig.fallback.handler)
		configureVertexPrimary(h.big, h.bigV.server.URL)
		configureFallback(t, h.spare, fb, h.spareV.server.URL)
		h.big.Failover = models.LLMFailover{Targets: []models.LLMFailoverTarget{{LLMID: h.spare.ID, Model: fb.model}}}
		require.NoError(t, h.db.Save(h.big).Error)
		require.NoError(t, h.db.Save(h.spare).Error)
		rt := h.resolver.routes["big"]
		rt.model = "gemini-3.5-flash"
		h.resolver.routes["big"] = rt
	}})
	rig.served = slug.Make(h.spare.Name)
	rig.post = func(body string) (*http.Response, []byte) {
		return h.do(http.MethodPost, "/v1/chat/completions", body)
	}
	return rig
}

// toolIDs returns the tool call IDs of a vendor request body, as the calls'
// IDs and the results' IDs in the order they appear.
func toolIDs(t *testing.T, body []byte) (calls, results []string) {
	t.Helper()
	var doc any
	require.NoError(t, json.Unmarshal(body, &doc), string(body))
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if id, ok := v["id"].(string); ok && (v["type"] == "function" || v["type"] == "tool_use") {
				calls = append(calls, id) // OpenAI tool_calls[], Anthropic tool_use
			}
			if tu, ok := v["toolUse"].(map[string]any); ok {
				if id, ok := tu["toolUseId"].(string); ok {
					calls = append(calls, id) // Bedrock
				}
			}
			for _, k := range []string{"tool_call_id", "tool_use_id"} {
				if id, ok := v[k].(string); ok {
					results = append(results, id)
				}
			}
			if tr, ok := v["toolResult"].(map[string]any); ok {
				if id, ok := tr["toolUseId"].(string); ok {
					results = append(results, id)
				}
			}
			for k, c := range v {
				if k == "toolUse" || k == "toolResult" {
					continue
				}
				walk(c)
			}
		case []any:
			for _, c := range v {
				walk(c)
			}
		}
	}
	walk(doc)
	return calls, results
}

// assistantText is the assistant text of an OpenAI-shaped completion, the
// stream's deltas joined.
func assistantText(t *testing.T, out []byte, stream bool) string {
	t.Helper()
	if !stream {
		var c struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		require.NoError(t, json.Unmarshal(out, &c), string(out))
		require.NotEmpty(t, c.Choices, string(out))
		return c.Choices[0].Message.Content
	}
	var b strings.Builder
	for _, line := range strings.Split(string(out), "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok || data == "[DONE]" {
			continue
		}
		var c struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		require.NoError(t, json.Unmarshal([]byte(data), &c), data)
		for _, ch := range c.Choices {
			b.WriteString(ch.Delta.Content)
		}
	}
	return b.String()
}

func withStream(body string, stream bool) string {
	if !stream {
		return body
	}
	return strings.Replace(body, `{"model":`, `{"stream":true,"model":`, 1)
}

// runToolLoopFailover runs the three turns on rig.
func runToolLoopFailover(t *testing.T, rig *toolLoopRig, fb failoverFallback, stream bool) {
	t.Helper()
	model := `{"model":"` + rig.model + `",`

	// Turn 1: Vertex answers with two parallel calls; the first one's ID
	// carries the real-size signature, through the driver.
	resp, out := rig.post(withStream(model+`"messages":[{"role":"user","content":"time and weather?"}],`+gemini3Tools+`}`, stream))
	require.Equal(t, http.StatusOK, resp.StatusCode, string(out))
	calls := turnOneCalls(t, out, stream)
	require.Len(t, calls, 2, string(out))
	signedID := calls[0].ID
	assert.GreaterOrEqual(t, len(signedID), 700, "a real signature makes a 700-900 character ID")
	assert.LessOrEqual(t, len(signedID), 900)
	sig, ok := googleai.DecodeSignatureID(signedID)
	require.True(t, ok, signedID)
	assert.Equal(t, realisticSignature, sig)
	plainID := calls[1].ID
	echoed, err := json.Marshal(calls)
	require.NoError(t, err)
	history := `{"role":"user","content":"time and weather?"},` +
		`{"role":"assistant","content":null,"tool_calls":` + string(echoed) + `},` +
		`{"role":"tool","tool_call_id":"` + signedID + `","content":"12:00"},` +
		`{"role":"tool","tool_call_id":"` + plainID + `","content":"sunny"}`

	// Turn 2: Vertex is down; the fallback serves the turn and sees short,
	// paired IDs within its limits and no trace of the signature.
	rig.vertex.down.Store(true)
	resp, out = rig.post(withStream(model+`"messages":[`+history+`],`+gemini3Tools+`}`, stream))
	require.Equal(t, http.StatusOK, resp.StatusCode, string(out))
	assert.Equal(t, fb.text, assistantText(t, out, stream))
	assert.Equal(t, rig.served, resp.Header.Get(hdrServedLLM))

	rig.fallback.mu.Lock()
	require.Len(t, rig.fallback.bodies, 1)
	sent := rig.fallback.bodies[0]
	rig.fallback.mu.Unlock()
	assert.NotContains(t, string(sent), googleai.ThoughtSignatureArg, "the reserved key never reaches another vendor")
	assert.NotContains(t, string(sent), base64.RawURLEncoding.EncodeToString([]byte(realisticSignature)), "nor the signature")
	assert.NotContains(t, string(sent), realisticSignature)
	sentCalls, sentResults := toolIDs(t, sent)
	short := googleai.ShortSignatureID(signedID)
	assert.Equal(t, []string{short, plainID}, sentCalls, "calls keep their order, the signed one shortened")
	assert.Equal(t, sentCalls, sentResults, "each result still pairs with its call")
	for _, id := range sentCalls {
		assert.LessOrEqual(t, len(id), fb.maxID, id)
		assert.Regexp(t, fb.idPattern, id)
	}

	// Turn 3: Vertex is back; the history now also holds a call with the
	// fallback vendor's own ID and no signature. Vertex serves it: the
	// signed call gets its signature back, the other turn the placeholder.
	rig.vertex.down.Store(false)
	mixed := history + `,{"role":"assistant","content":"checking","tool_calls":[{"id":"` + fb.otherID + `","type":"function",` +
		`"function":{"name":"get_time","arguments":"{\"zone\":\"CET\"}"}}]},` +
		`{"role":"tool","tool_call_id":"` + fb.otherID + `","content":"13:00"},{"role":"user","content":"and now?"}`
	resp, out = rig.post(withStream(model+`"messages":[`+mixed+`],`+gemini3Tools+`}`, stream))
	require.Equal(t, http.StatusOK, resp.StatusCode, string(out))
	assert.Equal(t, "from vertex", assistantText(t, out, stream))
	assert.NotEqual(t, rig.served, resp.Header.Get(hdrServedLLM), "served by the primary again")

	got := rig.vertex.last(t)
	assert.NotContains(t, got, googleai.ThoughtSignatureArg)
	var req struct {
		Contents []struct {
			Role  string           `json:"role"`
			Parts []map[string]any `json:"parts"`
		} `json:"contents"`
	}
	require.NoError(t, json.Unmarshal([]byte(got), &req), got)
	var firstSigs []string
	for _, c := range req.Contents {
		if c.Role != "model" {
			continue
		}
		for _, p := range c.Parts {
			if _, ok := p["functionCall"]; ok {
				s, _ := p["thoughtSignature"].(string)
				firstSigs = append(firstSigs, s)
				break
			}
		}
	}
	assert.Equal(t, []string{realisticSignature, placeholderThoughtSignature}, firstSigs,
		"the Gemini turn gets its own signature back, the other vendor's turn the placeholder")
}

func TestGemini3ToolLoop_FailoverAndBack(t *testing.T) {
	t.Parallel()
	for _, fb := range failoverFallbacks {
		for _, surface := range []string{"ai", "v1"} {
			for _, stream := range []bool{false, true} {
				name := fmt.Sprintf("%s/%s/stream=%v", fb.vendor, surface, stream)
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					var rig *toolLoopRig
					if surface == "ai" {
						rig = newDirectToolLoopRig(t, fb, "/ai/primary/v1/chat/completions", "gemini-3.5-flash")
					} else {
						rig = newDirectToolLoopRig(t, fb, "/v1/chat/completions", "primary/gemini-3.5-flash")
					}
					runToolLoopFailover(t, rig, fb, stream)
				})
			}
		}
	}
}

func TestGemini3ToolLoop_FailoverAndBackThroughAModelRouter(t *testing.T) {
	t.Parallel()
	for _, fb := range failoverFallbacks {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%v", fb.vendor, stream), func(t *testing.T) {
				t.Parallel()
				runToolLoopFailover(t, newRouterToolLoopRig(t, fb), fb, stream)
			})
		}
	}
}
