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

// openOne applies one hourly breach of app7 and returns the anomaly.
func openOne(t *testing.T, s *Store, db *gorm.DB) models.SpendAnomaly {
	t.Helper()
	require.NoError(t, s.Apply(context.Background(), hourly(t0, []Candidate{breach(app7, TypeHourly, hourWindow(t0), 10000)})))
	return anomalies(t, db)[0]
}

// Administrator actions: acknowledge and expected emit status_changed with
// the actor and reason, expected keeps the window out of baselines, resolve
// emits resolved (manual).
func TestActions_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := newTestStore(db)
		ctx := context.Background()
		a := openOne(t, s, db)

		got, err := s.Acknowledge(ctx, a.ID, 5, "looking into it")
		require.NoError(t, err)
		assert.Equal(t, models.SpendAnomalyStatusAcknowledged, got.Status)
		assert.Equal(t, uint(5), got.ActorID)
		_, err = s.Acknowledge(ctx, a.ID, 5, "again")
		require.ErrorIs(t, err, ErrInvalidTransition)

		// Detection keeps updating an acknowledged anomaly.
		h := t0.Add(time.Hour)
		require.NoError(t, s.Apply(ctx, hourly(h, []Candidate{breach(app7, TypeHourly, hourWindow(h), 30000)})))
		assert.Equal(t, models.SpendAnomalyStatusAcknowledged, anomalies(t, db)[0].Status)

		got, err = s.MarkExpected(ctx, a.ID, 6, "planned load test")
		require.NoError(t, err)
		assert.Equal(t, models.SpendAnomalyStatusExpected, got.Status)
		ex := mustExclusions(t, db)
		require.Len(t, ex, 2)
		for _, e := range ex {
			if e.WindowStart.Equal(t0) {
				assert.Equal(t, models.SpendExclusionExpected, e.Reason, "expected replaces anomalous")
			}
		}
		_, err = s.Resolve(ctx, a.ID, 6, "no")
		require.ErrorIs(t, err, ErrInvalidTransition)

		rows := outbox(t, db)
		require.Equal(t, []string{TopicOpened, TopicStatusChanged, TopicEscalated, TopicStatusChanged}, topics(rows))
		ack := decode(t, rows[1])
		require.NotNil(t, ack.Change)
		assert.Equal(t, EventChange{Action: ActionAcknowledged, ActorID: 5, Reason: "looking into it"}, *ack.Change)
		assert.Equal(t, StatusAcknowledged, ack.Status)
		exp := decode(t, rows[3])
		assert.Equal(t, ActionExpected, exp.Change.Action)
		assert.Equal(t, StatusExpected, exp.Status)

		_, err = s.Acknowledge(ctx, 9999, 1, "x")
		require.ErrorIs(t, err, ErrNotFound)
	})
}

func TestResolveManual_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := newTestStore(db)
		a := openOne(t, s, db)
		got, err := s.Resolve(context.Background(), a.ID, 3, "fixed")
		require.NoError(t, err)
		assert.Equal(t, models.SpendResolveManual, got.ResolveReason)
		rows := outbox(t, db)
		ev := decode(t, rows[len(rows)-1])
		assert.Equal(t, TopicResolved, ev.Topic)
		assert.Equal(t, ResolveManual, ev.ResolveReason)
		assert.Equal(t, &EventChange{Action: ActionResolved, ActorID: 3, Reason: "fixed"}, ev.Change)
	})
}

// A mute created over an open anomaly emits status_changed (muted) with the
// mute's reason and period, in the mute's transaction, and leaves the
// anomaly as it is; a scope without an open anomaly emits nothing.
func TestCreateMute_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := newTestStore(db)
		ctx := context.Background()
		a := openOne(t, s, db)
		mute := models.SpendAnomalyMute{ScopeType: "app", ScopeID: 7, StartsAt: t0.Add(2 * time.Hour),
			EndsAt: t0.Add(6 * time.Hour), Reason: "load test", CreatedBy: 4}
		require.NoError(t, s.CreateMute(ctx, &mute))
		assert.NotZero(t, mute.ID)
		other := mute
		other.ID, other.ScopeID = 0, 8
		require.NoError(t, s.CreateMute(ctx, &other))
		var n int64
		require.NoError(t, db.Model(&models.SpendAnomalyMute{}).Count(&n).Error)
		assert.Equal(t, int64(2), n)

		rows := outbox(t, db)
		require.Equal(t, []string{TopicOpened, TopicStatusChanged}, topics(rows))
		ev := decode(t, rows[1])
		assert.Equal(t, StatusOpen, ev.Status)
		require.NotNil(t, ev.Change)
		assert.Equal(t, ActionMuted, ev.Change.Action)
		assert.Equal(t, "load test", ev.Change.Reason)
		assert.Equal(t, uint(4), ev.Change.ActorID)
		assert.True(t, ev.Change.StartsAt.Equal(mute.StartsAt))
		assert.True(t, ev.Change.EndsAt.Equal(mute.EndsAt))
		assert.Equal(t, a.Status, anomalies(t, db)[0].Status)
	})
}
