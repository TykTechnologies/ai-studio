package retention

import (
	"context"
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// The statements here delete customers' records for good. Each has the period, the
// clocks and, for chat records, the seal in its SQL, so that a mistake or a change
// elsewhere, also one while a pass runs, can't make it delete more. What the SQL
// does not have is the count of a sealed day: that is checkDay's.

const (
	// deleteBatch is how many records one statement deletes.
	deleteBatch = 1000
	// reportTime is how long a report that began before a day was sealed may
	// still read the day's records.
	reportTime = time.Minute
)

// expired is the SQL condition that the stored setting of a data set, and its
// minimum period, let go of everything before cutoff, a UTC midnight. The time is
// the earlier of Studio's and the database's.
func (s *Service) expired(db *gorm.DB, dataset models.RetentionDataset, cutoff time.Time, minimum int) clause.Expr {
	sql := "EXISTS (SELECT 1 FROM retention_settings p WHERE p.dataset = ? AND p.retention_days > 0"
	if dataset == models.RetentionComplianceEvents {
		sql += " AND p.confirmed_at IS NOT NULL"
	}
	now := any(s.now().UTC())
	if isPostgres(db) {
		sql += " AND CAST(? AS date) <= CAST(LEAST(now(), CAST(? AS timestamptz)) AT TIME ZONE 'UTC' AS date) - CAST(GREATEST(p.retention_days, ?) AS integer))"
	} else {
		sql += " AND ? <= date(MIN(" + sqliteUTC("'now'") + ", " + sqliteUTC("?") + "), '-' || MAX(p.retention_days, ?) || ' days'))"
	}
	return clause.Expr{SQL: sql, Vars: []any{dataset, cutoff.UTC().Format(time.DateOnly), now, minimum}}
}

// sqliteUTC is the SQL of a time in UTC, whatever zone it is written in.
func sqliteUTC(t string) string { return "strftime('%Y-%m-%d %H:%M:%f', " + t + ")" }

// deleteSealedBatch deletes up to deleteBatch chat records of a sealed day that
// are in its summary, and counts them in usage_daily_state.purged. Call checkDay
// before the first one. A day is done when no such record is left, which fewer
// than a batch doesn't show: another replica can have deleted the same ones.
//
// It keeps a record with a created_at after the seal, or without one. If its id
// was given out twice, it isn't in the summary.
func (s *Service) deleteSealedBatch(ctx context.Context, day time.Time) (int, error) {
	day = models.UTCDay(day)
	next := day.AddDate(0, 0, 1)
	limits, err := s.Limits(ctx, models.RetentionChatRecords)
	if err != nil {
		return 0, err
	}
	db := s.db.WithContext(ctx)
	inSummary := "r.created_at <= s.sealed_at AND s.sealed_at < clock_timestamp() - make_interval(secs => ?)"
	since := any(reportTime.Seconds())
	if !isPostgres(db) {
		inSummary = sqliteUTC("r.created_at") + " <= " + sqliteUTC("s.sealed_at") + " AND " + sqliteUTC("s.sealed_at") + " < " + sqliteUTC("?")
		since = s.now().UTC().Add(-reportTime)
	}
	var deleted []struct{ Counted bool }
	err = db.Transaction(func(tx *gorm.DB) error {
		// The time is checked again on the record that is deleted: on Postgres,
		// another transaction can have changed it since the inner query.
		err := tx.Raw(`DELETE FROM llm_chat_records WHERE id IN (
			SELECT r.id FROM llm_chat_records r JOIN usage_daily_state s ON s.day = ?
			WHERE ? AND r.id <= s.through_id AND `+inSummary+` AND ? LIMIT ?
		) AND ? RETURNING deleted_at IS NULL AS counted`,
			day, models.TimeRange(tx, "r.time_stamp", day, next), since,
			s.expired(tx, models.RetentionChatRecords, next, limits.Minimum), deleteBatch,
			models.TimeRange(tx, "time_stamp", day, next)).Scan(&deleted).Error
		if err != nil {
			return err
		}
		counted := 0
		for _, d := range deleted {
			if d.Counted {
				counted++
			}
		}
		if counted == 0 {
			return nil
		}
		return tx.Model(&models.UsageDailyState{}).Where("day = ?", day).Update("purged", gorm.Expr("purged + ?", counted)).Error
	})
	if err != nil {
		return 0, err
	}
	return len(deleted), nil
}

// deleteEventsBatch deletes up to deleteBatch proxy logs or compliance events
// from before cutoff, a UTC midnight. Both their own time and the time they were
// stored must be: an edge can report one long after it happened. One without
// either time is kept.
func (s *Service) deleteEventsBatch(ctx context.Context, dataset models.RetentionDataset, cutoff time.Time) (int64, error) {
	if dataset != models.RetentionProxyLogs && dataset != models.RetentionComplianceEvents {
		return 0, fmt.Errorf("%w: %q has no events", ErrInvalid, dataset)
	}
	cutoff = models.UTCDay(cutoff)
	limits, err := s.Limits(ctx, dataset)
	if err != nil {
		return 0, err
	}
	db := s.db.WithContext(ctx)
	happened, stored := models.TimeRange(db, "time_stamp", time.Time{}, cutoff), models.TimeRange(db, "created_at", time.Time{}, cutoff)
	table := clause.Table{Name: string(dataset)}
	deleted := db.Exec("DELETE FROM ? WHERE id IN (SELECT id FROM ? WHERE ? AND ? AND ? LIMIT ?) AND ? AND ?",
		table, table, happened, stored, s.expired(db, dataset, cutoff, limits.Minimum), deleteBatch, happened, stored)
	return deleted.RowsAffected, deleted.Error
}

// countDay counts the chat records of a day that its summary is made from.
func countDay(db *gorm.DB, day time.Time, throughID uint) (n int64, err error) {
	err = db.Model(&models.LLMChatRecord{}).Where(models.TimeRange(db, "time_stamp", day, day.AddDate(0, 0, 1))).
		Where("id <= ?", throughID).Count(&n).Error
	return n, err
}

// CountError says that the records of a day are not those that were summed.
// None of them may be deleted.
type CountError struct {
	Day time.Time
	// Records were summed, Purged of them deleted, and Left are there.
	Records, Purged, Left int64
	// Sealed is false when Seal found it: then the day wasn't sealed.
	Sealed bool
	// Newer are those left that were stored after the seal.
	Newer int64
}

func (e *CountError) Error() string {
	var why string
	switch extra := e.Left + e.Purged - e.Records; {
	case !e.Sealed:
		return fmt.Sprintf("%s was not sealed: %d chat records were summed, but there are %d. The next pass tries again", e.Day.Format(time.DateOnly), e.Records, e.Left)
	case extra < 0:
		why = "something else removed records of the day. Reports are right"
	case extra == e.Newer:
		why = "ids of records were given out again. Reports leave the new records with those ids out"
	case e.Purged > 0:
		why = "records that were deleted may have come back, from a backup"
	default:
		why = "the day was sealed with a total that is too low. Reports show less than was used"
	}
	return fmt.Sprintf("%s needs a repair, and none of its chat records are deleted until then: %d were summed, %d of them deleted, and %d are left: %s",
		e.Day.Format(time.DateOnly), e.Records, e.Purged, e.Left, why)
}

// checkDay compares the chat records of a sealed day with the number that was
// summed, and returns a CountError when they differ. left is how many are still
// to be deleted, with those that were deleted softly.
func (s *Service) checkDay(ctx context.Context, day time.Time) (left int64, err error) {
	day = models.UTCDay(day)
	db := s.db.WithContext(ctx)
	if _, err := readIDs(db); err != nil {
		return 0, err
	}
	inDay := models.TimeRange(db, "r.time_stamp", day, day.AddDate(0, 0, 1))
	// One statement, so that a batch of another replica is in both or in none.
	var rows []struct{ Records, Purged, Counted, Remaining int64 }
	err = db.Raw(`SELECT s.records, s.purged, COUNT(CASE WHEN r.id IS NOT NULL AND r.deleted_at IS NULL THEN 1 END) AS counted, COUNT(r.id) AS remaining
		FROM usage_daily_state s LEFT JOIN llm_chat_records r ON ? AND r.id <= s.through_id
		WHERE s.day = ? GROUP BY s.day, s.records, s.purged`, inDay, day).Scan(&rows).Error
	if err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, fmt.Errorf("%s is not sealed", day.Format(time.DateOnly))
	}
	row := rows[0]
	if row.Counted+row.Purged == row.Records {
		return row.Remaining, nil
	}
	mismatch := &CountError{Day: day, Records: row.Records, Purged: row.Purged, Left: row.Counted, Sealed: true}
	newer := "r.created_at > s.sealed_at"
	if !isPostgres(db) {
		newer = sqliteUTC("r.created_at") + " > " + sqliteUTC("s.sealed_at")
	}
	err = db.Raw(`SELECT COUNT(*) FROM llm_chat_records r JOIN usage_daily_state s ON s.day = ?
		WHERE ? AND r.id <= s.through_id AND r.deleted_at IS NULL AND `+newer, day, inDay).Scan(&mismatch.Newer).Error
	if err != nil {
		return 0, err
	}
	return 0, mismatch
}
