package spendanomaly

import (
	"context"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// S2 (TAS-65) acceptance end to end: trafficgen datasets, the roller, the
// real detector and the real lifecycle store with its outbox, on SQLite and
// Postgres. The events checked are the outbox rows, which the publisher
// delivers in order.

// storeScenario is a scenario whose evaluator writes through the store.
func storeScenario(t *testing.T, db *gorm.DB, name string, tweak func(*EvaluatorConfig)) (*scenario, *Store) {
	t.Helper()
	store := NewStore(db)
	s := newScenario(t, db, name, 1, func(c *EvaluatorConfig) {
		c.Lifecycle = store
		if tweak != nil {
			tweak(c)
		}
	})
	return s, store
}

// runHoursAfter evaluates the n hours after the dataset's event window.
func (s *scenario) runHoursAfter(t *testing.T, n int) {
	t.Helper()
	for h := 1; h <= n; h++ {
		_, err := s.ev.RunAt(context.Background(), s.ds.EventEnd.Add(time.Duration(h)*time.Hour+EvalGrace))
		require.NoError(t, err)
	}
}

// eventsOf are the topics of an anomaly's events, in order.
func eventsOf(t *testing.T, db *gorm.DB, id uint) []string {
	t.Helper()
	var out []string
	for _, r := range outbox(t, db) {
		if r.AnomalyID == id {
			out = append(out, r.Topic)
		}
	}
	return out
}

func count(xs []string, x string) int {
	n := 0
	for _, v := range xs {
		if v == x {
			n++
		}
	}
	return n
}

// AC1: the spike opens one App anomaly whose cost.anomaly.opened payload
// validates against the schema and carries the window, amounts and links.
func TestS2OpenedEventMatchesTheSchema_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := storeScenario(t, db, "spike", nil)
		s.run(t)
		as := anomalies(t, db)
		require.Len(t, as, 1)
		rows := outbox(t, db)
		require.Len(t, rows, 1)
		require.Equal(t, TopicOpened, rows[0].Topic)
		ev := decode(t, rows[0])
		assert.Equal(t, ScopeApp, ev.Scope.Type)
		assert.Equal(t, s.app("app"), ev.Scope.ID)
		assert.True(t, ev.Window.Start.Equal(s.ds.EventStart))
		assert.Equal(t, StatusOpen, ev.Status)
		assert.Greater(t, ev.Actual, ev.BandUpper)
		assert.NotEmpty(t, ev.Contributors)
		assert.ElementsMatch(t, []string{"llm", "org"}, func() []string {
			var out []string
			for _, r := range ev.RelatedScopes {
				out = append(out, r.Type)
			}
			return out
		}())
	})
}

// AC2: a 6-hour spike gives one anomaly with one opened, at most one
// escalated and then one resolved (back_in_band), in that order. It is not
// resolved while its day is still projected over the daily band (.126):
// three quiet hours leave it open while the early signal of the same
// instants breaches, and it resolves on the first quiet hour after the
// projection is back in band. Nothing reopens it, through the next day's
// daily run of the spike's day.
func TestS2SixHourSpikeOpensOnceAndResolvesBackInBand_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := storeScenario(t, db, "loop", nil)
		s.run(t)
		var appID uint
		{
			var app []models.SpendAnomaly
			require.NoError(t, db.Where("scope_type = ?", "app").Find(&app).Error)
			require.Len(t, app, 1)
			appID = app[0].ID
		}
		// The quiet hours through the daily run of the spike's day (00:05).
		var lastBreach, firstInBand time.Time
		for h := 1; h <= 18; h++ {
			at := s.ds.EventEnd.Add(time.Duration(h)*time.Hour + EvalGrace)
			res, err := s.ev.RunAt(context.Background(), at)
			require.NoError(t, err)
			for _, r := range res {
				for _, c := range r.Candidates {
					if c.Scope.Type == ScopeApp && c.Type == TypeEarlySignal {
						lastBreach = at
					}
				}
			}
			var a models.SpendAnomaly
			require.NoError(t, db.First(&a, appID).Error)
			if h == 3 {
				require.False(t, lastBreach.IsZero(), "the day is still projected over its band after three quiet hours")
				assert.Equal(t, models.SpendAnomalyStatusOpen, a.Status, "not resolved while the day breaches")
				assert.GreaterOrEqual(t, a.InBandCount, resolveAfterInBand)
			}
			if a.Status != models.SpendAnomalyStatusOpen && firstInBand.IsZero() {
				firstInBand = at
			}
		}
		require.False(t, firstInBand.IsZero(), "resolved once the day is back in band")
		assert.Equal(t, lastBreach.Add(time.Hour), firstInBand, "resolved on the first quiet hour after the projection is back in band")

		var a models.SpendAnomaly
		require.NoError(t, db.First(&a, appID).Error)
		assert.Equal(t, models.SpendAnomalyStatusResolved, a.Status)
		assert.Equal(t, models.SpendResolveBackInBand, a.ResolveReason)
		assert.Equal(t, models.SpendAnomalyTypeHourly, a.Type)
		topics := eventsOf(t, db, a.ID)
		want := []string{TopicOpened, TopicResolved}
		if count(topics, TopicEscalated) == 1 {
			want = []string{TopicOpened, TopicEscalated, TopicResolved}
		}
		require.Equal(t, want, topics)
		for _, r := range outbox(t, db) {
			if r.AnomalyID == a.ID && r.Topic == TopicResolved {
				assert.Equal(t, ResolveBackInBand, decode(t, r).ResolveReason)
			}
		}
	})
}

