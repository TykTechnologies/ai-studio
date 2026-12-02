//go:build enterprise
// +build enterprise

package services

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// budget_period on the edge (TAS-46): a weekly App synced from the hub is
// refused once its spend in the current seven-day UTC window reaches the
// budget, and allowed again in the next window.
func TestEdgeBudget_WeeklyAppBlocksThenRenews(t *testing.T) {
	db, repo := setupBudgetServiceTestDB(t)
	svc := NewDatabaseBudgetService(db, repo, nil).(*DatabaseBudgetService)
	svc.budgetBlocks = &BudgetBlocks{blocks: map[uint]string{}}
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) // Wednesday
	svc.now = func() time.Time { return now }

	app := &database.App{Name: "weekly", IsActive: true, MonthlyBudget: 10, BudgetPeriod: "weekly"}
	require.NoError(t, db.Create(app).Error)

	require.NoError(t, svc.RecordUsage(app.ID, nil, 100, 60000, 50, 50)) // $6
	_, _, err := svc.CheckBudgetStatus(app.ID, nil, 1)
	require.NoError(t, err, "$6 + $1 of $10")
	require.NoError(t, svc.RecordUsage(app.ID, nil, 100, 40000, 50, 50)) // $4: $10 spent
	_, _, err = svc.CheckBudgetStatus(app.ID, nil, 0.01)
	require.Error(t, err, "the week's budget is spent")

	var row database.BudgetUsage
	require.NoError(t, db.Where("app_id = ?", app.ID).First(&row).Error)
	assert.True(t, row.PeriodStart.Equal(time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)), "keyed by the ISO week: %v", row.PeriodStart)
	assert.True(t, row.PeriodEnd.Equal(time.Date(2026, 12, 6, 23, 59, 59, 0, time.UTC)), "%v", row.PeriodEnd)

	// Sunday's last second is still this week; Monday 00:00 UTC is a new one.
	now = time.Date(2026, 12, 6, 23, 59, 59, 0, time.UTC)
	_, _, err = svc.CheckBudgetStatus(app.ID, nil, 0.01)
	require.Error(t, err)
	now = time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	spent, limit, err := svc.CheckBudgetStatus(app.ID, nil, 1)
	require.NoError(t, err, "a new week")
	assert.Zero(t, spent)
	assert.Equal(t, 10.0, limit)

	status, err := svc.GetBudgetStatus(app.ID, nil)
	require.NoError(t, err)
	assert.True(t, status.PeriodStart.Equal(now))
}

// The hub's budget sync and the edge's own recording key a weekly (and a
// daily) App's usage by the same period: one row, the larger figure, then
// the edge's spend added to it.
func TestEdgeBudget_SyncAndRecordShareWeeklyAndDailyKeys(t *testing.T) {
	for _, kind := range []budget.PeriodKind{budget.PeriodWeekly, budget.PeriodDaily} {
		t.Run(string(kind), func(t *testing.T) {
			db, repo := setupBudgetServiceTestDB(t)
			svc := NewDatabaseBudgetService(db, repo, nil).(*DatabaseBudgetService)
			svc.budgetBlocks = &BudgetBlocks{blocks: map[uint]string{}}
			now := time.Now().UTC().Truncate(time.Second)
			svc.now = func() time.Time { return now }
			anchor := now.AddDate(0, 0, -10)
			app := &database.App{Name: string(kind), IsActive: true, MonthlyBudget: 100, BudgetPeriod: string(kind), BudgetStartDate: &anchor}
			require.NoError(t, db.Create(app).Error)

			// The hub computes the period with the shared helper (grpc's
			// calculateBudgetPeriod) and sends it in AppBudgets.
			hubStart, hubEnd := budget.SyncPeriod(kind, &anchor, now)
			handler := NewBudgetSyncHandler(db)
			handler.HandleBudgetSync(createBudgetSyncEvent(BudgetSyncPayload{
				AppBudgets:       map[uint32]AppBudgetData{uint32(app.ID): {Usage: 5, PeriodStart: hubStart, PeriodEnd: hubEnd}},
				ControlTimestamp: now,
				SequenceNumber:   1,
			}))
			require.NoError(t, svc.RecordUsage(app.ID, nil, 10, 20000, 5, 5)) // $2 on the edge

			var rows []database.BudgetUsage
			require.NoError(t, db.Where("app_id = ?", app.ID).Find(&rows).Error)
			require.Len(t, rows, 1, "one period key for the hub's figure and the edge's spend")
			assert.True(t, rows[0].PeriodStart.Equal(hubStart))
			assert.True(t, rows[0].PeriodEnd.Equal(hubEnd))
			assert.InDelta(t, 70000, rows[0].TotalCost, 1e-6, "$5 from the hub, then $2 here")
			spent, _, err := svc.CheckBudgetStatus(app.ID, nil, 0)
			require.NoError(t, err)
			assert.InDelta(t, 7, spent, 1e-9)
		})
	}
}

