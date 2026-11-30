package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cache_write_1h_pt round-trips through create, read, list and both
// updates; an omitted one keeps its value; an implausible one is refused;
// and /recalculate reprices 1 hour cache writes with it (TAS-47).
func TestModelPriceCacheWrite1hPT(t *testing.T) {
	api, db := setupTestAPI(t)
	price := func(attrs map[string]any) map[string]any {
		return map[string]any{"data": map[string]any{"type": "model-prices", "attributes": attrs}}
	}
	read := func(w interface{ Bytes() []byte }) ModelPriceResponse {
		var out struct {
			Data ModelPriceResponse `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Bytes(), &out))
		return out.Data
	}

	w := performRequest(api.router, http.MethodPost, "/api/v1/model-prices", price(map[string]any{
		"model_name": "anthropic.claude-sonnet-4-5", "vendor": "bedrock", "cpt": 0.000015, "cpit": 0.000003,
		"cache_write_pt": 0.00000375, "cache_write_1h_pt": 0.000006, "cache_read_pt": 0.0000003, "currency": "USD"}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	created := read(w.Body)
	assert.Equal(t, 0.000006, created.Attributes.CacheWrite1hPT)
	path := "/api/v1/model-prices/" + created.ID

	w = performRequest(api.router, http.MethodGet, path, nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, 0.000006, read(w.Body).Attributes.CacheWrite1hPT)

	w = performRequest(api.router, http.MethodGet, "/api/v1/model-prices", nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"cache_write_1h_pt":0.000006`)

	// A PATCH without it keeps it.
	w = performRequest(api.router, http.MethodPatch, path, price(map[string]any{"cpt": 0.000016}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 0.000006, read(w.Body).Attributes.CacheWrite1hPT)

	// A PATCH with it changes it.
	w = performRequest(api.router, http.MethodPatch, path, price(map[string]any{"cache_write_1h_pt": 0.0000065}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 0.0000065, read(w.Body).Attributes.CacheWrite1hPT)

	// A per-million figure is refused, on create and update alike.
	w = performRequest(api.router, http.MethodPatch, path, price(map[string]any{"cache_write_1h_pt": 6}))
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "cache_write_1h_pt")
	w = performRequest(api.router, http.MethodPost, "/api/v1/model-prices", price(map[string]any{
		"model_name": "claude-other", "vendor": "anthropic", "cache_write_1h_pt": 6, "currency": "USD"}))
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// /recalculate reprices the 1 hour writes at the new 1 hour price.
	rec := models.LLMChatRecord{Name: "anthropic.claude-sonnet-4-5", Vendor: "bedrock", PromptTokens: 10,
		CacheWritePromptTokens: 1000, CacheWrite1hPromptTokens: 600, TotalTokens: 1010, Cost: 1, Currency: "USD", TimeStamp: time.Now()}
	require.NoError(t, db.Create(&rec).Error)
	w = performRequest(api.router, http.MethodPatch, path+"/recalculate", price(map[string]any{"cache_write_1h_pt": 0.000008}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 0.000008, read(w.Body).Attributes.CacheWrite1hPT)
	var got models.LLMChatRecord
	require.NoError(t, db.First(&got, rec.ID).Error)
	// The row was recorded at cost 1, not its list cost, so its ratio to the
	// old list cost carries over (see recalculateChatRecordCosts).
	oldList := (10*0.000003 + 400*0.00000375 + 600*0.0000065) * 10000
	newList := (10*0.000003 + 400*0.00000375 + 600*0.000008) * 10000
	assert.InDelta(t, newList/oldList, got.Cost, 1e-9, fmt.Sprintf("cost %v", got.Cost))
}
