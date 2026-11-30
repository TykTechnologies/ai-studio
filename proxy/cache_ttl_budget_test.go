//go:build enterprise
// +build enterprise

package proxy

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

// 1 hour cache writes priced at the 1 hour price take an App over its
// budget, which they would not at the 5 minute price, and the next request
// is refused.
func TestBedrockBridges_1hCacheWritesSpendTheBudget(t *testing.T) {
	// $0.51 spent at the 1 hour price; $0.375 at the 5 minute price.
	require.Greater(t, ttlCostWith1hPrice/10000, 0.45)
	require.Less(t, ttlCostWithout1hPrice/10000, 0.45)

	h, v := ttlHarness(t, ttlWrite1hPT)
	monthly := 0.45
	start := time.Now().AddDate(0, 0, -1)
	require.NoError(t, h.db.Model(&models.App{}).Where("id = ?", h.app.ID).
		Updates(map[string]any{"monthly_budget": monthly, "budget_start_date": start}).Error)
	require.NoError(t, h.proxy.loadResources())

	budgets, ok := h.proxy.budgetService.(budget.Service)
	require.True(t, ok)
	anthropic := bedrockBridges[4]
	resp, body := anthropic.post(h)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	require.Eventually(t, func() bool { return len(h.chatRecords()) == 1 }, 5*time.Second, 20*time.Millisecond)
	require.Eventually(t, func() bool {
		budgets.ClearCache()
		spent, err := budgets.GetMonthlySpending(h.app.ID, start, time.Now().Add(time.Minute))
		return err == nil && spent > monthly
	}, 5*time.Second, 20*time.Millisecond, "the 1 hour writes are spent")

	resp, body = anthropic.post(h)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, "the spent budget refuses the next request: %s", body)
	assert.Contains(t, string(body), "Budget limit exceeded")
	assert.Len(t, v.calls(), 1, "AWS is called for the first request only")
}
