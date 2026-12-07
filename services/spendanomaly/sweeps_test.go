package spendanomaly

import (
	"context"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func status(t *testing.T, db *gorm.DB, id uint) models.SpendAnomaly {
	t.Helper()
	var a models.SpendAnomaly
	require.NoError(t, db.Take(&a, id).Error)
	return a
}

// openFor opens an hourly anomaly for scope and returns its id.
func openFor(t *testing.T, s *Store, db *gorm.DB, scope Scope) uint {
	t.Helper()
	require.NoError(t, s.Apply(context.Background(), hourly(t0, []Candidate{breach(scope, TypeHourly, hourWindow(t0), 10000)})))
	var a models.SpendAnomaly
	require.NoError(t, db.Where("scope_type = ? AND scope_id = ?", string(scope.Type), scope.ID).Take(&a).Error)
	return a.ID
}

// A removed scope's open anomalies resolve scope_removed with the name
// snapshot kept (EC-18), from the sweep (deleted and soft-deleted objects).
func TestSweepRemovedScopes_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := newTestStore(db)
		ctx := context.Background()
		// Teams need no other rows on Postgres; Apps and LLMs are checked
		// for ids with no row at all.
		live := models.Group{Name: "live"}
		gone := models.Group{Name: "gone"}
		require.NoError(t, db.Create(&live).Error)
		require.NoError(t, db.Create(&gone).Error)
		require.NoError(t, db.Delete(&gone).Error) // soft delete

		liveID := openFor(t, s, db, Scope{Type: ScopeTeam, ID: live.ID, Name: "live"})
		goneID := openFor(t, s, db, Scope{Type: ScopeTeam, ID: gone.ID, Name: "gone"})
		appID := openFor(t, s, db, Scope{Type: ScopeApp, ID: 998, Name: "deleted app"})
		llmID := openFor(t, s, db, Scope{Type: ScopeLLM, ID: 999, Name: "deleted llm"})
		orgID := openFor(t, s, db, Scope{Type: ScopeOrg, ID: 0, Name: "org"})

		n, err := s.SweepRemovedScopes(ctx)
		require.NoError(t, err)
		assert.Equal(t, 3, n)
		for _, id := range []uint{liveID, orgID} {
			assert.Equal(t, models.SpendAnomalyStatusOpen, status(t, db, id).Status)
		}
		for id, name := range map[uint]string{goneID: "gone", appID: "deleted app", llmID: "deleted llm"} {
			a := status(t, db, id)
			assert.Equal(t, models.SpendAnomalyStatusResolved, a.Status)
			assert.Equal(t, models.SpendResolveScopeRemoved, a.ResolveReason)
			assert.Equal(t, name, a.ScopeName, "the name snapshot is kept")
		}
		n, err = s.SweepRemovedScopes(ctx)
		require.NoError(t, err)
		assert.Zero(t, n)
	})
}

// The deletion subscriber resolves a deleted App's anomalies when its
// system.app.deleted event arrives; relayed copies and bad payloads are
// skipped.
func TestSubscribeDeletions_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := newTestStore(db)
		ctx := context.Background()
		appID := openFor(t, s, db, app7)
		llmID := openFor(t, s, db, Scope{Type: ScopeLLM, ID: 3})
		bus := eventbridge.NewBus()
		stop := s.SubscribeDeletions(ctx, bus)
		defer stop()

		bus.Publish(eventbridge.Event{ID: "r", Topic: "system.llm.deleted", Payload: []byte(`{"object_id":3}`), RelayedFrom: "replica-2"})
		bus.Publish(eventbridge.Event{ID: "b", Topic: "system.app.deleted", Payload: []byte(`{"object_id":0}`)})
		require.NoError(t, eventbridge.PublishLocal(bus, "n1", "system.app.deleted", map[string]any{"object_id": 7}))
		require.Eventually(t, func() bool {
			return status(t, db, appID).Status == models.SpendAnomalyStatusResolved
		}, 5*time.Second, 20*time.Millisecond)
		assert.Equal(t, models.SpendAnomalyStatusOpen, status(t, db, llmID).Status)

		stop()
		require.NoError(t, eventbridge.PublishLocal(bus, "n1", "system.llm.deleted", map[string]any{"object_id": 3}))
		time.Sleep(50 * time.Millisecond)
		assert.Equal(t, models.SpendAnomalyStatusOpen, status(t, db, llmID).Status, "unsubscribed")

		n, err := s.ResolveScopeRemoved(ctx, Key{Type: ScopeLLM, ID: 3})
		require.NoError(t, err)
		assert.Equal(t, 1, n)
	})
}

// With the Team scope inactive (no Enterprise license or Teams), open Team
// anomalies resolve edition_changed (EC-34); other scopes are untouched.
func TestSweepEdition_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := newTestStore(db)
		ctx := context.Background()
		teamID := openFor(t, s, db, Scope{Type: ScopeTeam, ID: 4, Name: "Data team"})
		appID := openFor(t, s, db, app7)

		n, err := s.SweepEdition(ctx, true)
		require.NoError(t, err)
		assert.Zero(t, n)
		assert.Equal(t, models.SpendAnomalyStatusOpen, status(t, db, teamID).Status)

		n, err = s.SweepEdition(ctx, false)
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		a := status(t, db, teamID)
		assert.Equal(t, models.SpendResolveEditionChanged, a.ResolveReason)
		assert.Equal(t, models.SpendAnomalyStatusOpen, status(t, db, appID).Status)
		rows := outbox(t, db)
		ev := decode(t, rows[len(rows)-1])
		assert.Equal(t, ResolveEditionChanged, ev.ResolveReason)
		assert.Equal(t, "Data team", ev.Scope.Name)
	})
}
