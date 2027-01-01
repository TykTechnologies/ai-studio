package retention

import (
	"context"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func days(n int) *int { return &n }

func performance(retentionDays int) config.PerformanceConfig {
	return config.PerformanceConfig{RetentionDays: retentionDays}
}

func limits(t *testing.T, s *Service, dataset models.RetentionDataset) Limits {
	t.Helper()
	l, err := s.Limits(context.Background(), dataset)
	require.NoError(t, err)
	return l
}

// periods are the retention days of all data sets.
func periods(t *testing.T, s *Service) map[models.RetentionDataset]*int {
	t.Helper()
	all, err := s.Settings(context.Background())
	require.NoError(t, err)
	out := map[models.RetentionDataset]*int{}
	for _, one := range all {
		out[one.Dataset] = one.RetentionDays
	}
	return out
}

func TestRetentionDefaults_KeepEverything_Postgres(t *testing.T) {
	keepAll := map[models.RetentionDataset]*int{
		models.RetentionChatRecords: nil, models.RetentionProxyLogs: nil, models.RetentionComplianceEvents: nil,
	}
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := New(db, performance(35))
		assert.Equal(t, keepAll, periods(t, s), "a new database")

		// One from before the tables, with an old record.
		tables := []any{&models.RetentionSetting{}, &models.RetentionRun{}, &models.UsageDaily{}, &models.UsageDailyState{}}
		require.NoError(t, db.Migrator().DropTable(tables...))
		require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
		require.NoError(t, db.Create(&models.LLMChatRecord{Vendor: "openai", TimeStamp: time.Now().AddDate(-3, 0, 0)}).Error)
		require.NoError(t, models.InitModels(db))
		assert.Equal(t, keepAll, periods(t, s), "an upgraded database")
		var records int64
		require.NoError(t, db.Model(&models.LLMChatRecord{}).Count(&records).Error)
		assert.EqualValues(t, 1, records)
		for _, table := range tables {
			var rows int64
			require.NoError(t, db.Model(table).Count(&rows).Error)
			assert.Zero(t, rows, "%T", table)
		}
	})
}

func TestStrictest(t *testing.T) {
	for name, c := range map[string]struct {
		needs []need
		days  int
		by    []Consumer
	}{
		"nobody":   {nil, 1, nil},
		"alone":    {[]need{{Budgets, 32}}, 32, []Consumer{Budgets}},
		"last":     {[]need{{Budgets, 32}, {SpendAnomalies, 36}}, 36, []Consumer{SpendAnomalies}},
		"first":    {[]need{{SpendAnomalies, 36}, {Budgets, 32}}, 36, []Consumer{SpendAnomalies}},
		"together": {[]need{{SpendAnomalies, 36}, {Budgets, 32}, {PerformanceRollups, 36}}, 36, []Consumer{SpendAnomalies, PerformanceRollups}},
	} {
		t.Run(name, func(t *testing.T) {
			got, by := strictest(c.needs)
			assert.Equal(t, c.days, got)
			assert.Equal(t, c.by, by)
		})
	}
}

func TestGuard_Minimums_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()

		// Each consumer alone.
		needs, err := New(db, performance(50)).needs(ctx, models.RetentionChatRecords)
		require.NoError(t, err)
		raw := 7 // the ledger's default
		if e == pgtest.SQLite {
			raw = 3
		}
		assert.Equal(t, []need{{Budgets, 32}, {SpendAnomalies, 36}, {PerformanceRollups, 51}, {ContextLedger, raw + 4}}, needs)
		require.NoError(t, db.Create(&models.LedgerSettings{ID: 1, RetentionDays: 2}).Error)
		needs, err = New(db, performance(50)).needs(ctx, models.RetentionChatRecords)
		require.NoError(t, err)
		assert.Contains(t, needs, need{ContextLedger, 6}, "the ledger's own setting")

		// Combined.
		for _, c := range []struct {
			name        string
			performance int
			dataset     models.RetentionDataset
			minimum     int
			by          []Consumer
		}{
			{"default", 35, models.RetentionChatRecords, 36, []Consumer{SpendAnomalies, PerformanceRollups}},
			{"default", 35, models.RetentionProxyLogs, 36, []Consumer{PerformanceRollups}},
			{"default", 35, models.RetentionComplianceEvents, 1, nil},
			{"not configured", 0, models.RetentionProxyLogs, 36, []Consumer{PerformanceRollups}},
			{"raised", 90, models.RetentionChatRecords, 91, []Consumer{PerformanceRollups}},
			{"raised", 90, models.RetentionProxyLogs, 91, []Consumer{PerformanceRollups}},
			{"raised", 90, models.RetentionComplianceEvents, 1, nil},
			{"lowered", 7, models.RetentionChatRecords, 36, []Consumer{SpendAnomalies}},
			{"lowered", 7, models.RetentionProxyLogs, 8, []Consumer{PerformanceRollups}},
		} {
			t.Run(c.name+" "+string(c.dataset), func(t *testing.T) {
				l := limits(t, New(db, performance(c.performance)), c.dataset)
				assert.Equal(t, c.minimum, l.Minimum)
				assert.Equal(t, c.by, l.SetBy)
			})
		}
		_, err = New(db, performance(35)).Limits(ctx, "users")
		assert.ErrorIs(t, err, ErrInvalid)
	})
}