// A weekly LLM budget anchored on a Thursday is enforced from its config
// before the first budget sync names its period, and renews on the anchor
// weekday.
func TestEdgeBudget_WeeklyLLMBeforeFirstSync(t *testing.T) {
	db, repo := setupBudgetServiceTestDB(t)
	svc := NewDatabaseBudgetService(db, repo, nil).(*DatabaseBudgetService)
	svc.budgetBlocks = &BudgetBlocks{blocks: map[uint]string{}}
	svc.llmBlocks = &BudgetBlocks{blocks: map[uint]string{}}
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) // Wednesday
	clock := func() time.Time { return now }
	svc.now = clock
	svc.llmSpend = NewLLMBudgetSpend()
	svc.llmSpend.now = clock

	anchor := time.Date(2026, 11, 5, 15, 30, 0, 0, time.UTC) // a Thursday
	llm := &database.LLM{Name: "weekly", Slug: "weekly", Vendor: "openai", IsActive: true, MonthlyBudget: 1, BudgetPeriod: "weekly", BudgetStartDate: &anchor}
	require.NoError(t, db.Create(llm).Error)
	app := &database.App{Name: "app", IsActive: true}
	require.NoError(t, db.Create(app).Error)

	require.NoError(t, svc.RecordUsage(app.ID, &llm.ID, 10, 10000, 5, 5)) // $1
	_, _, err := svc.CheckBudgetStatus(app.ID, &llm.ID, 0)
	require.Error(t, err, "the LLM's week (from Thursday Nov 26) is spent")

	now = time.Date(2026, 12, 2, 23, 59, 59, 0, time.UTC) // still in the week
	_, _, err = svc.CheckBudgetStatus(app.ID, &llm.ID, 0)
	require.Error(t, err)
	now = time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC) // Thursday: a new week
	_, _, err = svc.CheckBudgetStatus(app.ID, &llm.ID, 0)
	require.NoError(t, err, "renews on the anchor weekday, not on Monday or the 1st")
}

// An unset or unknown period is the monthly period, as before.
func TestEdgeBudget_EmptyAndUnknownPeriodAreMonthly(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	anchor := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	wantStart, wantEnd := budget.SyncPeriod(budget.PeriodMonthly, &anchor, now)
	for _, p := range []string{"", "monthly", "fortnightly"} {
		start, end := calculateBudgetPeriod(p, &anchor, now)
		assert.True(t, start.Equal(wantStart) && end.Equal(wantEnd), "%q: %v .. %v", p, start, end)
	}
}

