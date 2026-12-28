package models_test

import (
	"testing"

	. "github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
)

func setupPricesTestDB(t *testing.T) *gorm.DB {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	assert.NoError(t, err)

	err = db.AutoMigrate(&ModelPrice{}, &LLMChatRecord{})
	assert.NoError(t, err)

	return db
}

func TestModelPriceBasicCRUD(t *testing.T) {
	db := setupPricesTestDB(t)

	// Test Create
	mp := &ModelPrice{
		ModelName: "GPT-4",
		Vendor:    "OpenAI",
		CPT:       0.002,
		CPIT:      0.003,
		Currency:  "USD",
	}
	err := mp.Create(db)
	assert.NoError(t, err)
	assert.NotZero(t, mp.ID)

	// Test Get
	retrieved := &ModelPrice{}
	err = retrieved.Get(db, mp.ID)
	assert.NoError(t, err)
	assert.Equal(t, mp.ModelName, retrieved.ModelName)
	assert.Equal(t, mp.Vendor, retrieved.Vendor)
	assert.Equal(t, mp.CPT, retrieved.CPT)
	assert.Equal(t, mp.CPIT, retrieved.CPIT)
	assert.Equal(t, mp.Currency, retrieved.Currency)

	// Test Update
	mp.CPT = 0.004
	mp.CPIT = 0.006
	err = mp.Update(db)
	assert.NoError(t, err)

	// Verify update
	updated := &ModelPrice{}
	err = updated.Get(db, mp.ID)
	assert.NoError(t, err)
	assert.Equal(t, 0.004, updated.CPT)
	assert.Equal(t, 0.006, updated.CPIT)

	// Test Delete
	err = mp.Delete(db)
	assert.NoError(t, err)

	// Verify deletion
	deleted := &ModelPrice{}
	err = deleted.Get(db, mp.ID)
	assert.Error(t, err)
}

func TestGetOrCreateByModelName(t *testing.T) {
	db := setupPricesTestDB(t)

	t.Run("creates new model price when not found", func(t *testing.T) {
		mp := &ModelPrice{}
		err := mp.GetOrCreateByModelName(db, "GPT-4")
		assert.NoError(t, err)

		// Verify the model was created with default values
		assert.Equal(t, "GPT-4", mp.ModelName)
		assert.Equal(t, 0.0, mp.CPT)
		assert.Equal(t, 0.0, mp.CPIT)
		assert.Equal(t, "USD", mp.Currency)
		assert.NotZero(t, mp.ID) // Ensure ID was set
	})

	t.Run("returns existing model price when found", func(t *testing.T) {
		// Create a model price first
		existingMP := &ModelPrice{
			ModelName: "GPT-3",
			Vendor:    "OpenAI",
			CPT:       0.002,
			CPIT:      0.003,
			Currency:  "EUR",
		}
		err := existingMP.Create(db)
		assert.NoError(t, err)

		// Try to get or create the same model
		mp := &ModelPrice{}
		err = mp.GetOrCreateByModelName(db, "GPT-3")
		assert.NoError(t, err)

		// Verify we got the existing model
		assert.Equal(t, existingMP.ID, mp.ID)
		assert.Equal(t, "GPT-3", mp.ModelName)
		assert.Equal(t, "OpenAI", mp.Vendor)
		assert.Equal(t, 0.002, mp.CPT)
		assert.Equal(t, 0.003, mp.CPIT)
		assert.Equal(t, "EUR", mp.Currency)
	})
}

func TestCachePricesFor(t *testing.T) {
	const cpit = 0.000002

	tests := []struct {
		name                             string
		cpit                             float64
		write, read, wantWrite, wantRead float64
	}{
		{"unset falls back to the input price", cpit, 0, 0, cpit, cpit},
		{"set prices are kept", cpit, 0.0000025, 0.0000002, 0.0000025, 0.0000002},
		{"only read set", cpit, 0, 0.0000002, cpit, 0.0000002},
		{"only write set", cpit, 0.0000025, 0, 0.0000025, cpit},
		{"no input price", 0, 0, 0, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			write, read := CachePricesFor(tt.cpit, tt.write, tt.read)
			assert.Equal(t, tt.wantWrite, write)
			assert.Equal(t, tt.wantRead, read)
		})
	}
}