// With budgetDays kept, a purge never reaches into a current budget period.
func TestGuard_CoversLongestBudgetPeriod(t *testing.T) {
	auckland, err := time.LoadLocation("Pacific/Auckland") // monthly periods are in the server's zone
	require.NoError(t, err)
	var longest time.Duration
	for _, zone := range []*time.Location{time.UTC, auckland} {
		// Four years, with a February of 29 days, at the end of each day.
		for d := time.Date(2027, 1, 1, 23, 59, 59, 0, zone); d.Year() < 2031; d = d.AddDate(0, 0, 1) {
			cutoff := d.AddDate(0, 0, -budgetDays)
			for anchor := 1; anchor <= 31; anchor++ {
				ref := time.Date(2026, 1, anchor, 0, 0, 0, 0, zone)
				for _, kind := range []budget.PeriodKind{"", budget.PeriodMonthly, budget.PeriodWeekly, budget.PeriodDaily} {
					start := budget.PeriodStart(kind, &ref, d)
					longest = max(longest, d.Sub(start))
					if start.Before(cutoff) {
						t.Fatalf("%q anchored on day %d: at %s the period started %s, before the cutoff %s", kind, anchor, d, start, cutoff)
					}
				}
			}
		}
	}
	assert.Greater(t, longest, 30*24*time.Hour, "31-day months were among them")
}

func TestSettings_RefusalNamesConsumer(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	ctx := context.Background()
	s := New(db, performance(60))

	_, err := s.Save(ctx, Change{Dataset: models.RetentionProxyLogs, Days: days(60)})
	require.ErrorIs(t, err, ErrInvalid)
	assert.ErrorContains(t, err, "at least 61 days")
	assert.ErrorContains(t, err, string(PerformanceRollups))
	_, err = New(db, performance(7)).Save(ctx, Change{Dataset: models.RetentionChatRecords, Days: days(35)})
	require.ErrorIs(t, err, ErrInvalid)
	assert.ErrorContains(t, err, string(SpendAnomalies))
	// So long that no period is enough: none is accepted.
	for _, longest := range []int{maxDays, math.MaxInt} {
		_, err = New(db, performance(longest)).Save(ctx, Change{Dataset: models.RetentionProxyLogs, Days: days(maxDays)})
		require.ErrorIs(t, err, ErrInvalid)
		assert.ErrorContains(t, err, string(PerformanceRollups))
	}
	for _, c := range []Change{
		{Dataset: models.RetentionComplianceEvents, Days: days(0), Confirm: true},
		{Dataset: models.RetentionComplianceEvents, Days: days(-1), Confirm: true},
		{Dataset: models.RetentionProxyLogs, Days: days(maxDays + 1)},
		{Dataset: "users", Days: days(400)},
		{Dataset: "users"},
	} {
		_, err = s.Save(ctx, c)
		assert.ErrorIs(t, err, ErrInvalid, "%+v", c)
	}
	for dataset, kept := range periods(t, s) {
		assert.Nil(t, kept, dataset)
	}
}

