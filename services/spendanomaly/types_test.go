package spendanomaly

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
)

// Metric precedence for one candidate per CandidateKey: cost, then tokens,
// then requests; an unknown metric never wins.
func TestMetricPrecedes(t *testing.T) {
	order := []Metric{detect.MetricCost, detect.MetricTokens, detect.MetricRequests}
	for i, a := range order {
		for j, b := range order {
			assert.Equal(t, i < j, MetricPrecedes(a, b), "%s over %s", a, b)
		}
		assert.True(t, MetricPrecedes(a, "bogus"), "%s over an unknown metric", a)
		assert.False(t, MetricPrecedes("bogus", a), "an unknown metric over %s", a)
	}
}

// Candidates on different metrics for the same scope, currency and window
// share a key; another currency or window does not.
func TestCandidateKeyIgnoresMetric(t *testing.T) {
	start := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	c := Candidate{Scope: Scope{Type: ScopeApp, ID: 3, Name: "a"}, Currency: "USD", Metric: detect.MetricTokens,
		Window: Window{Granularity: detect.GranularityHour, Start: start, End: start.Add(time.Hour)}}
	d := c
	d.Metric, d.Scope.Name = detect.MetricRequests, "renamed"
	assert.Equal(t, c.Key(), d.Key())

	d.Currency = "EUR"
	assert.NotEqual(t, c.Key(), d.Key())
	d = c
	d.Window.Start = start.Add(time.Hour)
	assert.NotEqual(t, c.Key(), d.Key())
}
