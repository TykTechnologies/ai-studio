package analytics

import (
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The cost breakdown of GetTotalCostPerVendorAndModel is computed in SQL; these
// tests pin it to the Go path that writes the recorded cost
// (models.ChatRecordCostTTL, used by proxy.buildChatRecordFor). Each runs on
// SQLite and, when DATABASE_URL points at one, on Postgres.

var breakdownVendors = []models.Vendor{
	models.OPENAI, models.ANTHROPIC, models.VERTEX, models.GOOGLEAI,
	models.HUGGINGFACE, models.OLLAMA, models.BEDROCK, models.MOCK_VENDOR,
}

// breakdownTokens is a record's usage; cacheWrite1h of the cacheWrite tokens
// were written with the 1 hour cache TTL.
type breakdownTokens struct{ prompt, response, cacheWrite, cacheWrite1h, cacheRead int }

var breakdownUsage = breakdownTokens{prompt: 1000, response: 500, cacheWrite: 200, cacheWrite1h: 80, cacheRead: 400}

// listCost is a record's cost at price p through the Go path, in the stored
// unit (currency x 10000).
func listCost(vendor string, p models.ModelPrice, tk breakdownTokens) float64 {
	return models.ChatRecordCostTTL(vendor, p.CPT, p.CPIT, p.CacheWritePT, p.CacheWrite1hPT, p.CacheReadPT,
		tk.prompt, tk.response, tk.cacheWrite, tk.cacheWrite1h, tk.cacheRead)
}

// listComponents prices each token type on its own through the Go path, in
// the stored unit (currency x 10000). The cache writes, 5 minute and 1 hour,
// are one component.
func listComponents(vendor string, p models.ModelPrice, tk breakdownTokens) [4]float64 {
	return [4]float64{
		listCost(vendor, p, breakdownTokens{prompt: tk.prompt}),
		listCost(vendor, p, breakdownTokens{response: tk.response}),
		listCost(vendor, p, breakdownTokens{cacheWrite: tk.cacheWrite, cacheWrite1h: tk.cacheWrite1h}),
		listCost(vendor, p, breakdownTokens{cacheRead: tk.cacheRead}),
	}
}

func breakdownRecord(llmID uint, vendor, model string, tk breakdownTokens, cost float64, at time.Time) *models.LLMChatRecord {
	return &models.LLMChatRecord{
		LLMID: llmID, AppID: 1, Vendor: vendor, Name: model,
		PromptTokens: tk.prompt, ResponseTokens: tk.response,
		CacheWritePromptTokens: tk.cacheWrite, CacheWrite1hPromptTokens: tk.cacheWrite1h, CacheReadPromptTokens: tk.cacheRead,
		Cost: cost, Currency: "USD", TimeStamp: at, InteractionType: models.ProxyInteraction,
	}
}

func breakdownRows(t *testing.T, db *gorm.DB, llmID uint, at time.Time) map[string]VendorModelCost {
	t.Helper()
	costs, err := GetTotalCostPerVendorAndModel(db, at.Add(-time.Hour), at.Add(time.Hour), nil, &llmID)
	require.NoError(t, err)
	rows := make(map[string]VendorModelCost, len(costs))
	for _, c := range costs {
		rows[c.Model] = c
	}
	return rows
}

// assertBreakdown compares a row's components (dollars) with want (stored unit)
// and checks they add up to the row's total.
func assertBreakdown(t *testing.T, row VendorModelCost, want [4]float64, label string) {
	t.Helper()
	got := [4]float64{row.PromptCost, row.ResponseCost, row.CacheWriteCost, row.CacheReadCost}
	names := [4]string{"prompt", "response", "cache write", "cache read"}
	for i := range got {
		assert.InDelta(t, want[i]/10000, got[i], 1e-12, "%s: %s cost", label, names[i])
	}
	assert.InDelta(t, row.TotalCost, got[0]+got[1]+got[2]+got[3], 1e-12, "%s: breakdown must add up to the total", label)
}

func forEachBreakdownDB(t *testing.T, run func(t *testing.T, db *gorm.DB)) {
	t.Run("sqlite", func(t *testing.T) { run(t, setupStatsTest(t)) })
	t.Run("postgres", func(t *testing.T) {
		db := postgresSchemaDB(t)
		require.NoError(t, db.AutoMigrate(&models.LLMChatRecord{}, &models.ModelPrice{}, &models.UsageDaily{}, &models.UsageDailyState{}))
		run(t, db)
	})
}

// With prices unchanged since recording, every vendor's components equal the
// Go path's per-token-type cost (so the ratio is 1 and sync rows are not
// rescaled), with and without cache prices set. An unset cache price falls
// back to the input price in models.CachePricesFor and must do so here too:
// editing one without the other fails this test.
func TestCostBreakdown_MatchesChatRecordCost(t *testing.T) {
	forEachBreakdownDB(t, func(t *testing.T, db *gorm.DB) {
		now := time.Now().UTC().Truncate(time.Second)
		const llmID = 7
		priceSets := map[string]models.ModelPrice{
			"unset-cache": {CPIT: 0.000010, CPT: 0.000030},
			"set-cache":   {CPIT: 0.000010, CPT: 0.000030, CacheWritePT: 0.000012, CacheReadPT: 0.000001},
			// The 1 hour writes at their own price.
			"set-1h": {CPIT: 0.000010, CPT: 0.000030, CacheWritePT: 0.000012, CacheWrite1hPT: 0.000020, CacheReadPT: 0.000001},
			// Only the 1 hour price set: the 5 minute writes take the cache
			// write price's fallback, the input price.
			"only-1h": {CPIT: 0.000010, CPT: 0.000030, CacheWrite1hPT: 0.000020},
			"none":    {},
		}
		type want struct {
			vendor     string
			components [4]float64
			cost       float64
		}
		wants := map[string]want{}
		for _, v := range breakdownVendors {
			vendor := string(v)
			for setName, p := range priceSets {
				model := vendor + "-" + setName
				p.ModelName, p.Vendor, p.Currency = model, vendor, "USD"
				require.NoError(t, db.Create(&p).Error)
				cost := listCost(vendor, p, breakdownUsage)
				require.NoError(t, db.Create(breakdownRecord(llmID, vendor, model, breakdownUsage, cost, now)).Error)
				wants[model] = want{vendor: vendor, components: listComponents(vendor, p, breakdownUsage), cost: cost}
			}
		}

		rows := breakdownRows(t, db, llmID, now)
		require.Len(t, rows, len(wants))
		for model, w := range wants {
			row, ok := rows[model]
			require.True(t, ok, model)
			assert.InDelta(t, w.cost/10000, row.TotalCost, 1e-12, model)
			assertBreakdown(t, row, w.components, model)
		}

		// Unset cache prices are the input price, for every vendor; a model
		// without any price is free.
		for _, v := range breakdownVendors {
			row := rows[string(v)+"-unset-cache"]
			assert.InDelta(t, float64(breakdownUsage.cacheRead)*0.000010, row.CacheReadCost, 1e-12, v)
			assert.InDelta(t, float64(breakdownUsage.cacheWrite)*0.000010, row.CacheWriteCost, 1e-12, v)
			assert.Zero(t, rows[string(v)+"-none"].TotalCost, v)
		}
		// The 1 hour price prices the 1 hour writes, the cache write price the rest.
		set1h, only1h := priceSets["set-1h"], priceSets["only-1h"]
		writes5m, writes1h := float64(breakdownUsage.cacheWrite-breakdownUsage.cacheWrite1h), float64(breakdownUsage.cacheWrite1h)
		assert.InDelta(t, writes5m*set1h.CacheWritePT+writes1h*set1h.CacheWrite1hPT, rows["anthropic-set-1h"].CacheWriteCost, 1e-12)
		assert.InDelta(t, writes5m*only1h.CPIT+writes1h*only1h.CacheWrite1hPT, rows["anthropic-only-1h"].CacheWriteCost, 1e-12)
	})
}

// A batch row recorded at 0.5x splits its halved cost in list proportions,
// and a group mixing a sync and a batch row sums each component.
func TestCostBreakdown_PriceMultiplier(t *testing.T) {
	forEachBreakdownDB(t, func(t *testing.T, db *gorm.DB) {
		now := time.Now().UTC().Truncate(time.Second)
		const llmID = 8
		vendor := string(models.ANTHROPIC)
		p := models.ModelPrice{ModelName: "claude-batch", Vendor: vendor, Currency: "USD",
			CPIT: 0.000003, CPT: 0.000015, CacheWritePT: 0.00000375, CacheReadPT: 0.0000003}
		require.NoError(t, db.Create(&p).Error)
		mixed := p
		mixed.ID, mixed.ModelName = 0, "claude-mixed"
		require.NoError(t, db.Create(&mixed).Error)

		list := listComponents(vendor, p, breakdownUsage)
		full := list[0] + list[1] + list[2] + list[3]
		require.NoError(t, db.Create(breakdownRecord(llmID, vendor, "claude-batch", breakdownUsage, full*0.5, now)).Error)
		require.NoError(t, db.Create(breakdownRecord(llmID, vendor, "claude-mixed", breakdownUsage, full, now)).Error)
		require.NoError(t, db.Create(breakdownRecord(llmID, vendor, "claude-mixed", breakdownUsage, full*0.5, now)).Error)

		rows := breakdownRows(t, db, llmID, now)

		batch := rows["claude-batch"]
		assert.InDelta(t, full*0.5/10000, batch.TotalCost, 1e-12)
		var half, oneAndHalf [4]float64
		for i := range list {
			half[i] = list[i] * 0.5
			oneAndHalf[i] = list[i] * 1.5
		}
		assertBreakdown(t, batch, half, "batch")

		m := rows["claude-mixed"]
		assert.InDelta(t, full*1.5/10000, m.TotalCost, 1e-12)
		assertBreakdown(t, m, oneAndHalf, "mixed")
	})
}

// Decision: a row whose price changed after it was recorded keeps its
// recorded cost as the total, and its breakdown is that cost split in
// today's list-price proportions, so it still adds up.
func TestCostBreakdown_PriceChangedSinceRecording(t *testing.T) {
	forEachBreakdownDB(t, func(t *testing.T, db *gorm.DB) {
		now := time.Now().UTC().Truncate(time.Second)
		const llmID = 9
		vendor := string(models.ANTHROPIC)
		old := models.ModelPrice{ModelName: "claude-repriced", Vendor: vendor, Currency: "USD",
			CPIT: 0.000010, CPT: 0.000030, CacheWritePT: 0.000012, CacheReadPT: 0.000001}
		require.NoError(t, db.Create(&old).Error)
		oldList := listComponents(vendor, old, breakdownUsage)
		recorded := oldList[0] + oldList[1] + oldList[2] + oldList[3]
		require.NoError(t, db.Create(breakdownRecord(llmID, vendor, "claude-repriced", breakdownUsage, recorded, now)).Error)

		// Reprice without recalculating the recorded cost.
		repriced := old
		repriced.CPIT, repriced.CPT = 0.000020, 0.000010
		require.NoError(t, db.Model(&models.ModelPrice{}).Where("id = ?", old.ID).
			Updates(map[string]any{"cpit": repriced.CPIT, "cpt": repriced.CPT}).Error)

		newList := listComponents(vendor, repriced, breakdownUsage)
		newTotal := newList[0] + newList[1] + newList[2] + newList[3]
		var want [4]float64
		for i := range newList {
			want[i] = newList[i] * recorded / newTotal
		}

		row := breakdownRows(t, db, llmID, now)["claude-repriced"]
		assert.InDelta(t, recorded/10000, row.TotalCost, 1e-12)
		assertBreakdown(t, row, want, "repriced")
	})
}

// A row with no model_prices entry, or one whose list cost is zero, does not
// error or divide by zero: its components stay zero and its total is kept.
func TestCostBreakdown_NoListCost(t *testing.T) {
	forEachBreakdownDB(t, func(t *testing.T, db *gorm.DB) {
		now := time.Now().UTC().Truncate(time.Second)
		const llmID = 10
		vendor := string(models.OPENAI)
		require.NoError(t, db.Create(&models.ModelPrice{ModelName: "free-model", Vendor: vendor, Currency: "USD"}).Error)
		require.NoError(t, db.Create(breakdownRecord(llmID, vendor, "unpriced-model", breakdownUsage, 5, now)).Error)
		require.NoError(t, db.Create(breakdownRecord(llmID, vendor, "free-model", breakdownUsage, 0, now)).Error)

		rows := breakdownRows(t, db, llmID, now)
		require.Len(t, rows, 2)
		unpriced := rows["unpriced-model"]
		assert.Nil(t, unpriced.ModelPriceID)
		assert.InDelta(t, 5.0/10000, unpriced.TotalCost, 1e-12)
		for _, row := range rows {
			assert.Zero(t, row.PromptCost+row.ResponseCost+row.CacheWriteCost+row.CacheReadCost, row.Model)
		}
	})
}

// After a price edit with recalculation, a batch row is still at 0.5x of the
// new list price and the breakdown still splits it in list proportions.
func TestCostBreakdown_AfterPriceRecalculation(t *testing.T) {
	forEachBreakdownDB(t, func(t *testing.T, db *gorm.DB) {
		now := time.Now().UTC().Truncate(time.Second)
		const llmID = 11
		vendor := string(models.ANTHROPIC)
		p := models.ModelPrice{ModelName: "claude-recalc", Vendor: vendor, Currency: "USD",
			CPIT: 0.000003, CPT: 0.000015, CacheWritePT: 0.00000375, CacheReadPT: 0.0000003}
		require.NoError(t, db.Create(&p).Error)
		old := listComponents(vendor, p, breakdownUsage)
		require.NoError(t, db.Create(breakdownRecord(llmID, vendor, "claude-recalc", breakdownUsage, (old[0]+old[1]+old[2]+old[3])*0.5, now)).Error)

		updated := p
		updated.CPIT, updated.CPT = 0.000002, 0.000010
		_, err := (&services.Service{DB: db}).UpdateModelPriceAndRecalculate(p.ID, p.ModelName, vendor,
			updated.CPT, updated.CPIT, updated.CacheWritePT, updated.CacheReadPT, "USD")
		require.NoError(t, err)

		list := listComponents(vendor, updated, breakdownUsage)
		var half [4]float64
		for i := range list {
			half[i] = list[i] * 0.5
		}
		row := breakdownRows(t, db, llmID, now)["claude-recalc"]
		assert.InDelta(t, (list[0]+list[1]+list[2]+list[3])*0.5/10000, row.TotalCost, 1e-12)
		assertBreakdown(t, row, half, "recalculated batch")
	})
}

// A record billed under the model the caller asked for (an alias the vendor
// answered with a dated snapshot that has no price of its own) splits its
// recorded cost by the alias's price. The breakdown used to read only the
// reported model's price, so every component of such a row was zero while its
// total was not (midsommar-clean-6bg5.7). It covers a snapshot with no price
// row at all and one with the all-zero row a price lookup leaves behind, sync
// and batch (0.5x) records, and leaves dated-name-priced records as they were.
func TestCostBreakdown_AliasPricedRecords(t *testing.T) {
	forEachBreakdownDB(t, func(t *testing.T, db *gorm.DB) {
		now := time.Now().UTC().Truncate(time.Second)
		const llmID = 12
		vendor := string(models.OPENAI)
		alias := models.ModelPrice{ModelName: "gpt-5.5", Vendor: vendor, CPIT: 0.000010, CPT: 0.000030, CacheReadPT: 0.000001, Currency: "USD"}
		dated := models.ModelPrice{ModelName: "gpt-4o-2024-08-06", Vendor: vendor, CPIT: 0.000004, CPT: 0.000016, Currency: "USD"}
		// The zero row the gateway's lookup of an unpriced reported model creates.
		zero := models.ModelPrice{ModelName: "gpt-5.5-2026-04-23", Vendor: vendor, Currency: "USD"}
		// An alias of the dated-priced model, with a different price: not used,
		// because the reported model has its own.
		aliasOfDated := models.ModelPrice{ModelName: "gpt-4o", Vendor: vendor, CPIT: 0.000099, CPT: 0.000099, Currency: "USD"}
		for _, p := range []*models.ModelPrice{&alias, &dated, &zero, &aliasOfDated} {
			require.NoError(t, db.Create(p).Error)
		}
		record := func(name, requested string, cost float64) {
			rec := breakdownRecord(llmID, vendor, name, breakdownUsage, cost, now)
			rec.RequestedModel = requested
			require.NoError(t, db.Create(rec).Error)
		}
		aliasList, datedList := listCost(vendor, alias, breakdownUsage), listCost(vendor, dated, breakdownUsage)

		// Reported snapshot with a zero price row: one sync and one batch record.
		record("gpt-5.5-2026-04-23", "gpt-5.5", aliasList)
		record("gpt-5.5-2026-04-23", "gpt-5.5", aliasList*0.5)
		// Reported snapshot with no price row at all.
		record("gpt-5.5-2026-06-01", "gpt-5.5", aliasList)
		// Priced under the dated name: the requested alias's price is ignored.
		record("gpt-4o-2024-08-06", "gpt-4o", datedList)
		record("gpt-4o-2024-08-06", "", datedList)

		rows := breakdownRows(t, db, llmID, now)
		require.Len(t, rows, 3, "one row per reported model, as before")

		scaled := func(p models.ModelPrice, factor float64) [4]float64 {
			c := listComponents(vendor, p, breakdownUsage)
			for i := range c {
				c[i] *= factor
			}
			return c
		}
		zeroRow := rows["gpt-5.5-2026-04-23"]
		assert.InDelta(t, aliasList*1.5/10000, zeroRow.TotalCost, 1e-12)
		assert.Greater(t, zeroRow.PromptCost, 0.0)
		assertBreakdown(t, zeroRow, scaled(alias, 1.5), "alias-priced, zero row for the snapshot, sync + batch")

		noRow := rows["gpt-5.5-2026-06-01"]
		assert.Nil(t, noRow.ModelPriceID)
		assertBreakdown(t, noRow, scaled(alias, 1), "alias-priced, no row for the snapshot")

		datedRow := rows["gpt-4o-2024-08-06"]
		assert.InDelta(t, datedList*2/10000, datedRow.TotalCost, 1e-12)
		assertBreakdown(t, datedRow, scaled(dated, 2), "dated-name-priced: unchanged, the alias's price is not used")

		// Every row adds up.
		for model, row := range rows {
			assert.InDelta(t, row.TotalCost, row.PromptCost+row.ResponseCost+row.CacheWriteCost+row.CacheReadCost, 1e-12, model)
		}
	})
}
