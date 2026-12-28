package proxy

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// The long part of the cache writes reaches the chat record of usage that is
// only known once a resource has ended, summed over its results, and is
// billed at its own price: OpenAI's 12 hour and Anthropic's 1 hour writes.

func TestNativeAccounting_BackgroundResponse12hCacheWrites(t *testing.T) {
	t.Parallel()
	h := newResponsesHarness(t)
	require.NoError(t, h.db.Model(&models.ModelPrice{}).Where("model_name = ?", "gpt-4o-2026").Update("cache_write_1h_pt", 2.5).Error)
	resp, body := h.do(h.keyC, http.MethodPost, "/llm/rest/primary/v1/responses", `{"model":"gpt-4o","input":"hi","background":true}`)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
	h.api.complete("resp_1")
	h.api.mu.Lock()
	h.api.responses["resp_1"]["usage"] = map[string]any{"input_tokens": 12000, "output_tokens": 5, "input_tokens_details": map[string]any{
		"cached_tokens": 4000, "cache_write_tokens": 7000, "cache_write_tokens_details": map[string]any{"ttl_30m_tokens": 3000, "ttl_12h_tokens": 4000}}}
	h.api.mu.Unlock()
	h.proxy.reconcileNative(context.Background(), h.service.NativeResourceStore(), time.Now())

	recs := h.chatRecords(h.appC)
	require.Len(t, recs, 1)
	assert.Equal(t, 7000, recs[0].CacheWritePromptTokens)
	assert.Equal(t, 4000, recs[0].CacheWrite1hPromptTokens)
	assert.InDelta(t, (1000*1+4000*0.5+3000*1.25+4000*2.5+5*2)*10000, recs[0].Cost, 1e-3)
}

func TestNativeAccounting_OpenAIBatch12hCacheWrites(t *testing.T) {
	t.Parallel()
	h := newBatchesHarness(t)
	require.NoError(t, h.db.Model(&models.ModelPrice{}).Where("model_name = ?", "gpt-4o-2026").Update("cache_write_1h_pt", 2.5).Error)
	resp, out := h.uploadFile(h.keyC, chatLine("r1", "gpt-4o", "hello"), chatLine("r2", "gpt-4o", "there"))
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", out)
	resp, out = h.do(h.keyC, http.MethodPost, "/llm/call/primary/v1/batches",
		`{"input_file_id":"`+decodeObj(t, out)["id"].(string)+`","endpoint":"/v1/chat/completions","completion_window":"24h"}`)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", out)
	line := func(id string) string {
		return `{"custom_id":"` + id + `","response":{"status_code":200,"body":{"object":"response","model":"gpt-4o-2026","usage":{"input_tokens":12000,"output_tokens":5,` +
			`"input_tokens_details":{"cached_tokens":4000,"cache_write_tokens":7000,"cache_write_tokens_details":{"ttl_30m_tokens":3000,"ttl_12h_tokens":4000}}}}}}`
	}
	h.api.completeBatch(vendorPart(decodeObj(t, out)["id"].(string)), line("r1"), line("r2"))
	h.proxy.reconcileNative(context.Background(), h.service.NativeResourceStore(), time.Now())

	recs := h.chatRecords(h.appC)
	require.Len(t, recs, 1)
	assert.Equal(t, 14000, recs[0].CacheWritePromptTokens)
	assert.Equal(t, 8000, recs[0].CacheWrite1hPromptTokens)
	assert.InDelta(t, 0.5*2*(1000*1+4000*0.5+3000*1.25+4000*2.5+5*2)*10000, recs[0].Cost, 1e-3)
}

func TestNativeAccounting_AnthropicBatch1hCacheWrites(t *testing.T) {
	t.Parallel()
	h := newNativeHarness(t, nativeHarnessOpts{})
	require.NoError(t, h.db.Create(&models.ModelPrice{ModelName: "claude-luna", Vendor: string(models.ANTHROPIC),
		CPT: ttlCPT, CPIT: ttlCPIT, CacheWritePT: ttlWritePT, CacheWrite1hPT: ttlWrite1hPT, CacheReadPT: ttlReadPT, Currency: "USD"}).Error)
	line := func(id string) string {
		return fmt.Sprintf(`{"custom_id":"%s","result":{"type":"succeeded","message":{"model":"claude-luna","usage":{"input_tokens":%d,"output_tokens":%d,"cache_read_input_tokens":%d,`+
			`"cache_creation_input_tokens":%d,"cache_creation":{"ephemeral_5m_input_tokens":%d,"ephemeral_1h_input_tokens":%d},"service_tier":"batch"}}}}`,
			id, ttlPrompt, ttlResponse, ttlRead, ttlWrite, ttlWrite5m, ttlWrite1h)
	}
	h.vendor.addBatch("msgbatch_T1", "ended")
	h.vendor.setResults("msgbatch_T1", line("a"), line("b"))
	out, err := h.proxy.accountNativeRow(context.Background(), h.seedBatchRow(h.llm, h.appA, "msgbatch_T1"))
	require.NoError(t, err)
	require.Equal(t, nativeAccountAccounted, out)

	recs := h.chatRecords(h.appA)
	require.Len(t, recs, 1)
	assert.Equal(t, 2*ttlWrite, recs[0].CacheWritePromptTokens)
	assert.Equal(t, 2*ttlWrite1h, recs[0].CacheWrite1hPromptTokens)
	assert.InDelta(t, 0.5*2*ttlCostWith1hPrice, recs[0].Cost, 1e-6)
}
