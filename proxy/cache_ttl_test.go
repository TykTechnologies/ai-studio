package proxy

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/responses"
	openaiVendor "github.com/TykTechnologies/midsommar/v2/vendors/openai"
)

// Prices for the 1 hour cache write tests, per token: a 5 minute write at
// 1.25x input, a 1 hour write at 2x.
const (
	ttlCPT, ttlCPIT          = 0.000015, 0.000003
	ttlWritePT, ttlWrite1hPT = 0.00000375, 0.000006
	ttlReadPT                = 0.0000003
	ttlPrompt, ttlResponse   = 11, 7
	ttlRead                  = 3
	ttlWrite5m, ttlWrite1h   = 40000, 60000
	ttlWrite                 = ttlWrite5m + ttlWrite1h
	converseAnswerWithTTLs   = `{"output":{"message":{"role":"assistant","content":[{"text":"Hello"}]}},"stopReason":"end_turn",` + `"usage":{"inputTokens":11,"outputTokens":7,"totalTokens":100021,"cacheReadInputTokens":3,"cacheWriteInputTokens":100000,` + `"cacheDetails":[{"inputTokens":60000,"ttl":"1h"},{"inputTokens":40000,"ttl":"5m"}]}}`
	ttlCostWith1hPrice       = (ttlResponse*ttlCPT + ttlPrompt*ttlCPIT + ttlWrite5m*ttlWritePT + ttlWrite1h*ttlWrite1hPT + ttlRead*ttlReadPT) * 10000
	ttlCostWithout1hPrice    = (ttlResponse*ttlCPT + ttlPrompt*ttlCPIT + ttlWrite*ttlWritePT + ttlRead*ttlReadPT) * 10000
)

// bedrockStreamWithTTLs is a Converse stream whose metadata splits the cache
// writes by TTL, as converseAnswerWithTTLs does.
func bedrockStreamWithTTLs(t *testing.T) []byte {
	var s []byte
	s = append(s, bedrockFrame(t, "messageStart", map[string]any{"role": "assistant"})...)
	s = append(s, bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": "Hello"}})...)
	s = append(s, bedrockFrame(t, "contentBlockStop", map[string]any{"contentBlockIndex": 0})...)
	s = append(s, bedrockFrame(t, "messageStop", map[string]any{"stopReason": "end_turn"})...)
	s = append(s, bedrockFrame(t, "metadata", map[string]any{"usage": map[string]any{
		"inputTokens": ttlPrompt, "outputTokens": ttlResponse, "totalTokens": ttlPrompt + ttlResponse + ttlWrite + ttlRead,
		"cacheReadInputTokens": ttlRead, "cacheWriteInputTokens": ttlWrite,
		"cacheDetails": []map[string]any{{"inputTokens": ttlWrite1h, "ttl": "1h"}, {"inputTokens": ttlWrite5m, "ttl": "5m"}},
	}})...)
	return s
}

func ttlHarness(t *testing.T, write1hPT float64) (*failoverHarness, *converseVendor) {
	h, v := converseHarness(t, false)
	v.answer = converseAnswerWithTTLs
	v.stream = bedrockStreamWithTTLs(t)
	require.NoError(t, h.db.Create(&models.ModelPrice{ModelName: "anthropic.claude-3", Vendor: string(models.BEDROCK),
		CPT: ttlCPT, CPIT: ttlCPIT, CacheWritePT: ttlWritePT, CacheWrite1hPT: write1hPT, CacheReadPT: ttlReadPT, Currency: "USD"}).Error)
	return h, v
}

// Every Bedrock bridge records the 1 hour cache writes Bedrock reports in
// usage.cacheDetails, buffered and streamed, and prices them at the 1 hour
// price; the rest of the writes are 5 minute writes at the cache write
// price (TAS-47).
func TestBedrockBridges_Record1hCacheWrites(t *testing.T) {
	for _, b := range bedrockBridges {
		t.Run(b.name, func(t *testing.T) {
			h, _ := ttlHarness(t, ttlWrite1hPT)
			resp, body := b.post(h)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(body))

			var recs []models.LLMChatRecord
			require.Eventually(t, func() bool { recs = h.chatRecords(); return len(recs) == 1 }, 5*time.Second, 20*time.Millisecond)
			assert.Equal(t, ttlWrite, recs[0].CacheWritePromptTokens)
			assert.Equal(t, ttlWrite1h, recs[0].CacheWrite1hPromptTokens)
			assert.Equal(t, ttlRead, recs[0].CacheReadPromptTokens)
			assert.InDelta(t, ttlCostWith1hPrice, recs[0].Cost, 1e-6)
		})
	}
}