func TestSettings_SaveAndClear_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := New(db, performance(35))
		by := uint(4)
		saved, err := s.Save(ctx, Change{Dataset: models.RetentionProxyLogs, Days: days(36), Confirm: true, By: &by})
		require.NoError(t, err)
		assert.Equal(t, models.RetentionSetting{Dataset: models.RetentionProxyLogs}, saved.Before)
		assert.Equal(t, 36, *saved.After.RetentionDays)
		_, err = s.Save(ctx, Change{Dataset: models.RetentionChatRecords, Days: days(400), Confirm: true})
		require.NoError(t, err)
		saved, err = s.Save(ctx, Change{Dataset: models.RetentionChatRecords, Days: days(90), Confirm: true})
		assert.Equal(t, days(400), saved.Before.RetentionDays)
		require.NoError(t, err)
		assert.Equal(t, map[models.RetentionDataset]*int{
			models.RetentionChatRecords: days(90), models.RetentionProxyLogs: days(36), models.RetentionComplianceEvents: nil,
		}, periods(t, s))
		all, err := s.Settings(ctx)
		require.NoError(t, err)
		assert.Equal(t, &by, all[1].UpdatedBy)

		_, err = s.Save(ctx, Change{Dataset: models.RetentionProxyLogs})
		require.NoError(t, err)
		assert.Nil(t, periods(t, s)[models.RetentionProxyLogs], "everything is kept again")
	})
}

func TestSettings_ComplianceNeedsConfirmation_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := New(db, performance(35))
		events := func() models.RetentionSetting {
			all, err := s.Settings(ctx)
			require.NoError(t, err)
			return all[2]
		}
		change := Change{Dataset: models.RetentionComplianceEvents, Days: days(30)}
		_, err := s.Save(ctx, change)
		require.ErrorIs(t, err, ErrNotConfirmed)
		require.ErrorIs(t, err, ErrInvalid)
		assert.Nil(t, events().RetentionDays)

		change.Confirm = true
		_, err = s.Save(ctx, change)
		require.NoError(t, err)
		assert.Equal(t, days(30), events().RetentionDays)
		assert.NotNil(t, events().ConfirmedAt)

		// An earlier confirmation is not one for another period.
		for _, n := range []int{1, 30, 31} {
			_, err = s.Save(ctx, Change{Dataset: models.RetentionComplianceEvents, Days: days(n)})
			require.ErrorIs(t, err, ErrNotConfirmed, "%d", n)
		}
		assert.Equal(t, days(30), events().RetentionDays)

		// To keep everything needs none, and ends the earlier one.
		_, err = s.Save(ctx, Change{Dataset: models.RetentionComplianceEvents})
		require.NoError(t, err)
		assert.Nil(t, events().RetentionDays)
		assert.Nil(t, events().ConfirmedAt)
	})
}

// A period that can delete more than before has to be confirmed.
func TestSettings_NeedsConfirmation_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := New(db, performance(35))
		for _, dataset := range []models.RetentionDataset{models.RetentionChatRecords, models.RetentionProxyLogs} {
			var confirmed *time.Time
			for _, step := range []struct {
				days    *int
				needed  bool
				because string
			}{
				{days(90), true, "the first period"},
				{days(90), false, "the same"},
				{days(120), false, "longer"},
				{days(119), true, "shorter"},
				{nil, false, "everything"},
				{days(400), true, "after everything"},
			} {
				before := periods(t, s)[dataset]
				saved, err := s.Save(ctx, Change{Dataset: dataset, Days: step.days})
				if step.needed {
					require.ErrorIs(t, err, ErrNotConfirmed, step.because)
					assert.Equal(t, before, periods(t, s)[dataset], step.because)
					saved, err = s.Save(ctx, Change{Dataset: dataset, Days: step.days, Confirm: true})
					confirmed = saved.After.ConfirmedAt
					assert.NotNil(t, confirmed, step.because)
				}
				require.NoError(t, err, step.because)
				if step.days == nil {
					confirmed = nil
				}
				assert.Equal(t, confirmed, saved.After.ConfirmedAt, step.because)
				assert.Equal(t, step.days, periods(t, s)[dataset], step.because)
			}
		}
	})
}