// .126: when the spike makes the whole day breach, its last hour (23) is not
// a resolve either: the daily run of the same instant (00:05) judges the
// completed day over its band. The anomaly resolves on the first quiet hour
// of the next day, with no escalated reopen by the daily run.
func TestS2SpikeDayOverItsBandHoldsTheResolveUntilTheNextDay_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := storeScenario(t, db, "loop", nil)
		// Three times the spike hours' records: the day as a whole goes over
		// its daily band, the quiet hours after the spike stay in band.
		var spike []models.LLMChatRecord
		require.NoError(t, db.Where("time_stamp >= ? AND time_stamp < ?", s.ds.EventStart, s.ds.EventEnd).Find(&spike).Error)
		require.NotEmpty(t, spike)
		for range 2 {
			copies := make([]models.LLMChatRecord, len(spike))
			for i, r := range spike {
				r.Model = gorm.Model{}
				r.ID = 0
				copies[i] = r
			}
			require.NoError(t, db.CreateInBatches(copies, 500).Error)
		}
		s.run(t)
		var app []models.SpendAnomaly
		require.NoError(t, db.Where("scope_type = ?", "app").Find(&app).Error)
		require.Len(t, app, 1)
		id := app[0].ID

		nextDay := s.ds.EventStart.Truncate(24 * time.Hour).Add(24 * time.Hour)
		var daily bool
		for at := s.ds.EventEnd.Add(time.Hour + EvalGrace); !at.After(nextDay.Add(EvalGrace)); at = at.Add(time.Hour) {
			res, err := s.ev.RunAt(context.Background(), at)
			require.NoError(t, err)
			for _, r := range res {
				daily = daily || r.Kind == RunDaily && len(r.Candidates) > 0
			}
		}
		require.True(t, daily, "the completed day is over its band")
		var a models.SpendAnomaly
		require.NoError(t, db.First(&a, id).Error)
		assert.Equal(t, models.SpendAnomalyStatusOpen, a.Status, "hour 23 does not resolve while its day breaches")

		_, err := s.ev.RunAt(context.Background(), nextDay.Add(time.Hour+EvalGrace))
		require.NoError(t, err)
		require.NoError(t, db.First(&a, id).Error)
		assert.Equal(t, models.SpendAnomalyStatusResolved, a.Status)
		assert.Equal(t, models.SpendResolveBackInBand, a.ResolveReason)
		topics := eventsOf(t, db, id)
		require.NotEmpty(t, topics)
		assert.Equal(t, TopicOpened, topics[0])
		assert.Equal(t, TopicResolved, topics[len(topics)-1])
		assert.Equal(t, 1, count(topics, TopicResolved), "%v", topics)
		assert.LessOrEqual(t, count(topics, TopicEscalated), 1, "%v", topics)
	})
}

// AC3, EC-22: an early signal the completed day confirms stays one anomaly
// with one opened event and becomes the daily anomaly.
func TestS2EarlySignalConfirmedByTheDay_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := storeScenario(t, db, "early_signal_confirmed", nil)
		s.run(t)
		day := s.ds.EventStart
		early := dayAnomaly(t, db, day)
		require.NotNil(t, early)
		assert.Equal(t, models.SpendAnomalyTypeEarlySignal, early.Type)

		_, err := s.ev.RunAt(context.Background(), day.Add(24*time.Hour+EvalGrace))
		require.NoError(t, err)
		confirmed := dayAnomaly(t, db, day)
		require.NotNil(t, confirmed)
		assert.Equal(t, early.ID, confirmed.ID, "one anomaly")
		assert.Equal(t, models.SpendAnomalyTypeDaily, confirmed.Type)
		assert.Equal(t, models.SpendAnomalyStatusOpen, confirmed.Status)
		assert.Equal(t, []string{TopicOpened}, eventsOf(t, db, early.ID), "confirming raises no event")
	})
}

