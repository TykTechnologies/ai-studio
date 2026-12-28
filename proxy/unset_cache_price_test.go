package proxy

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/switches"
)

// A cache price of 0 is not set: a cache write or read then costs what input
// does, and a 1 hour write what another write does. No prompt count changes
// with it. A model without any price costs nothing.
func TestUnsetCachePrice_BillsAtInputPrice(t *testing.T) {
	t.Parallel()
	type call struct {
		usage   invokeAnswer
		vendor  models.Vendor
		harness func(t *testing.T) *failoverHarness
		send    func(t *testing.T, h *failoverHarness)
	}
	calls := map[string]call{}
	buffered := func(name string, a invokeAnswer, l longAnswer) {
		for _, prefix := range []string{"/llm/rest/primary", "/llm/call/primary"} {
			calls[name+prefix] = call{a, l.vendor,
				func(t *testing.T) *failoverHarness { return l.harness(t, 0, "", []byte(a.start+"hello"+a.end)) },
				func(t *testing.T, h *failoverHarness) {
					resp, body := l.send(t, h, prefix, "")
					require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
				}}
		}
	}
	streamed := func(name string, a invokeAnswer, c streamedCall, body string) {
		for _, prefix := range []string{"/llm/rest/primary", "/llm/stream/primary"} {
			calls[name+prefix] = call{a, c.vendor,
				func(t *testing.T) *failoverHarness { return c.harness(t, c.answers(t, "", body)) },
				func(t *testing.T, h *failoverHarness) {
					body := c.body
					if prefix == "/llm/stream/primary" {
						body = c.open
					}
					resp, got := c.send(t, h, prefix, body)
					require.Equal(t, http.StatusOK, resp.StatusCode, "%s", got)
				}}
		}
	}
	for _, a := range invokeAnswers() {
		buffered("bedrock, "+a.name, a, a.call())
	}
	const (
		messages = `"max_tokens":9,"messages":[{"role":"user","content":"hi"}]}`
		cached   = `"input_tokens":16,"cache_creation_input_tokens":300,"cache_read_input_tokens":1871,` +
			`"cache_creation":{"ephemeral_5m_input_tokens":100,"ephemeral_1h_input_tokens":200}`
		start = `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"usage":{` + cached + `,"output_tokens":1}}}`
		text  = `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}`
		delta = `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":13}}`
		stop  = `{"type":"message_stop"}`

		openAIUsage = `{"prompt_tokens":1880,"completion_tokens":18,"total_tokens":1898,"prompt_tokens_details":{"cached_tokens":1871}}`
	)
	claude := invokeAnswer{prompt: 16, response: 13, read: 1871, write: 300, write1h: 200,
		start: `{"model":"m","id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"`,
		end:   `"}],"stop_reason":"end_turn","usage":{` + cached + `,"output_tokens":13}}`}
	buffered("anthropic", claude, longAnswer{vendor: models.ANTHROPIC, path: "/v1/messages", body: `{"model":"m",` + messages})
	streamed("anthropic stream", claude, streamedCall{vendor: models.ANTHROPIC, path: "/v1/messages",
		body: `{"model":"m",` + messages, open: `{"model":"m","stream":true,` + messages},
		"event: message_start\ndata: "+start+"\n\nevent: content_block_delta\ndata: "+text+"\n\nevent: message_delta\ndata: "+delta+"\n\nevent: message_stop\ndata: "+stop+"\n\n")
	openAI := invokeAnswer{prompt: 9, response: 18, read: 1871,
		start: `{"id":"c","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"`,
		end:   `"},"finish_reason":"stop"}],"usage":` + openAIUsage + `}`}
	for _, v := range []models.Vendor{models.OPENAI, models.OLLAMA} {
		buffered(string(v), openAI, longAnswer{vendor: v, path: "/v1/chat/completions", body: `{"model":"m",` + messages})
		streamed(string(v)+" stream", openAI, streamedCall{vendor: v, path: "/v1/chat/completions",
			body: `{"model":"m","stream":true,"Stream":false,` + messages, open: `{"model":"m","stream":true,` + messages},
			`data: {"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":"stop"}]}`+"\n\n"+
				`data: {"id":"c","object":"chat.completion.chunk","model":"m","choices":[],"usage":`+openAIUsage+"}\n\ndata: [DONE]\n\n")
	}
	invoke := streamedCall{vendor: models.BEDROCK, path: "/model/m/invoke-with-response-stream", body: `{` + messages, open: `{` + messages}
	streamed("bedrock stream, claude", claude, invoke,
		string(invokeChunk(t, start))+string(invokeChunk(t, text))+string(invokeChunk(t, delta))+string(invokeChunk(t, stop)))
	streamed("bedrock stream, nova", invokeAnswer{prompt: 4, response: 3, read: 1871}, invoke,
		string(invokeChunk(t, `{"contentBlockDelta":{"delta":{"text":"hello"},"contentBlockIndex":0}}`))+
			string(invokeChunk(t, `{"metadata":{"usage":{"inputTokens":4,"outputTokens":3,"cacheReadInputTokenCount":1871,"cacheWriteInputTokenCount":0}}}`)))
	streamed("bedrock stream, openai format", invokeAnswer{prompt: 4, response: 3, read: 1871, write: 20}, invoke,
		string(invokeChunk(t, `{"choices":[{"index":0,"delta":{"content":"hello"}}]}`))+
			string(invokeChunk(t, `{"choices":[],"usage":{"prompt_tokens":1895,"completion_tokens":3,"total_tokens":1898,`+
				`"prompt_tokens_details":{"cached_tokens":1871,"cache_write_tokens":20}}}`)))

	// Per million tokens: input 2, output 10, cache writes 3, 1 hour writes 4, reads 1.
	prices := map[string]struct {
		price models.ModelPrice
		cost  func(a invokeAnswer) int
	}{
		"all set": {models.ModelPrice{CPIT: 2e-6, CPT: 10e-6, CacheWritePT: 3e-6, CacheWrite1hPT: 4e-6, CacheReadPT: 1e-6},
			func(a invokeAnswer) int {
				return 2*a.prompt + 10*a.response + 3*(a.write-a.write1h) + 4*a.write1h + a.read
			}},
		"input and output": {models.ModelPrice{CPIT: 2e-6, CPT: 10e-6},
			func(a invokeAnswer) int { return 2*(a.prompt+a.write+a.read) + 10*a.response }},
		"no 1 hour price": {models.ModelPrice{CPIT: 2e-6, CPT: 10e-6, CacheWritePT: 3e-6, CacheReadPT: 1e-6},
			func(a invokeAnswer) int { return 2*a.prompt + 10*a.response + 3*a.write + a.read }},
		"none": {models.ModelPrice{}, func(invokeAnswer) int { return 0 }},
	}
	for callName, c := range calls {
		for priceName, p := range prices {
			t.Run(callName+"/"+priceName, func(t *testing.T) {
				t.Parallel()
				h := c.harness(t)
				price := p.price
				price.ModelName, price.Vendor, price.Currency = "m", string(c.vendor), "USD"
				require.NoError(t, h.db.Create(&price).Error)
				c.send(t, h)
				recs, _ := h.usage()
				require.Len(t, recs, 1)
				r, a := recs[0], c.usage
				assert.Equal(t, []int{a.prompt, a.response, a.read, a.write, a.write1h},
					[]int{r.PromptTokens, r.ResponseTokens, r.CacheReadPromptTokens, r.CacheWritePromptTokens, r.CacheWrite1hPromptTokens})
				assert.InDelta(t, float64(p.cost(a))/1e6, r.Cost/10000, 1e-9)
			})
		}
	}
}

