//go:build !enterprise
// +build !enterprise

package services

import (
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Community Edition records usage under the App's own budget period (TAS-46),
// the key the hub's budget sync uses, rather than the calendar month.
func TestCommunityRecordUsage_KeysByAppPeriod(t *testing.T) {
	db := setupEdgeSyncTestDB(t)
	svc := NewDatabaseBudgetService(db, database.NewRepository(db), nil)
	weekly := &database.App{Name: "weekly", IsActive: true, BudgetPeriod: "weekly"}
	plain := &database.App{Name: "plain", IsActive: true}
	require.NoError(t, db.Create(weekly).Error)
	require.NoError(t, db.Create(plain).Error)

	require.NoError(t, svc.RecordUsage(weekly.ID, nil, 1, 100, 1, 0))
	require.NoError(t, svc.RecordUsage(plain.ID, nil, 1, 100, 1, 0))
	require.NoError(t, svc.RecordUsage(999, nil, 1, 100, 1, 0), "an App this gateway does not have: the calendar month")

	now := time.Now()
	for id, kind := range map[uint]budget.PeriodKind{weekly.ID: budget.PeriodWeekly, plain.ID: budget.PeriodMonthly, 999: budget.PeriodMonthly} {
		wantStart, wantEnd := budget.SyncPeriod(kind, nil, now)
		var row database.BudgetUsage
		require.NoError(t, db.Where("app_id = ?", id).First(&row).Error)
		assert.True(t, row.PeriodStart.Equal(wantStart), "app %d: %v, want %v", id, row.PeriodStart, wantStart)
		assert.True(t, row.PeriodEnd.Equal(wantEnd), "app %d: %v, want %v", id, row.PeriodEnd, wantEnd)
	}
}
