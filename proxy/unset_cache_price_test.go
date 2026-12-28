package proxy

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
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
	)
	claude := invokeAnswer{prompt: 16, response: 13, read: 1871, write: 300, write1h: 200,
		start: `{"model":"m","id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"`,
		end:   `"}],"stop_reason":"end_turn","usage":{` + cached + `,"output_tokens":13}}`}
	buffered("anthropic", claude, longAnswer{vendor: models.ANTHROPIC, path: "/v1/messages", body: `{"model":"m",` + messages})
	streamed("anthropic stream", claude, streamedCall{vendor: models.ANTHROPIC, path: "/v1/messages",
		body: `{"model":"m",` + messages, open: `{"model":"m","stream":true,` + messages},
		"event: message_start\ndata: "+start+"\n\nevent: content_block_delta\ndata: "+text+"\n\nevent: message_delta\ndata: "+delta+"\n\nevent: message_stop\ndata: "+stop+"\n\n")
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