// With no 1 hour price every cache write bills at the cache write price, as
// before the split was read.
func TestBedrockBridges_1hCacheWritesWithout1hPrice(t *testing.T) {
	h, _ := ttlHarness(t, 0)
	resp, body := bedrockBridges[4].post(h) // anthropic
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	var recs []models.LLMChatRecord
	require.Eventually(t, func() bool { recs = h.chatRecords(); return len(recs) == 1 }, 5*time.Second, 20*time.Millisecond)
	assert.Equal(t, ttlWrite1h, recs[0].CacheWrite1hPromptTokens)
	assert.InDelta(t, ttlCostWithout1hPrice, recs[0].Cost, 1e-6)
}

// A native Anthropic answer's usage.cache_creation reaches the chat record:
// its 1 hour writes are stored and priced at the 1 hour price, and without
// cache_creation every write is a 5 minute write (TAS-47).
func TestBuildChatRecord_Anthropic1hCacheWrites(t *testing.T) {
	const model = "claude-sonnet-5"
	svc := new(MockService)
	svc.On("GetModelPriceByModelNameAndVendor", model, string(models.ANTHROPIC)).Return(&models.ModelPrice{
		ModelName: model, Vendor: string(models.ANTHROPIC), CPT: ttlCPT, CPIT: ttlCPIT,
		CacheWritePT: ttlWritePT, CacheWrite1hPT: ttlWrite1hPT, CacheReadPT: ttlReadPT, Currency: "USD"}, nil)
	llm := &models.LLM{ID: 1, Vendor: models.ANTHROPIC}

	for _, tc := range []struct {
		name, creation string
		want1h         int
		cost           float64
	}{
		{"with cache_creation", `,"cache_creation":{"ephemeral_5m_input_tokens":40000,"ephemeral_1h_input_tokens":60000}`, ttlWrite1h, ttlCostWith1hPrice},
		{"without cache_creation", ``, 0, ttlCostWithout1hPrice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var resp responses.AnthropicResponse
			require.NoError(t, json.Unmarshal([]byte(`{"model":"`+model+`","content":[{"type":"text","text":"hi"}],`+
				`"usage":{"input_tokens":11,"output_tokens":7,"cache_creation_input_tokens":100000,"cache_read_input_tokens":3`+tc.creation+`}}`), &resp))
			rec := buildChatRecordFor(svc, llm, &models.App{ID: 1}, &resp, model, time.Now())
			assert.Equal(t, ttlWrite, rec.CacheWritePromptTokens)
			assert.Equal(t, tc.want1h, rec.CacheWrite1hPromptTokens)
			assert.InDelta(t, tc.cost, rec.Cost, 1e-6)
		})
	}
}

// OpenAI's 12 hour cache writes are stored as the long part of the cache
// writes and billed at the price for it. Without that price they bill at the
// cache write price, and without that one at the input price.
func TestBuildChatRecord_OpenAI12hCacheWrites(t *testing.T) {
	const model = "gpt-5.6-luna"
	llm := &models.LLM{ID: 1, Vendor: models.OPENAI}
	// 12,000 input tokens: 4,000 read, 3,000 written for 30 minutes and 4,000
	// for 12 hours; 1,000 are in no cache.
	usage := &openaiVendor.ResponsesUsage{Model: model, InputTokens: 12000, OutputTokens: 100, CachedTokens: 4000, CacheWriteTokens: 7000, CacheWrite12hTokens: 4000}
	for name, tc := range map[string]struct{ write, write12h, usd float64 }{
		"both prices":          {1.25e-6, 2.5e-6, 0.00100 + 0.00040 + 0.00375 + 0.01000 + 0.00060},
		"no 12 hour price":     {1.25e-6, 0, 0.00100 + 0.00040 + 0.00375 + 0.00500 + 0.00060},
		"no cache write price": {0, 0, 0.00100 + 0.00040 + 0.00300 + 0.00400 + 0.00060},
	} {
		t.Run(name, func(t *testing.T) {
			svc := new(MockService)
			svc.On("GetModelPriceByModelNameAndVendor", model, string(models.OPENAI)).Return(&models.ModelPrice{ModelName: model, Vendor: string(models.OPENAI),
				CPIT: 1e-6, CPT: 6e-6, CacheReadPT: 0.1e-6, CacheWritePT: tc.write, CacheWrite1hPT: tc.write12h, Currency: "USD"}, nil)
			rec := buildChatRecordFor(svc, llm, &models.App{ID: 1}, usage, model, time.Now())
			assert.Equal(t, 1000, rec.PromptTokens)
			assert.Equal(t, 7000, rec.CacheWritePromptTokens)
			assert.Equal(t, 4000, rec.CacheWrite1hPromptTokens)
			assert.InDelta(t, tc.usd*10000, rec.Cost, 1e-6)
		})
	}
}
