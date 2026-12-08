package studio

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Off by default: nothing starts. On: an anomaly the lifecycle commits is
// notified and published on the bus with its outbox event ID, and a deleted
// App's anomaly resolves.
func TestStartSpendAnomalies(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	bus := eventbridge.NewBus()
	admin := models.User{Email: "admin@example.com", Name: "Admin", IsAdmin: true, NotificationsEnabled: true}
	require.NoError(t, db.Create(&admin).Error)
	subs := spendAnomalySubscribers{notifier: services.NewNotificationService(db, "", "", 0, "", "", nil)}
	assert.Nil(t, startSpendAnomalies(config.SpendAnomaliesConfig{}, db, bus, "node-1", subs))
	(*spendAnomalies)(nil).stop()

	a := startSpendAnomalies(config.SpendAnomaliesConfig{Enabled: true, Notifications: true}, db, bus, "node-1", subs)
	require.NotNil(t, a)
	defer a.stop()
	got := make(chan eventbridge.Event, 4)
	sub := bus.Subscribe(spendanomaly.TopicOpened, func(ev eventbridge.Event) { got <- ev })
	defer bus.Unsubscribe(sub)

	require.NoError(t, a.store.Apply(context.Background(), oneBreach(5)))
	var row models.SpendAnomalyOutbox
	require.NoError(t, db.Take(&row).Error)
	select {
	case ev := <-got:
		assert.Equal(t, row.EventID, ev.ID)
		assert.Equal(t, "node-1", ev.Origin)
	case <-time.After(5 * time.Second):
		t.Fatal("the outbox did not publish the event")
	}

	var notified int64
	require.NoError(t, db.Model(&models.Notification{}).Where("notification_id = ?", "cost_anomaly:"+row.EventID+":"+strconv.FormatUint(uint64(admin.ID), 10)).Count(&notified).Error)
	assert.Equal(t, int64(1), notified, "the admin was notified before the event went on the bus")

	require.NoError(t, eventbridge.PublishLocal(bus, "node-1", "system.app.deleted", map[string]any{"object_id": 5}))
	require.Eventually(t, func() bool {
		var a models.SpendAnomaly
		require.NoError(t, db.Take(&a).Error)
		return a.Status == models.SpendAnomalyStatusResolved
	}, 5*time.Second, 20*time.Millisecond)
}

// SPEND_ANOMALIES_NOTIFICATIONS=false: events are still published, nobody is
// notified (AC7).
func TestStartSpendAnomaliesWithoutNotifications(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	bus := eventbridge.NewBus()
	admin := models.User{Email: "admin@example.com", Name: "Admin", IsAdmin: true, NotificationsEnabled: true}
	require.NoError(t, db.Create(&admin).Error)
	a := startSpendAnomalies(config.SpendAnomaliesConfig{Enabled: true}, db, bus, "node-1",
		spendAnomalySubscribers{notifier: services.NewNotificationService(db, "", "", 0, "", "", nil)})
	require.NotNil(t, a)
	defer a.stop()
	got := make(chan eventbridge.Event, 4)
	sub := bus.Subscribe(spendanomaly.TopicOpened, func(ev eventbridge.Event) { got <- ev })
	defer bus.Unsubscribe(sub)

	require.NoError(t, a.store.Apply(context.Background(), oneBreach(5)))
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the outbox did not publish the event")
	}
	var n int64
	require.NoError(t, db.Model(&models.Notification{}).Count(&n).Error)
	assert.Zero(t, n)
}

// oneBreach is an hourly run with one cost breach of App appID.
func oneBreach(appID uint) spendanomaly.RunResult {
	start := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	win := spendanomaly.Window{Granularity: detect.GranularityHour, Start: start, End: start.Add(time.Hour)}
	return spendanomaly.RunResult{
		Kind: spendanomaly.RunHourly, At: start.Add(65 * time.Minute), Window: win,
		Candidates: []spendanomaly.Candidate{{
			Scope: spendanomaly.Scope{Type: spendanomaly.ScopeApp, ID: appID}, Currency: "USD", Metric: detect.MetricCost,
			Type: spendanomaly.TypeHourly, Window: win,
			Verdict: detect.Verdict{Candidate: true, Expected: 10, BandUpper: 20, Floor: 10, Actual: 50, Excess: 40,
				DeviationPct: 400, Severity: detect.SeverityHigh, Confidence: detect.ConfidenceNormal},
		}},
	}
}