// Every vendor's answer formats, buffered and streamed: without a cache price
// the cached tokens cost what input does, once, whether the vendor counts them
// in its input or apart. A token rule counts the input as the vendor reports
// it, so cached tokens only where they are in it; on Bedrock they never are.
// Bedrock's streams are in TestUnsetCachePrice_BillsAtInputPrice.
func TestCachedTokens_ChargedOnceInEveryFormat(t *testing.T) {
	const (
		chat       = `"usage":{"prompt_tokens":1900,"completion_tokens":18,"total_tokens":1918,"prompt_tokens_details":{"cached_tokens":1871,"cache_write_tokens":20}}`
		input      = `"usage":{"input_tokens":1900,"output_tokens":18,"total_tokens":1918,"input_tokens_details":{"cached_tokens":1871,"cache_write_tokens":20}}`
		gemini     = `"usageMetadata":{"promptTokenCount":1900,"cachedContentTokenCount":1891,"candidatesTokenCount":10,"thoughtsTokenCount":8,"totalTokenCount":1918}`
		apart      = `"usage":{"input_tokens":9,"output_tokens":18,"cache_read_input_tokens":1871,"cache_creation_input_tokens":20}`
		candidates = `"candidates":[{"content":{"parts":[{"text":"hi"}]},"finishReason":"STOP"}],"modelVersion":"m"`
		generate   = "/v1beta/models/m:generateContent"
		vertex     = "/v1/projects/p/locations/l/publishers/google/models/m:"
		answers    = `"answers":[{"type":"predicate","name":"a","probability":1.0}]`
	)
	sse := func(events ...string) string { return "data: " + strings.Join(events, "\n\ndata: ") + "\n\n" }
	type shape struct {
		name         string
		vendor       models.Vendor
		path, body   string
		stream       bool
		rateLimited  int
		cachedTokens int
	}
	const all, uncached = 1900 + 18, 9 + 18
	shapes := []shape{
		{"messages", models.ANTHROPIC, "/v1/messages", `{"model":"m","content":[],` + apart + `}`, false, uncached, 1891},
		{"messages", models.ANTHROPIC, "/v1/messages", sse(`{"type":"message_start","message":{"model":"m",`+apart+`}}`,
			`{"type":"message_delta","delta":{},"usage":{"output_tokens":18}}`), true, uncached, 1891},
		{"generateContent", models.GOOGLEAI, generate, `{` + candidates + `,` + gemini + `}`, false, all, 1891},
		{"generateContent, sse", models.GOOGLEAI, generate, sse(`{`+candidates+`}`, `{`+candidates+`,`+gemini+`}`), true, all, 1891},
		{"generateContent, array", models.GOOGLEAI, generate, `[{` + candidates + `},{` + candidates + `,` + gemini + `}]`, true, all, 1891},
		{"generateContent", models.VERTEX, vertex + "generateContent", `{` + candidates + `,` + gemini + `}`, false, all, 1891},
		{"generateContent", models.VERTEX, vertex + "streamGenerateContent", sse(`{` + candidates + `,` + gemini + `}`), true, all, 1891},
		{"converse", models.BEDROCK, "/model/m/converse",
			`{"output":{},"usage":{"inputTokens":9,"outputTokens":18,"totalTokens":1918,"cacheReadInputTokens":1871,"cacheWriteInputTokens":20}}`, false, uncached, 1891},
		{"invoke, claude", models.BEDROCK, "/model/m/invoke", `{"content":[],` + apart + `}`, false, uncached, 1891},
		{"invoke, nova", models.BEDROCK, "/model/m/invoke",
			`{"output":{},"usage":{"inputTokens":9,"outputTokens":18,"cacheReadInputTokenCount":1871,"cacheWriteInputTokenCount":20}}`, false, uncached, 1891},
		{"invoke, openai", models.BEDROCK, "/model/m/invoke", `{"choices":[],` + chat + `}`, false, uncached, 1891},
		{"responses", models.BEDROCK, "/openai/v1/responses", `{"output":[],` + input + `}`, false, uncached, 1891},
		{"decisions", models.SYSTEMONE, "/v1/decisions", `{"model":"m",` + answers + `,` + input + `}`, false, all, 1891},
	}
	// The vendors whose answers the OpenAI parser reads, whatever server is
	// behind them.
	for _, v := range []models.Vendor{models.OPENAI, models.OLLAMA} {
		shapes = append(shapes,
			shape{"chat", v, "/v1/chat/completions", `{"model":"m","choices":[],` + chat + `}`, false, all, 1891},
			shape{"chat, other base path", v, "/api/openai/chat/completions", `{"model":"m","choices":[],` + chat + `}`, false, all, 1891},
			shape{"chat", v, "/v1/chat/completions", sse(`{"model":"m","choices":[]}`, `{"model":"m","choices":[],`+chat+`}`, "[DONE]"), true, all, 1891},
			shape{"responses", v, "/v1/responses", `{"id":"resp_1","status":"completed","model":"m",` + input + `}`, false, all, 1891},
			shape{"responses", v, "/v1/responses", sse(`{"type":"response.completed","response":{"id":"resp_1","status":"completed","model":"m",` + input + `}}`), true, all, 1891},
			shape{"embeddings", v, "/v1/embeddings", `{"model":"m",` + chat + `}`, false, all, 1891},
			shape{"another endpoint", v, "/v1/other", `{"model":"m",` + input + `}`, false, all, 1891},
			shape{"decisions", v, "/v1/decisions", `{"model":"m",` + answers + `,` + input + `}`, false, all, 1891})
	}
	// These report no cached tokens; a count in the answer is not read.
	shapes = append(shapes,
		shape{"native", models.OLLAMA, "/api/chat", `{"model":"m","done":true,"prompt_eval_count":1900,"eval_count":18}`, false, all, 0},
		shape{"native", models.OLLAMA, "/api/chat", `{"model":"m","done":false}` + "\n" + `{"model":"m","done":true,"prompt_eval_count":1900,"eval_count":18}`, true, all, 0})

	seen := map[models.Vendor]bool{models.HUGGINGFACE: true, models.MOCK_VENDOR: true} // estimates, and a test vendor
	for _, s := range shapes {
		seen[s.vendor] = true
		t.Run(fmt.Sprintf("%s %s, stream=%v", s.vendor, s.name, s.stream), func(t *testing.T) {
			vendor := switches.VendorMap[s.vendor]()
			llm, app := &models.LLM{ID: 1, Vendor: s.vendor}, &models.App{ID: 1}
			r := httptest.NewRequest(http.MethodPost, s.path, nil)
			var usage models.ITokenResponse
			var err error
			if s.stream {
				_, _, usage, err = vendor.AnalyzeStreamingResponse(llm, app, http.StatusOK, []byte(s.body), r, nil)
			} else {
				_, _, usage, err = vendor.AnalyzeResponse(llm, app, http.StatusOK, []byte(s.body), r)
			}
			require.NoError(t, err)
			require.NotNil(t, usage)
			svc := new(MockService)
			svc.On("GetModelPriceByModelNameAndVendor", "m", string(s.vendor)).
				Return(&models.ModelPrice{ModelName: "m", Vendor: string(s.vendor), CPIT: 2e-6, CPT: 10e-6, Currency: "USD"}, nil)
			rec := buildChatRecordFor(svc, llm, app, usage, "m", time.Now())
			assert.Equal(t, s.cachedTokens, rec.CacheReadPromptTokens+rec.CacheWritePromptTokens)
			assert.Equal(t, 1900-s.cachedTokens, rec.PromptTokens)
			assert.Equal(t, 1918, rec.TotalTokens)
			assert.InDelta(t, (2*1900+10*18)/1e6, rec.Cost/10000, 1e-9, "1900 tokens of input, cached or not, and 18 of output")
			assert.Equal(t, s.rateLimited, rateLimitTokens(rec))
		})
	}
	for v := range switches.VendorMap {
		assert.True(t, seen[v], "%s has no answer format here", v)
	}
}
