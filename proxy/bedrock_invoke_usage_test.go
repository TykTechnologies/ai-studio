package proxy

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// invokeAnswer is a model's own answer on Bedrock's InvokeModel, any text
// between start and end, and what it is charged. The usages are real ones,
// except for the 1 hour writes and the OpenAI format's cached tokens.
type invokeAnswer struct {
	name                                   string
	start, end                             string
	prompt, response, read, write, write1h int
}

func invokeAnswers() []invokeAnswer {
	const (
		claude  = `{"model":"claude-x","id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"`
		nova    = `{"output":{"message":{"content":[{"text":"`
		mistral = `{"id":"c","object":"chat.completion","model":"mistral-x","choices":[{"index":0,"message":{"role":"assistant","content":"`
	)
	return []invokeAnswer{
		{name: "claude", start: claude, end: `"}],"stop_reason":"end_turn","usage":{"input_tokens":16,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,` +
			`"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0},"output_tokens":13}}`, prompt: 16, response: 13},
		{name: "claude, cached", start: claude, end: `"}],"stop_reason":"end_turn","usage":{"input_tokens":16,"cache_creation_input_tokens":300,"cache_read_input_tokens":1871,` +
			`"cache_creation":{"ephemeral_5m_input_tokens":100,"ephemeral_1h_input_tokens":200},"output_tokens":13}}`,
			prompt: 16, response: 13, read: 1871, write: 300, write1h: 200},
		{name: "nova writes", start: nova, end: `"}],"role":"assistant"}},"stopReason":"end_turn","usage":{"inputTokens":7,"outputTokens":8,"totalTokens":1886,` +
			`"cacheReadInputTokenCount":0,"cacheWriteInputTokenCount":1871}}`, prompt: 7, response: 8, write: 1871},
		{name: "nova reads", start: nova, end: `"}],"role":"assistant"}},"stopReason":"end_turn","usage":{"inputTokens":7,"outputTokens":20,"totalTokens":1898,` +
			`"cacheReadInputTokenCount":1871,"cacheWriteInputTokenCount":0}}`, prompt: 7, response: 20, read: 1871},
		{name: "mistral", start: mistral, end: `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":18,"total_tokens":27}}`,
			prompt: 9, response: 18},
		{name: "openai format, cached", start: mistral, end: `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1880,"completion_tokens":18,"total_tokens":1898,` +
			`"prompt_tokens_details":{"cached_tokens":1871}}}`, prompt: 9, response: 18, read: 1871},
	}
}

func (a invokeAnswer) call() longAnswer {
	return longAnswer{vendor: models.BEDROCK, path: "/model/m/invoke", body: `{"max_tokens":9,"messages":[{"role":"user","content":"hi"}]}`}
}

// cost in dollars, at 2 per million for the input, 10 for the output, 3 and 4
// (1 hour) for cache writes and 1 for cache reads.
func (a invokeAnswer) cost() float64 {
	return float64(2*a.prompt+10*a.response+3*(a.write-a.write1h)+4*a.write1h+a.read) / 1e6
}

func (a invokeAnswer) assertCharged(t *testing.T, h *failoverHarness, status int) {
	t.Helper()
	recs, logs := h.usage()
	require.Len(t, logs, 1)
	assert.Equal(t, status, logs[0].ResponseCode)
	require.Len(t, recs, 1)
	r := recs[0]
	assert.Equal(t, []int{a.prompt, a.response, a.read, a.write, a.write1h},
		[]int{r.PromptTokens, r.ResponseTokens, r.CacheReadPromptTokens, r.CacheWritePromptTokens, r.CacheWrite1hPromptTokens})
	assert.Equal(t, a.prompt+a.response+a.read+a.write, r.TotalTokens)
	assert.Equal(t, "m", r.Name)
	assert.InDelta(t, a.cost(), r.Cost/10000, 1e-9)
}

