//go:build enterprise

package services

import "testing"

// kq3b.4: the edge budget check's period, as the config sync's
// (TestPricingRegression_EdgeSyncBudgetPeriodAnchors). The check computes it
// with the same calculateBudgetPeriod since TAS-46; this keeps the check's
// own entry in the regression suite.
func TestPricingRegression_EdgeBudgetCheckPeriodAnchors(t *testing.T) {
	assertBudgetPeriodAnchors(t, monthlyBudgetPeriod)
}
