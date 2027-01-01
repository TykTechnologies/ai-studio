package grpc

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/retention"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The spend of a budget period is the same after a purge with the shortest period
// allowed: for a tracker that has run meanwhile, for a new one, and with a late
// record for a day that is gone. It is so on the last day of the longest period.
func TestBudgetUsageTracker_AfterPurge(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, db.AutoMigrate(&models.ProxyLog{}, &models.ComplianceEvent{}))
	ctx, now := context.Background(), time.Now().UTC()
	anchor := now.AddDate(0, 0, -30)
	app := models.App{Name: "a", BudgetStartDate: &anchor}
	require.NoError(t, db.Create(&app).Error)
	spend := func(at time.Time, stored time.Time) {
		t.Helper()
		require.NoError(t, db.Create(&models.LLMChatRecord{Model: gorm.Model{CreatedAt: stored}, AppID: app.ID, Cost: 100, Currency: "USD", TimeStamp: at}).Error)
	}
	for d := range 60 {
		at := now.AddDate(0, 0, d-59).Add(-time.Minute)
		spend(at, at)
	}
	running := newBudgetUsageTracker()
	usage := func(tr *budgetUsageTracker) appPeriodUsage {
		t.Helper()
		got, err := tr.usage(db, []models.App{app}, now)
		require.NoError(t, err)
		return got[app.ID]
	}
	before := usage(running)
	require.Positive(t, before.cost)

	s := retention.New(db, config.PerformanceConfig{})
	limits, err := s.Limits(ctx, models.RetentionChatRecords)
	require.NoError(t, err)
	_, err = s.Save(ctx, retention.Change{Dataset: models.RetentionChatRecords, Days: &limits.Minimum, Confirm: true})
	require.NoError(t, err)
	// Sealed as if long ago, so that the pass has nothing to wait for.
	var last uint
	require.NoError(t, db.Model(&models.LLMChatRecord{}).Select("MAX(id)").Scan(&last).Error)
	for {
		day, ok, err := s.NextUnsealed(ctx, models.UTCDay(now).AddDate(0, 0, -limits.Minimum))
		require.NoError(t, err)
		if !ok {
			break
		}
		require.NoError(t, s.Seal(ctx, day, retention.Settled{ThroughID: last}))
	}
	require.NoError(t, db.Exec("UPDATE usage_daily_state SET sealed_at = ?", now.Add(-time.Hour)).Error)
	var expired int64
	require.NoError(t, db.Model(&models.LLMChatRecord{}).Where("time_stamp < ?", models.UTCDay(now).AddDate(0, 0, -limits.Minimum)).Count(&expired).Error)
	require.Positive(t, expired)
	purge := func(rows int64) {
		t.Helper()
		runs, err := s.Purge(ctx, func() bool { return true })
		require.NoError(t, err)
		require.Len(t, runs, 1)
		require.Empty(t, runs[0].Error)
		require.Equal(t, rows, runs[0].RowsRemoved)
	}
	purge(expired)
	same := func() {
		t.Helper()
		assert.Equal(t, before, usage(running))
		assert.Equal(t, before, usage(newBudgetUsageTracker()))
	}
	same()
	spend(now.AddDate(0, 0, -50), now)
	same()
	purge(1)
	same()
}
