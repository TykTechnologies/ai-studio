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

	// save returns the edge's status after the recompute the change causes.
	save := func(enabled bool, days int) string {
		t.Helper()
		require.NoError(t, db.Model(&edge).Update("sync_status", models.EdgeSyncStatusInSync).Error)
		_, _, err := ledger.Save(db, enabled, days, ledger.Optional{})
		require.NoError(t, err)
		runs := server.configCoalesce.finished.Load()
		emit.EmitLedgerSettingsChanged(1)
		require.Eventually(t, func() bool { return server.configCoalesce.finished.Load() > runs }, 10*time.Second, 20*time.Millisecond)
		var e models.EdgeInstance
		require.NoError(t, db.First(&e, edge.ID).Error)
		return e.SyncStatus
	}
	assert.Equal(t, models.EdgeSyncStatusPending, save(true, 3), "switched on")
	assert.Equal(t, models.EdgeSyncStatusInSync, save(true, 2), "only the retention")
	assert.Equal(t, models.EdgeSyncStatusPending, save(false, 2), "switched off")
}
