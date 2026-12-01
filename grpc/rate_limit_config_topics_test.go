package grpc

import (
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/stretchr/testify/require"
)

// Saving rate-limit settings or an LLM's rate-limit rules recomputes the
// namespaces' snapshots (TAS-50): both reach the control server's config
// topics.
func TestRateLimitChangesRecomputeSnapshots(t *testing.T) {
	server, db := setupTestServer(t, nil)
	llms := createTestLLMs(db, "")
	service := services.NewService(db)
	bus := eventbridge.NewBus()
	service.SetEventBus(bus)
	server.eventBus = bus
	server.subscribeToConfigChanges()

	recomputed := func() bool {
		var n int64
		require.NoError(t, db.Model(&models.NamespaceSyncStatus{}).Where("namespace = ?", models.DefaultNamespace).Count(&n).Error)
		return n > 0
	}
	reset := func() {
		require.NoError(t, db.Unscoped().Where("1 = 1").Delete(&models.NamespaceSyncStatus{}).Error)
		require.False(t, recomputed())
	}

	reset()
	_, err := service.UpsertRateLimitSettings("default", services.RateLimitSettingsInput{Backend: "memory", FailOpen: true})
	require.NoError(t, err)
	require.Eventually(t, recomputed, 3*time.Second, 50*time.Millisecond, "settings change")

	reset()
	_, err = service.ReplaceLLMRateLimitRules(llms[0].ID, 0, []models.LLMRateLimitRule{{Name: "r", Enabled: true, LimitType: "requests", LimitValue: 1, Dimensions: []string{"global"}}}, 1)
	require.NoError(t, err)
	require.Eventually(t, recomputed, 3*time.Second, 50*time.Millisecond, "rules change")
}