// A mix of 5 minute and 1 hour cache writes costs exactly 5m x
// cache_write_pt + 1h x cache_write_1h_pt; with no 1 hour price it costs
// what ChatRecordCost (every write at cache_write_pt) did before (TAS-47).
func TestChatRecordCostTTL(t *testing.T) {
	const cpt, cpit, write, write1h, read = 0.000015, 0.000003, 0.00000375, 0.000006, 0.0000003
	const pt, rt, writes, writes1h, reads = 1000, 200, 5000, 3000, 400

	for _, vendor := range []Vendor{ANTHROPIC, BEDROCK} {
		got := ChatRecordCostTTL(string(vendor), cpt, cpit, write, write1h, read, pt, rt, writes, writes1h, reads)
		want := (rt*cpt + pt*cpit + (writes-writes1h)*write + writes1h*write1h + reads*read) * 10000
		assert.InDelta(t, want, got, 1e-9, vendor)

		unset := ChatRecordCostTTL(string(vendor), cpt, cpit, write, 0, read, pt, rt, writes, writes1h, reads)
		assert.Equal(t, ChatRecordCost(string(vendor), cpt, cpit, write, read, pt, rt, writes, reads), unset,
			"%s: an unset 1 hour price bills every write at the cache write price", vendor)
		assert.InDelta(t, (rt*cpt+pt*cpit+writes*write+reads*read)*10000, unset, 1e-9, "%s: today's cost to the cent", vendor)

		assert.Equal(t, ChatRecordCost(string(vendor), cpt, cpit, write, read, pt, rt, writes, reads),
			ChatRecordCostTTL(string(vendor), cpt, cpit, write, write1h, read, pt, rt, writes, 0, reads),
			"%s: no 1 hour writes, no change", vendor)
	}

	// Every vendor bills an unset cache price at the input price; an unset
	// 1 hour price follows the cache write price. Without any price all is free.
	for _, vendor := range []Vendor{OPENAI, GOOGLEAI, VERTEX, ANTHROPIC, BEDROCK} {
		cost := func(cpt, cpit, write, write1h float64) float64 {
			return ChatRecordCostTTL(string(vendor), cpt, cpit, write, write1h, 0, pt, rt, writes, writes1h, reads)
		}
		assert.InDelta(t, (rt*cpt+(pt+writes+reads)*cpit)*10000, cost(cpt, cpit, 0, 0), 1e-9, vendor)
		assert.InDelta(t, (rt*cpt+(pt+reads)*cpit+writes*write)*10000, cost(cpt, cpit, write, 0), 1e-9, vendor)
		assert.InDelta(t, (rt*cpt+(pt+writes-writes1h+reads)*cpit+writes1h*write1h)*10000, cost(cpt, cpit, 0, write1h), 1e-9, vendor)
		assert.Zero(t, cost(0, 0, 0, 0), vendor)
	}
}

func TestCacheWrite1hPriceFor(t *testing.T) {
	assert.Equal(t, 0.000006, CacheWrite1hPriceFor(0.00000375, 0.000006))
	assert.Equal(t, 0.00000375, CacheWrite1hPriceFor(0.00000375, 0), "unset falls back to the cache write price")
	assert.Equal(t, 0.0, CacheWrite1hPriceFor(0, 0))
}

func TestPromptTokensExcludingCache(t *testing.T) {
	assert.Equal(t, 1000, PromptTokensExcludingCache(string(OPENAI), 1600, 200, 400))
	assert.Equal(t, 1000, PromptTokensExcludingCache(string(OLLAMA), 1600, 200, 400))
	assert.Equal(t, 1000, PromptTokensExcludingCache(string(GOOGLEAI), 1600, 200, 400))
	assert.Equal(t, 1000, PromptTokensExcludingCache(string(VERTEX), 1600, 200, 400))
	assert.Equal(t, 1600, PromptTokensExcludingCache(string(ANTHROPIC), 1600, 200, 400))
	assert.Equal(t, 1600, PromptTokensExcludingCache(string(BEDROCK), 1600, 200, 400))
}
