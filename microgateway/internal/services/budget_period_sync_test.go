package services

import (
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	mgmtpb "github.com/TykTechnologies/midsommar/v2/proto/microgateway_management"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// budget_period (TAS-46) arrives with the config: an App's on AppConfig, an
// LLM's with its anchor on LLMConfig; unset stays "".
func TestEdgeSyncService_StoresBudgetPeriod(t *testing.T) {
	db := setupEdgeSyncTestDB(t)
	now := timestamppb.New(time.Now())
	snapshot := &pb.ConfigurationSnapshot{
		Version:      "1",
		SnapshotTime: timestamppb.Now(),
		Llms: []*pb.LLMConfig{
			{Id: 1, Name: "weekly", Slug: "weekly", Vendor: "openai", IsActive: true, MonthlyBudget: 10,
				BudgetPeriod: "weekly", BudgetStartDate: "2026-11-05T15:30:00Z", CreatedAt: now, UpdatedAt: now},
			{Id: 2, Name: "plain", Slug: "plain", Vendor: "openai", IsActive: true, CreatedAt: now, UpdatedAt: now},
		},
		Apps: []*pb.AppConfig{
			{Id: 1, Name: "daily", IsActive: true, MonthlyBudget: 5, BudgetPeriod: "daily", CreatedAt: now, UpdatedAt: now},
			{Id: 2, Name: "plain", IsActive: true, CreatedAt: now, UpdatedAt: now},
		},
	}
	require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(snapshot))

	var llm, plainLLM database.LLM
	require.NoError(t, db.First(&llm, 1).Error)
	assert.Equal(t, "weekly", llm.BudgetPeriod)
	require.NotNil(t, llm.BudgetStartDate)
	assert.True(t, llm.BudgetStartDate.Equal(time.Date(2026, 11, 5, 15, 30, 0, 0, time.UTC)))
	require.NoError(t, db.First(&plainLLM, 2).Error)
	assert.Empty(t, plainLLM.BudgetPeriod)
	assert.Nil(t, plainLLM.BudgetStartDate)

	var app, plainApp database.App
	require.NoError(t, db.First(&app, 1).Error)
	assert.Equal(t, "daily", app.BudgetPeriod)
	require.NoError(t, db.First(&plainApp, 2).Error)
	assert.Empty(t, plainApp.BudgetPeriod)

	// A later snapshot changes it.
	snapshot.Apps[0].BudgetPeriod = "weekly"
	snapshot.Version = "2"
	require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(snapshot))
	require.NoError(t, db.First(&app, 1).Error)
	assert.Equal(t, "weekly", app.BudgetPeriod)
}

// An App a gateway plugin stores (StoreApp) carries it too.
func TestStoreApp_BudgetPeriod(t *testing.T) {
	db, server := setupStoreAppTestDB(t)
	defer database.Close(db)
	_, err := server.StoreApp(boundTo(1), &mgmtpb.StoreAppRequest{
		Context: &mgmtpb.PluginContext{PluginId: 1, MethodScope: "apps.write"},
		AppId:   7, Name: "weekly", IsActive: true, MonthlyBudget: 3, BudgetPeriod: "weekly",
	})
	require.NoError(t, err)
	var app database.App
	require.NoError(t, db.First(&app, 7).Error)
	assert.Equal(t, "weekly", app.BudgetPeriod)
}

// The full credential sync stores it as pull-on-miss does, and a change to
// it alone is stored (the App's fingerprint covers every field).
func TestStoreApps_BudgetPeriod(t *testing.T) {
	db := setupEdgeSyncTestDB(t)
	now := timestamppb.New(time.Now())
	app := &pb.AppConfig{Id: 9, Name: "synced", IsActive: true, MonthlyBudget: 2, BudgetPeriod: "daily", CreatedAt: now, UpdatedAt: now}
	require.NoError(t, storeApps(db, []*pb.AppConfig{app}))
	var stored database.App
	require.NoError(t, db.First(&stored, 9).Error)
	assert.Equal(t, "daily", stored.BudgetPeriod)

	app.BudgetPeriod = "weekly"
	require.NoError(t, storeApps(db, []*pb.AppConfig{app}))
	require.NoError(t, db.First(&stored, 9).Error)
	assert.Equal(t, "weekly", stored.BudgetPeriod)
}
