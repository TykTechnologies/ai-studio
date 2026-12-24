package ledger

import (
	"context"
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	pruneInterval = time.Hour
	turnDays      = 90
	sessionMonths = 13
	dailyMonths   = 25
	// sharesExtraDays is how much longer than the raw rows LedgerSessionDay is
	// kept: an edge can send a call a day late.
	sharesExtraDays = 3
)

// prune deletes the rollups past their retention, and the shares of days that
// cannot change any more.
func (r *roller) prune(ctx context.Context, now time.Time) error {
	today := now.Truncate(24 * time.Hour)
	for _, t := range []struct {
		table, column string
		before        time.Time
	}{
		{"ledger_turn_rollups", "started_at", today.AddDate(0, 0, -turnDays)},
		{"ledger_session_rollups", "started_at", today.AddDate(0, -sessionMonths, 0)},
		{"ledger_daily_rollups", "day", today.AddDate(0, -dailyMonths, 0)},
	} {
		if err := r.deleteBefore(ctx, t.table, t.column, t.before); err != nil {
			return err
		}
	}
	// The insights go with their sessions.
	if err := r.db.WithContext(ctx).Exec(`DELETE FROM ledger_insights WHERE scope_type = ? AND id IN (
		SELECT i.id FROM ledger_insights i LEFT JOIN ledger_session_rollups s
			ON s.id = CASE WHEN i.scope_type = ? THEN CAST(i.scope_id AS BIGINT) END
		WHERE s.id IS NULL)`, models.LedgerInsightSession, models.LedgerInsightSession).Error; err != nil {
		return err
	}
	return r.pruneShares(ctx, today)
}

func (r *roller) pruneShares(ctx context.Context, today time.Time) error {
	db := r.db.WithContext(ctx)
	days, err := retentionDays(ctx, r.db)
	if err != nil {
		return err
	}
	from, err := sessionDaysFrom(db)
	if err != nil {
		return err
	}
	if to := today.AddDate(0, 0, -days-sharesExtraDays); to.After(from) {
		can, err := canChange(db, to)
		if err != nil {
			return err
		}
		if !can {
			// Committed before any share goes: writeDay relies on it. It only moves
			// on, also when the retention is raised.
			if err := db.Model(&models.LedgerSettings{}).Where("id = ? AND (session_days_from IS NULL OR session_days_from < ?)", 1, to).
				Update("session_days_from", to).Error; err != nil {
				return err
			}
			if from, err = sessionDaysFrom(db); err != nil {
				return err
			}
		}
	}
	return r.deleteBefore(ctx, "ledger_session_days", "day", from)
}

// canChange reports whether a day before to still can: raw rows of it are there,
// as their removal failed, or something of it waits for the roller.
func canChange(db *gorm.DB, to time.Time) (bool, error) {
	for _, q := range []string{
		"SELECT 1 FROM ledger_calls WHERE called_at < ? LIMIT 1",
		"SELECT 1 FROM ledger_blocks WHERE called_at < ? LIMIT 1",
		"SELECT 1 FROM ledger_roll_requests WHERE since_day < ? LIMIT 1",
	} {
		var found []int
		if err := db.Raw(q, to).Scan(&found).Error; err != nil || len(found) > 0 {
			return len(found) > 0, err
		}
	}
	return false, nil
}

// deleteBefore deletes rows in batches, with a pause between them.
func (r *roller) deleteBefore(ctx context.Context, table, column string, before time.Time) error {
	id := "ctid"
	if isSQLite(r.db) {
		id = "rowid"
	}
	for r.leader.IsLeader() {
		res := r.db.WithContext(ctx).Exec(fmt.Sprintf("DELETE FROM %s WHERE %s IN (SELECT %s FROM %s WHERE %s < ? LIMIT %d)",
			table, id, id, table, column, deleteBatch), before)
		if res.Error != nil || res.RowsAffected < deleteBatch {
			return res.Error
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(deletePause):
		}
	}
	return nil
}
