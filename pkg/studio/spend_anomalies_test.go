package studio

import (
	"context"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Off by default: nothing starts. On: an anomaly the lifecycle commits is
// published on the bus with its outbox event ID, and a deleted App's
// anomaly resolves.
func TestStartSpendAnomalies(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	bus := eventbridge.NewBus()
	assert.Nil(t, startSpendAnomalies(config.SpendAnomaliesConfig{}, db, bus, "node-1"))
	(*spendAnomalies)(nil).stop()

	a := startSpendAnomalies(config.SpendAnomaliesConfig{Enabled: true}, db, bus, "node-1")
	require.NotNil(t, a)
	defer a.stop()
	got := make(chan eventbridge.Event, 4)
	sub := bus.Subscribe(spendanomaly.TopicOpened, func(ev eventbridge.Event) { got <- ev })
	defer bus.Unsubscribe(sub)

	start := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	win := spendanomaly.Window{Granularity: detect.GranularityHour, Start: start, End: start.Add(time.Hour)}
	require.NoError(t, a.store.Apply(context.Background(), spendanomaly.RunResult{
		Kind: spendanomaly.RunHourly, At: start.Add(65 * time.Minute), Window: win,
		Candidates: []spendanomaly.Candidate{{
			Scope: spendanomaly.Scope{Type: spendanomaly.ScopeApp, ID: 5}, Currency: "USD", Metric: detect.MetricCost,
			Type: spendanomaly.TypeHourly, Window: win,
			Verdict: detect.Verdict{Candidate: true, Expected: 10, BandUpper: 20, Floor: 10, Actual: 50, Excess: 40,
				DeviationPct: 400, Severity: detect.SeverityHigh, Confidence: detect.ConfidenceNormal},
		}},
	}))
	var row models.SpendAnomalyOutbox
	require.NoError(t, db.Take(&row).Error)
	select {
	case ev := <-got:
		assert.Equal(t, row.EventID, ev.ID)
		assert.Equal(t, "node-1", ev.Origin)
	case <-time.After(5 * time.Second):
		t.Fatal("the outbox did not publish the event")
	}

	require.NoError(t, eventbridge.PublishLocal(bus, "node-1", "system.app.deleted", map[string]any{"object_id": 5}))
	require.Eventually(t, func() bool {
		var a models.SpendAnomaly
		require.NoError(t, db.Take(&a).Error)
		return a.Status == models.SpendAnomalyStatusResolved
	}, 5*time.Second, 20*time.Millisecond)
}
