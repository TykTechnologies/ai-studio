package services

import (
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A price recalculation reprices 1 hour cache writes at the row's 1 hour
// price and the rest of the writes at the cache write price, as the gateway
// records them (models.ChatRecordCostTTL), on SQLite and Postgres (TAS-47).
func TestRecalculation_Reprices1hCacheWrites(t *testing.T) {
	const prompt, response, writes, writes1h, reads = 1200, 300, 5000, 3000, 900
	listCost := func(vendor string, p models.ModelPrice) float64 {
		return models.ChatRecordCostTTL(vendor, p.CPT, p.CPIT, p.CacheWritePT, p.CacheWrite1hPT, p.CacheReadPT,
			prompt, response, writes, writes1h, reads)
	}
	create := func(t *testing.T, s *Service, model, vendor string, cost float64) uint {
		rec := models.LLMChatRecord{Name: model, Vendor: vendor, PromptTokens: prompt, ResponseTokens: response,
			CacheWritePromptTokens: writes, CacheWrite1hPromptTokens: writes1h, CacheReadPromptTokens: reads,
			TotalTokens: prompt + response + writes + reads, Cost: cost, Currency: "USD", TimeStamp: time.Now()}
		require.NoError(t, s.DB.Create(&rec).Error)
		return rec.ID
	}

	forEachRecalcDB(t, func(t *testing.T, s *Service, model string) {
		vendor := string(models.ANTHROPIC)
		old := models.ModelPrice{ModelName: model, Vendor: vendor, Currency: "USD",
			CPIT: 0.000003, CPT: 0.000015, CacheWritePT: 0.00000375, CacheWrite1hPT: 0.000006, CacheReadPT: 0.0000003}
		require.NoError(t, old.Create(s.DB))
		syncID := create(t, s, model, vendor, listCost(vendor, old))
		batchID := create(t, s, model, vendor, listCost(vendor, old)*0.5)

		// A new 1 hour price reprices the 1 hour writes with it.
		updated := old
		updated.CacheWrite1hPT = 0.000008
		require.NoError(t, s.DB.Model(&models.ModelPrice{}).Where("id = ?", old.ID).Update("cache_write_1h_pt", updated.CacheWrite1hPT).Error)
		require.NoError(t, s.recalculateChatRecordCosts(s.DB, model, vendor, old, updated))
		want := listCost(vendor, updated)
		assert.InDelta(t, want, recordCost(t, s, syncID).Cost, 1e-9, "the new 1 hour price")
		assert.InDelta(t, want*0.5, recordCost(t, s, batchID).Cost, 1e-9, "a 0.5x row stays at 0.5x")
		assert.Greater(t, want, listCost(vendor, old))

		// An update of the other prices keeps the row's 1 hour price.
		mp, err := s.UpdateModelPriceAndRecalculate(old.ID, model, vendor, updated.CPT, updated.CPIT, 0.000005, updated.CacheReadPT, "USD")
		require.NoError(t, err)
		assert.Equal(t, 0.000008, mp.CacheWrite1hPT)
		updated.CacheWritePT = 0.000005
		assert.InDelta(t, listCost(vendor, updated), recordCost(t, s, syncID).Cost, 1e-9)

		// Cleared, the 1 hour writes bill at the cache write price.
		cleared := updated
		cleared.CacheWrite1hPT = 0
		require.NoError(t, s.recalculateChatRecordCosts(s.DB, model, vendor, updated, cleared))
		assert.InDelta(t, models.ChatRecordCost(vendor, cleared.CPT, cleared.CPIT, cleared.CacheWritePT, cleared.CacheReadPT,
			prompt, response, writes, reads), recordCost(t, s, syncID).Cost, 1e-9)
	})
}

// Unpriced history is backfilled with the 1 hour price too.
func TestBackfillUnpricedHistory_Prices1hCacheWrites(t *testing.T) {
	forEachRecalcDB(t, func(t *testing.T, s *Service, model string) {
		vendor := string(models.BEDROCK)
		p := models.ModelPrice{ModelName: model, Vendor: vendor, Currency: "USD",
			CPIT: 0.000003, CacheWritePT: 0.00000375, CacheWrite1hPT: 0.000006}
		require.NoError(t, p.Create(s.DB))
		rec := models.LLMChatRecord{Name: model, Vendor: vendor, PromptTokens: 10,
			CacheWritePromptTokens: 1000, CacheWrite1hPromptTokens: 600, TotalTokens: 1010, Currency: "USD", TimeStamp: time.Now()}
		require.NoError(t, s.DB.Create(&rec).Error)

		n, err := s.BackfillUnpricedHistory(p.ID, nil, nil)
		require.NoError(t, err)
		assert.Equal(t, int64(1), n)
		assert.InDelta(t, (10*0.000003+400*0.00000375+600*0.000006)*10000, recordCost(t, s, rec.ID).Cost, 1e-9)
	})
}

// A price with only a 1 hour price set is a price: it is not filled over as
// unpriced, and it prices the history it is asked to.
func TestCreateOrFillModelPrice_1hPriceIsAPrice(t *testing.T) {
	s := setupTestService(t)
	p := models.ModelPrice{ModelName: "only-1h", Vendor: string(models.ANTHROPIC), CacheWrite1hPT: 0.000006, Currency: "USD"}
	require.NoError(t, p.Create(s.DB))
	_, _, err := s.CreateOrFillModelPrice("only-1h", string(models.ANTHROPIC), 0.00001, 0.00001, 0, 0, "USD")
	var exists *ModelPriceExistsError
	assert.ErrorAs(t, err, &exists)
}

// A price row from before the 1 hour price existed (the column added by the
// migration, not written) is still unpriced, and is filled.
func TestCreateOrFillModelPrice_FillsRowFromBefore1hPrice(t *testing.T) {
	s := setupTestService(t)
	require.NoError(t, s.DB.Exec(`INSERT INTO model_prices (created_at, updated_at, model_name, vendor, cpt, cpit, cache_write_pt, cache_read_pt, currency)
		VALUES (CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 'old-row', 'anthropic', 0, 0, 0, 0, 'USD')`).Error)
	mp, filled, err := s.CreateOrFillModelPrice("old-row", string(models.ANTHROPIC), 0.00001, 0.000003, 0, 0, "USD")
	require.NoError(t, err)
	assert.True(t, filled)
	assert.Equal(t, 0.000003, mp.CPIT)
}
