package spendanomaly

import (
	"context"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Database failures surface as errors, never as a half-applied run or a
// silently dropped action.
func TestDatabaseErrorsSurface(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, _ := newTestStore(db)
	pub := &fakePublisher{}
	o := NewOutbox(db, pub, "node-1", nil)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())
	ctx := context.Background()

	assert.Error(t, s.Apply(ctx, hourly(t0, []Candidate{breach(app7, TypeHourly, hourWindow(t0), 10000)})))
	assert.Error(t, s.Apply(ctx, hourly(t0, nil, inBand(app7, hourWindow(t0)))))
	_, err = s.Acknowledge(ctx, 1, 1, "x")
	assert.Error(t, err)
	assert.NotErrorIs(t, err, ErrNotFound)
	assert.Error(t, s.CreateMute(ctx, &models.SpendAnomalyMute{ScopeType: "app", ScopeID: 7}))
	_, err = s.ResolveScopeRemoved(ctx, app7.Key())
	assert.Error(t, err)
	_, err = s.SweepRemovedScopes(ctx)
	assert.Error(t, err)
	_, err = s.SweepEdition(ctx, false)
	assert.Error(t, err)
	_, err = o.PublishPending(ctx)
	assert.Error(t, err)
	_, err = o.Prune(ctx)
	assert.Error(t, err)
	_, err = o.Backlog(ctx)
	assert.Error(t, err)
	o.isLeader = func() bool { return true }
	o.pass(ctx) // logs, does not panic
	assert.Empty(t, pub.ids())
}
