package grpc

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/ledger"
)

// Switching the ledger on or off makes edges Pending; its retention does not,
// as only the hub has it.
func TestLedgerSettingsChangeMarksEdgesPending(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("Community Edition has no ledger")
	}
	t.Setenv("TYK_AI_SECRET_KEY", "ledger-test-key")
	server, db := setupTestServer(t, nil)
	require.NoError(t, models.EnsureStarterTaxonomy(db))
	bus := eventbridge.NewBus()
	server.eventBus = bus
	server.subscribeToConfigChanges()
	emit := services.NewSystemEventEmitter(bus, "control")
	edge := models.EdgeInstance{EdgeID: "edge-ledger", Namespace: models.DefaultNamespace, Status: models.EdgeStatusConnected}
	require.NoError(t, db.Create(&edge).Error)
	server.onConfigurationChanged(topicLedgerSettingsChanged, eventbridge.Event{ID: "seed"})

	save := func(enabled bool, days int) (syncStatus func() string) {
		require.NoError(t, db.Model(&edge).Update("sync_status", models.EdgeSyncStatusInSync).Error)
		_, _, err := ledger.Save(db, enabled, days)
		require.NoError(t, err)
		runs := server.configCoalesce.recomputes.Load()
		emit.EmitLedgerSettingsChanged(1)
		require.Eventually(t, func() bool { return server.configCoalesce.recomputes.Load() > runs }, 10*time.Second, 20*time.Millisecond)
		return func() string {
			var e models.EdgeInstance
			require.NoError(t, db.First(&e, edge.ID).Error)
			return e.SyncStatus
		}
	}
	pending := func(enabled bool, days int) {
		t.Helper()
		status := save(enabled, days)
		assert.Eventually(t, func() bool { return status() == models.EdgeSyncStatusPending }, 5*time.Second, 20*time.Millisecond)
	}
	pending(true, 3)
	status := save(true, 2)
	assert.Never(t, func() bool { return status() == models.EdgeSyncStatusPending }, 500*time.Millisecond, 50*time.Millisecond)
	pending(false, 2)
}