// AC3: an early signal whose day ends in band resolves projection_not_met.
func TestS2EarlySignalNotMetByTheDay_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := storeScenario(t, db, "early_signal_fades", nil)
		s.run(t)
		day := s.ds.EventStart
		early := dayAnomaly(t, db, day)
		require.NotNil(t, early)
		require.Equal(t, models.SpendAnomalyTypeEarlySignal, early.Type)

		_, err := s.ev.RunAt(context.Background(), day.Add(24*time.Hour+EvalGrace))
		require.NoError(t, err)
		got := dayAnomaly(t, db, day)
		assert.Equal(t, models.SpendAnomalyStatusResolved, got.Status)
		assert.Equal(t, models.SpendResolveProjectionNotMet, got.ResolveReason)
		assert.Equal(t, []string{TopicOpened, TopicResolved}, eventsOf(t, db, early.ID))
	})
}

// dayAnomaly is the day-granularity anomaly of the scenario's App for day.
func dayAnomaly(t *testing.T, db *gorm.DB, day time.Time) *models.SpendAnomaly {
	t.Helper()
	var out *models.SpendAnomaly
	for _, a := range anomalies(t, db) {
		if a.ScopeType == "app" && a.Granularity == "day" && a.WindowStart.UTC().Equal(day.UTC()) {
			require.Nil(t, out, "one day anomaly")
			a := a
			out = &a
		}
	}
	return out
}

// AC4, EC-21: a breach within 24 hours of a back-in-band resolve reopens
// the anomaly as an escalation, on the new window.
func TestS2RelapseReopensAsEscalation_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := storeScenario(t, db, "relapse", nil)
		s.run(t)
		var app []models.SpendAnomaly
		require.NoError(t, db.Where("scope_type = ?", "app").Find(&app).Error)
		require.Len(t, app, 1, "reopened, not a second anomaly")
		a := app[0]
		topics := eventsOf(t, db, a.ID)
		require.Equal(t, []string{TopicOpened, TopicResolved, TopicEscalated}, topics[:3], "%v", topics)
		assert.Equal(t, 1, count(topics, TopicOpened), "%v", topics)
		assert.Equal(t, models.SpendAnomalyStatusOpen, a.Status)
		assert.False(t, a.WindowStart.UTC().Equal(s.ds.EventStart), "the reopen moves the anomaly to the new breach")
	})
}

// AC12: deleting the App resolves its open anomaly scope_removed.
func TestS2DeletedAppResolvesScopeRemoved_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, store := storeScenario(t, db, "spike", nil)
		s.run(t)
		require.NoError(t, db.Delete(&models.App{}, s.app("app")).Error)
		n, err := store.SweepRemovedScopes(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		as := anomalies(t, db)
		require.Len(t, as, 1)
		assert.Equal(t, models.SpendAnomalyStatusResolved, as[0].Status)
		assert.Equal(t, models.SpendResolveScopeRemoved, as[0].ResolveReason)
		assert.Equal(t, []string{TopicOpened, TopicResolved}, eventsOf(t, db, as[0].ID))
	})
}

// EC-23: a spike while detection is off never alerts after it is switched
// back on, at any granularity: hourly resumes with the first hour starting
// at or after EnabledSince; the day in progress (daily and early signal) is
// skipped, and the next UTC day resumes normally.
func TestS2DetectionOffThenOnSkipsTheOffPeriod_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		set := &settingsFake{s: models.SpendAnomalySettings{Enabled: false, Sensitivity: "medium"}}
		s, _ := storeScenario(t, db, "loop", func(c *EvaluatorConfig) { c.Settings = set })
		s.run(t) // the spike, event+0h..6h, while off
		assert.Empty(t, anomalies(t, db), "off during the spike")

		// Back on at event+6h, after the spike.
		since := s.ds.EventEnd
		// Nothing writes the state row while detection is off.
		res := db.Model(&models.SpendAnomalyState{}).Where("id = ?", models.SpendAnomalyStateID).Update("enabled_since", since)
		require.NoError(t, res.Error)
		if res.RowsAffected == 0 {
			require.NoError(t, db.Create(&models.SpendAnomalyState{ID: models.SpendAnomalyStateID, EnabledSince: &since}).Error)
		}
		set.s.Enabled = true
		ctx := context.Background()
		for at := since.Add(EvalGrace); !at.After(s.ds.EventStart.Add(48*time.Hour + EvalGrace)); at = at.Add(15 * time.Minute) {
			_, err := s.ev.RunAt(ctx, at)
			require.NoError(t, err)
		}
		assert.Empty(t, anomalies(t, db), "nothing from the off period: hourly, daily or early signal")
		assert.Empty(t, outbox(t, db))
	})
}
