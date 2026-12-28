package spendanomaly

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The split by token type prices cache tokens as their record was: at the
// input price when the model has no cache price.
func TestBreakdown_CacheTokensAreNotFree(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, models.InitModels(db))
		from := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		for model, p := range map[string]models.ModelPrice{
			"unset": {CPIT: 2e-6, CPT: 10e-6},
			"set":   {CPIT: 2e-6, CPT: 10e-6, CacheWritePT: 3e-6, CacheReadPT: 1e-6},
		} {
			p.ModelName, p.Vendor = model, string(models.ANTHROPIC)
			require.NoError(t, db.Create(&p).Error)
		}
		prices, err := loadPrices(context.Background(), db)
		require.NoError(t, err)
		want := map[string]map[string]float64{
			"unset": {"prompt": 200, "response": 500, "cache_read": 1600, "cache_write": 600},
			"set":   {"prompt": 200, "response": 500, "cache_read": 800, "cache_write": 900},
		}
		for i, model := range []string{"unset", "set"} {
			start := from.Add(time.Duration(i) * time.Hour)
			require.NoError(t, db.Create(&models.LLMChatRecord{Name: model, Vendor: string(models.ANTHROPIC), Currency: "USD", TimeStamp: start.Add(time.Minute),
				PromptTokens: 100, ResponseTokens: 50, CacheReadPromptTokens: 800, CacheWritePromptTokens: 300, Cost: 1}).Error)
			e := &Evaluator{cfg: EvaluatorConfig{DB: db}}
			b, err := e.breakdown(context.Background(), &runContext{prices: prices},
				&judged{cand: Candidate{Metric: detect.MetricCost, Currency: "USD", Scope: Scope{Type: ScopeOrg}}, from: start, to: start.Add(time.Hour)})
			require.NoError(t, err)
			for kind, usd := range want[model] {
				require.Contains(t, b.dims[DimTokenType], kind, model)
				assert.InDelta(t, usd/1e6*detect.CostScale, b.dims[DimTokenType][kind].actual, 1e-9, "%s %s", model, kind)
			}
		}
	})
}
