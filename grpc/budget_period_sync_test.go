package grpc

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// budget_period (TAS-46) on the hub: the budget sync sends each App's and
// LLM's own period, seven days for weekly and one for daily, in UTC.
func TestBudgetSyncService_WeeklyAndDailyPeriods(t *testing.T) {
	db := setupBudgetSyncTestDB(t)
	require.NoError(t, db.AutoMigrate(&models.LLM{}))
	bus := eventbridge.NewBus()
	got := make(chan BudgetSyncPayload, 4)
	bus.Subscribe(BudgetSyncTopic, func(event eventbridge.Event) {
		var p BudgetSyncPayload
		require.NoError(t, json.Unmarshal(event.Payload, &p))
		got <- p
	})
	svc := NewBudgetSyncService(db, bus)
	svc.SetEdgeBudgetSource(&fakeEdgeBudget{blocks: map[uint]string{}})
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) // a Wednesday
	svc.now = func() time.Time { return now }

	limit := func(v float64) *float64 { return &v }
	apps := []models.App{
		{Name: "weekly", MonthlyBudget: limit(10), BudgetPeriod: "weekly"},
		{Name: "daily", MonthlyBudget: limit(10), BudgetPeriod: "daily"},
		{Name: "monthly", MonthlyBudget: limit(10)},
	}
	for i := range apps {
		require.NoError(t, db.Create(&apps[i]).Error)
	}
	llms := []models.LLM{
		{Name: "weekly", MonthlyBudget: limit(10), BudgetPeriod: "weekly"},
		{Name: "daily", MonthlyBudget: limit(10), BudgetPeriod: "daily"},
	}
	for i := range llms {
		require.NoError(t, db.Create(&llms[i]).Error)
	}
	for _, a := range apps {
		addSpend(t, db, a.ID, 10000, now.Add(-time.Hour))
	}

	svc.aggregateAndPublish()
	var p BudgetSyncPayload
	select {
	case p = <-got:
	case <-time.After(time.Second):
		t.Fatal("no budget sync published")
	}

	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }
	last := func(d int) time.Time { return time.Date(2026, 12, d, 23, 59, 59, 0, time.UTC) }
	check := func(what string, data AppBudgetData, start, end time.Time) {
		t.Helper()
		assert.True(t, data.PeriodStart.Equal(start), "%s start %v, want %v", what, data.PeriodStart, start)
		assert.True(t, data.PeriodEnd.Equal(end), "%s end %v, want %v", what, data.PeriodEnd, end)
	}
	check("weekly App", p.AppBudgets[uint32(apps[0].ID)], time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC), last(6))
	check("daily App", p.AppBudgets[uint32(apps[1].ID)], day(2), last(2))
	check("monthly App", p.AppBudgets[uint32(apps[2].ID)], day(1), last(31))
	check("weekly LLM", p.LLMBudgets[uint32(llms[0].ID)], time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC), last(6))
	check("daily LLM", p.LLMBudgets[uint32(llms[1].ID)], day(2), last(2))
}

// The incremental tracker starts a fresh sum when an App, and separately an
// LLM, changes from monthly to weekly: spend from before the new window no
// longer counts (and counts again on the way back).
func TestBudgetUsageTracker_PeriodKindChange(t *testing.T) {
	db := setupBudgetSyncTestDB(t)
	now := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC) // Wednesday; the week starts Mon Sep 21
	app := models.App{Name: "switches"}
	require.NoError(t, db.Create(&app).Error)
	const llmID = 7
	for _, r := range []models.LLMChatRecord{
		{AppID: app.ID, LLMID: llmID, Cost: 100, TimeStamp: time.Date(2026, 9, 5, 1, 0, 0, 0, time.UTC)},
		{AppID: app.ID, LLMID: llmID, Cost: 50, TimeStamp: time.Date(2026, 9, 22, 1, 0, 0, 0, time.UTC)},
	} {
		require.NoError(t, db.Create(&r).Error)
	}

	apps := newBudgetUsageTracker()
	llms := newLLMBudgetUsageTracker()
	llm := models.LLM{ID: llmID}
	for _, step := range []struct {
		period string
		want   float64
	}{{"", 150}, {"weekly", 50}, {"monthly", 150}} {
		app.BudgetPeriod, llm.BudgetPeriod = step.period, step.period
		got, err := apps.usage(db, []models.App{app}, now)
		require.NoError(t, err)
		assert.InDelta(t, step.want, got[app.ID].cost, 1e-9, "App %q", step.period)
		gotLLM, err := llms.llmUsage(db, []models.LLM{llm}, now)
		require.NoError(t, err)
		assert.InDelta(t, step.want, gotLLM[llmID].cost, 1e-9, "LLM %q", step.period)
	}
}

// The edge snapshot carries each App's and LLM's budget_period, and the
// LLM's budget_start_date, so an edge can compute the period itself.
func TestControlServer_SnapshotCarriesBudgetPeriod(t *testing.T) {
	server, db := setupTestServer(t, nil)
	server.budgetSyncService.Stop()
	const namespace = "budget-period"
	limit := 10.0
	anchor := time.Date(2026, 11, 5, 15, 30, 0, 0, time.UTC)
	app := models.App{Name: "Weekly App", IsActive: true, Namespace: namespace, MonthlyBudget: &limit, BudgetPeriod: "weekly", BudgetStartDate: &anchor}
	require.NoError(t, db.Create(&app).Error)
	llm := models.LLM{Name: "Weekly LLM", Vendor: models.OPENAI, Active: true, Namespace: namespace, MonthlyBudget: &limit, BudgetPeriod: "weekly", BudgetStartDate: &anchor}
	require.NoError(t, db.Create(&llm).Error)
	plain := models.LLM{Name: "Monthly LLM", Vendor: models.OPENAI, Active: true, Namespace: namespace}
	require.NoError(t, db.Create(&plain).Error)

	snapshot, err := server.getConfigurationSnapshot(namespace)
	require.NoError(t, err)
	var gotApp *pb.AppConfig
	for _, a := range snapshot.Apps {
		if a.Id == uint32(app.ID) {
			gotApp = a
		}
	}
	require.NotNil(t, gotApp)
	assert.Equal(t, "weekly", gotApp.BudgetPeriod)
	require.NoError(t, models.ReadAppBudgetModes(server.db, &app))
	assert.Equal(t, "weekly", appProto(t, server, &app).BudgetPeriod, "pull-on-miss carries it too")

	llmByID := map[uint32]*pb.LLMConfig{}
	for _, l := range snapshot.Llms {
		llmByID[l.Id] = l
	}
	require.Contains(t, llmByID, uint32(llm.ID))
	assert.Equal(t, "weekly", llmByID[uint32(llm.ID)].BudgetPeriod)
	assert.Equal(t, anchor.Format(time.RFC3339), llmByID[uint32(llm.ID)].BudgetStartDate)
	require.Contains(t, llmByID, uint32(plain.ID))
	assert.Empty(t, llmByID[uint32(plain.ID)].BudgetPeriod, "unset stays empty: a monthly LLM's checksum does not move")
	assert.Empty(t, llmByID[uint32(plain.ID)].BudgetStartDate)
}