// The budget summary's apps_over_budget is each App's spend in its current
// period (TAS-46): a weekly App over budget only in an earlier week of this
// month is not listed, one over budget in a current week that began last
// month is listed once, and a monthly App as before.
func TestEdgeBudgetSummary_OverBudgetIsTheCurrentPeriod(t *testing.T) {
	type spend struct {
		kind    budget.PeriodKind
		at      time.Time
		dollars float64
	}
	cases := []struct {
		name string
		now  time.Time
		apps map[string][]spend // name: weekly unless it starts with "monthly"
		want map[string]float64
	}{
		{
			name: "earlier week this month",
			now:  time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC), // the week began Mon Dec 14
			apps: map[string][]spend{
				"ended":   {{budget.PeriodWeekly, time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC), 9}, {budget.PeriodWeekly, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC), 8}, {budget.PeriodWeekly, time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC), 1}},
				"monthly": {{budget.PeriodMonthly, time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), 7}},
			},
			want: map[string]float64{"monthly": 7},
		},
		{
			name: "current week began last month",
			now:  time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC), // the week began Mon Nov 30
			apps: map[string][]spend{
				"current": {{budget.PeriodWeekly, time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC), 9}, {budget.PeriodWeekly, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), 6}},
				"monthly": {{budget.PeriodMonthly, time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), 9}, {budget.PeriodMonthly, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), 2}},
			},
			want: map[string]float64{"current": 6},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db, repo := setupBudgetServiceTestDB(t)
			svc := NewDatabaseBudgetService(db, repo, nil).(*DatabaseBudgetService)
			svc.now = func() time.Time { return c.now }
			names := map[uint]string{}
			for name, rows := range c.apps {
				app := &database.App{Name: name, IsActive: true, MonthlyBudget: 5}
				if rows[0].kind == budget.PeriodWeekly {
					app.BudgetPeriod = "weekly"
				}
				require.NoError(t, db.Create(app).Error)
				names[app.ID] = name
				for _, r := range rows {
					start, end := budget.SyncPeriod(r.kind, nil, r.at)
					require.NoError(t, db.Create(&database.BudgetUsage{AppID: app.ID, PeriodStart: start, PeriodEnd: end, TotalCost: r.dollars * 10000}).Error)
				}
			}

			summary, err := svc.GetBudgetSummary()
			require.NoError(t, err)
			b, err := json.Marshal(summary["apps_over_budget"])
			require.NoError(t, err)
			var over []struct {
				AppID        uint    `json:"app_id"`
				CurrentSpent float64 `json:"current_spent"`
			}
			require.NoError(t, json.Unmarshal(b, &over))
			got := map[string]float64{}
			for _, o := range over {
				_, dup := got[names[o.AppID]]
				assert.False(t, dup, "%s listed twice", names[o.AppID])
				got[names[o.AppID]] = o.CurrentSpent
			}
			assert.Equal(t, c.want, got)
			for _, key := range []string{"apps_with_budgets", "total_budget_allocated", "total_spent_this_month", "apps_over_budget", "period_start", "period_end"} {
				assert.Contains(t, summary, key, "keys unchanged")
			}
		})
	}
}

// On a gateway whose time.Local is not UTC, apps_over_budget still reads each
// App's current period (TAS-46): around midnight on the 1st local time (the
// previous day in UTC), the monthly App's new local month counts, not the
// month that just ended, and the weekly App's current UTC week.
func TestEdgeBudgetSummary_OverBudgetNonUTCLocal(t *testing.T) {
	saved := time.Local
	time.Local = time.FixedZone("+05", 5*3600)
	t.Cleanup(func() { time.Local = saved })

	db, repo := setupBudgetServiceTestDB(t)
	svc := NewDatabaseBudgetService(db, repo, nil).(*DatabaseBudgetService)
	svc.budgetBlocks = &BudgetBlocks{blocks: map[uint]string{}}
	monthly := &database.App{Name: "monthly", IsActive: true, MonthlyBudget: 5}
	weekly := &database.App{Name: "weekly", IsActive: true, MonthlyBudget: 5, BudgetPeriod: "weekly"}
	require.NoError(t, db.Create(monthly).Error)
	require.NoError(t, db.Create(weekly).Error)

	// The last evening of November, local time: monthly over budget in
	// November; weekly over budget in the UTC week Nov 23-29.
	now := time.Date(2026, 11, 30, 23, 0, 0, 0, time.Local) // Nov 30 18:00 UTC
	svc.now = func() time.Time { return now }
	require.NoError(t, svc.RecordUsage(monthly.ID, nil, 1, 90000, 1, 0))
	now = time.Date(2026, 11, 30, 3, 0, 0, 0, time.Local) // Nov 29 22:00 UTC: Sunday
	require.NoError(t, svc.RecordUsage(weekly.ID, nil, 1, 90000, 1, 0))

	// 02:00 on Dec 1 local (Nov 30 21:00 UTC, a Monday): a new local month,
	// and a new UTC week; both are under budget.
	now = time.Date(2026, 12, 1, 2, 0, 0, 0, time.Local)
	require.NoError(t, svc.RecordUsage(monthly.ID, nil, 1, 10000, 1, 0))
	require.NoError(t, svc.RecordUsage(weekly.ID, nil, 1, 10000, 1, 0))
	summary, err := svc.GetBudgetSummary()
	require.NoError(t, err)
	b, err := json.Marshal(summary["apps_over_budget"])
	require.NoError(t, err)
	assert.JSONEq(t, `[]`, string(b), "the periods that ended are not counted")

	// Back in the evening of Nov 30 local (18:30 UTC, the Monday), monthly is
	// over budget in November; weekly's new week has only $1.
	now = time.Date(2026, 11, 30, 23, 30, 0, 0, time.Local)
	summary, err = svc.GetBudgetSummary()
	require.NoError(t, err)
	b, err = json.Marshal(summary["apps_over_budget"])
	require.NoError(t, err)
	var over []struct {
		AppName string `json:"app_name"`
	}
	require.NoError(t, json.Unmarshal(b, &over))
	names := []string{}
	for _, o := range over {
		names = append(names, o.AppName)
	}
	assert.ElementsMatch(t, []string{"monthly"}, names, "weekly's week Nov 23-29 UTC has ended at Nov 30 18:30 UTC")
}