// What was confirmed is a change of the setting as the administrator saw it.
func TestSettings_ChangedSince_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := New(db, performance(35))
		save := func(n int, seen time.Time) (Saved, error) {
			return s.Save(ctx, Change{Dataset: models.RetentionProxyLogs, Days: days(n), Confirm: true, Seen: &seen})
		}
		_, err := save(90, time.Now())
		require.ErrorIs(t, err, ErrChanged, "it was never saved")
		never, err := s.Settings(ctx)
		require.NoError(t, err)
		assert.Zero(t, never[1].UpdatedAt, "a refusal leaves no row")

		first, err := save(90, time.Time{})
		require.NoError(t, err)
		_, err = save(60, time.Time{})
		require.ErrorIs(t, err, ErrChanged)
		second, err := save(60, first.After.UpdatedAt)
		require.NoError(t, err)
		_, err = save(40, first.After.UpdatedAt)
		require.ErrorIs(t, err, ErrChanged)
		assert.Equal(t, days(60), periods(t, s)[models.RetentionProxyLogs])

		// Of those that save at once, one wins: also for a setting without a row.
		for _, dataset := range []models.RetentionDataset{models.RetentionProxyLogs, models.RetentionComplianceEvents} {
			seen := time.Time{}
			if dataset == models.RetentionProxyLogs {
				seen = second.After.UpdatedAt
			}
			errs := make(chan error, 4)
			for i := range cap(errs) {
				go func() {
					_, err := s.Save(ctx, Change{Dataset: dataset, Days: days(50 + i), Confirm: true, Seen: &seen})
					errs <- err
				}()
			}
			won := 0
			for range cap(errs) {
				if err := <-errs; err == nil {
					won++
				} else {
					assert.ErrorIs(t, err, ErrChanged)
				}
			}
			assert.Equal(t, 1, won, dataset)
		}
	})
}

// A save locks the setting before it compares: one that starts after another has
// compared, and before that one has stored, waits for it.
func TestSettings_ChangedMeanwhile_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	ctx := context.Background()
	s := New(db, performance(35))
	before, err := s.Save(ctx, Change{Dataset: models.RetentionProxyLogs, Days: days(90), Confirm: true})
	require.NoError(t, err)

	compared, store := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(store) })
	defer release()
	var writes atomic.Int32
	require.NoError(t, db.Callback().Create().Before("*").Register("test:pause", func(tx *gorm.DB) {
		if row, ok := tx.Statement.Dest.(*models.RetentionSetting); ok && row.RetentionDays != nil && writes.Add(1) == 1 {
			close(compared)
			<-store
		}
	}))
	save := func(n int) chan error {
		done := make(chan error, 1)
		go func() {
			_, err := s.Save(ctx, Change{Dataset: models.RetentionProxyLogs, Days: days(n), Confirm: true, Seen: &before.After.UpdatedAt})
			done <- err
		}()
		return done
	}
	first := save(60)
	<-compared
	second := save(50)
	require.Eventually(t, func() bool {
		var waiting int64
		err := db.Raw(`SELECT COUNT(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()
			AND query LIKE '%"retention_settings"%'`).Scan(&waiting).Error
		return err == nil && waiting == 1
	}, 20*time.Second, 5*time.Millisecond, "the second waits for the first")
	release()
	require.NoError(t, <-first)
	require.ErrorIs(t, <-second, ErrChanged)
	assert.Equal(t, days(60), periods(t, s)[models.RetentionProxyLogs])
}

func TestLimits_Warnings(t *testing.T) {
	s := New(pgtest.OpenSQLite(t), performance(35))
	for _, c := range []struct {
		dataset models.RetentionDataset
		days    *int
		want    []Consumer
	}{
		{models.RetentionChatRecords, nil, nil},
		{models.RetentionChatRecords, days(90), []Consumer{ProjectExport, CodingSessions, WhatIf, ComplianceOverview}},
		{models.RetentionChatRecords, days(91), []Consumer{ProjectExport, CodingSessions, ComplianceOverview}},
		{models.RetentionProxyLogs, days(90), []Consumer{LogExport, AgentLastSeen, ComplianceOverview}},
		{models.RetentionProxyLogs, days(91), []Consumer{LogExport, ComplianceOverview}},
		{models.RetentionComplianceEvents, days(365), []Consumer{ComplianceOverview, GuardrailReports}},
	} {
		var got []Consumer
		for _, w := range limits(t, s, c.dataset).WarningsFor(c.days) {
			assert.NotEmpty(t, w.Message)
			got = append(got, w.Consumer)
		}
		assert.Equal(t, c.want, got, c.dataset)
	}
}