func (a invokeAnswer) harness(t *testing.T, limit int64, encoding, text string) *failoverHarness {
	h := a.call().harness(t, limit, encoding, compressed(t, encoding, []byte(a.start+text+a.end)))
	require.NoError(t, h.db.Create(&models.ModelPrice{ModelName: "m", Vendor: string(models.BEDROCK),
		CPIT: 2e-6, CPT: 10e-6, CacheWritePT: 3e-6, CacheWrite1hPT: 4e-6, CacheReadPT: 1e-6, Currency: "USD"}).Error)
	return h
}

// spendBudget is a budget that notes what is spent.
type spendBudget struct {
	services.BudgetService
	spent chan float64
}

func (b spendBudget) RecordSpend(_ *models.App, _ *models.LLM, cost float64) { b.spent <- cost }

// The budget and the token rules see the call. Token rules count the input and
// the output, not what comes from the cache.
func TestBedrockInvoke_BudgetAndRateLimit(t *testing.T) {
	t.Parallel()
	for _, a := range invokeAnswers() {
		t.Run(a.name, func(t *testing.T) {
			t.Parallel()
			h := a.harness(t, 0, "", "hello")
			budget := spendBudget{h.service.Budget, make(chan float64, 2)}
			h.service.Budget = budget
			rule := rlRule("tpm", ratelimit.LimitTokens, 5000)
			rl := newTestLimiter(t, true, nil)
			rl.set(h.primary.ID, rule)
			h.proxy.SetRateLimiter(rl)
			resp, _ := a.call().send(t, h, "/llm/rest/primary", "")
			require.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, fmt.Sprint(a.prompt+a.response), resp.Header.Get("X-RateLimit-Tokens-Used"))
			a.assertCharged(t, h, http.StatusOK)
			h.proxy.waitForAnalyzers()
			require.Len(t, budget.spent, 1)
			assert.InDelta(t, a.cost(), <-budget.spent, 1e-9)
			require.Eventually(t, func() bool {
				return rl.lim.Evaluate(context.Background(), []ratelimit.Rule{rule}, ratelimit.Request{}).
					Headers["X-RateLimit-Remaining"] == fmt.Sprint(5000-a.prompt-a.response)
			}, 5*time.Second, 20*time.Millisecond)
		})
	}
}

// A buffered InvokeModel answer is charged from the usage in the model's own
// format, on every route, with and without what reads the answer first, and
// over the limit.
func TestBedrockInvoke_Charged(t *testing.T) {
	t.Parallel()
	const limit = 128 << 10
	for _, a := range invokeAnswers() {
		for name, setUp := range map[string]func(h *failoverHarness){
			"embedded":     func(*failoverHarness) {},
			"microgateway": func(h *failoverHarness) { h.proxy.AddResponseHook(scopedBodyHook{applies: false}) },
			"plugin":       func(h *failoverHarness) { h.proxy.AddResponseHook(scopedBodyHook{applies: true}) },
			"filter":       func(h *failoverHarness) { h.filterResponses(forbiddenResponseGuardrail()) },
		} {
			for _, prefix := range []string{"/llm/rest/primary", "/llm/call/primary"} {
				for _, encoding := range []string{"", "gzip", "br"} {
					for size, text := range map[string]string{"small": "hello", "large": strings.Repeat("word ", 1<<17)} {
						t.Run(strings.Join([]string{a.name, name, prefix, encoding, size}, "/"), func(t *testing.T) {
							t.Parallel()
							h := a.harness(t, limit, encoding, text)
							setUp(h)
							resp, got := a.call().send(t, h, prefix, encoding)
							if size == "large" && (name == "plugin" || name == "filter") {
								assertRefusedAsTooLarge(t, resp, got)
								a.assertCharged(t, h, http.StatusBadRequest)
								return
							}
							require.Equal(t, http.StatusOK, resp.StatusCode, "%.200s", got)
							a.assertCharged(t, h, http.StatusOK)
						})
					}
				}
			}
		}
	}
}