// apps_over_budget reads every budgeted App's current period, across the
// batches of overBudgetKeysPerQuery keys (TAS-46, .39): Apps on both sides of
// a batch boundary are listed when over budget in their current period, and
// a row for an ended period is not.
func TestEdgeBudgetSummary_OverBudgetAcrossBatches(t *testing.T) {
	db, repo := setupBudgetServiceTestDB(t)
	svc := NewDatabaseBudgetService(db, repo, nil).(*DatabaseBudgetService)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) // the week began Mon Nov 30
	svc.now = func() time.Time { return now }

	n := overBudgetKeysPerQuery + 2
	want := map[string]float64{}
	for i := 0; i < n; i++ {
		app := &database.App{Name: fmt.Sprintf("app-%03d", i), IsActive: true, MonthlyBudget: 5}
		kind := budget.PeriodMonthly
		if i%2 == 1 {
			app.BudgetPeriod, kind = "weekly", budget.PeriodWeekly
		}
		require.NoError(t, db.Create(app).Error)
		// Every App spent $9 in its previous period, which does not count.
		prevStart, prevEnd := budget.SyncPeriod(kind, nil, now.AddDate(0, -1, 0))
		require.NoError(t, db.Create(&database.BudgetUsage{AppID: app.ID, PeriodStart: prevStart, PeriodEnd: prevEnd, TotalCost: 9 * 10000}).Error)
		start, end := budget.SyncPeriod(kind, nil, now)
		dollars := 1.0
		// Over budget now: the first App, both sides of the batch boundary
		// and the last.
		if i == 0 || i == overBudgetKeysPerQuery-1 || i == overBudgetKeysPerQuery || i == n-1 {
			dollars = 6 + float64(i)/1000
			want[app.Name] = dollars
		}
		require.NoError(t, db.Create(&database.BudgetUsage{AppID: app.ID, PeriodStart: start, PeriodEnd: end, TotalCost: dollars * 10000}).Error)
	}

	summary, err := svc.GetBudgetSummary()
	require.NoError(t, err)
	b, err := json.Marshal(summary["apps_over_budget"])
	require.NoError(t, err)
	var over []struct {
		AppName      string  `json:"app_name"`
		CurrentSpent float64 `json:"current_spent"`
	}
	require.NoError(t, json.Unmarshal(b, &over))
	got := map[string]float64{}
	for _, o := range over {
		got[o.AppName] = o.CurrentSpent
	}
	require.Len(t, over, len(want), "each App listed once")
	assert.InDeltaMapValues(t, want, got, 1e-9)
}

// A synced LLM with no budget is allowed without reading its config (.39):
// the check stays on the in-memory sets.
func TestCheckLLMBudget_SyncedNoBudgetSkipsConfig(t *testing.T) {
	svc, h, _ := newLLMBudgetTestService(t)
	llm := &database.LLM{Name: "none", Slug: "none", Vendor: "openai", MonthlyBudget: 3, IsActive: true}
	require.NoError(t, svc.db.Create(llm).Error)
	// The sync does not name the LLM: it has no budget in Studio, whatever
	// the gateway's config still says.
	llmBudgetSync(t, h, 1, BudgetSyncPayload{LLMBudgets: map[uint32]AppBudgetData{}})

	require.NoError(t, svc.CheckLLMBudget(llm.ID))
	_, loaded := svc.llmBudgets.Get(llm.ID)
	assert.False(t, loaded, "the LLM config was not read")
}
