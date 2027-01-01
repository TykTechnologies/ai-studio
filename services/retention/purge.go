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
	// deleteBatch is how many records one statement deletes, if the disk is fast
	// enough (batchSize).
	deleteBatch = 1000
	// reportTime is how long a report that began before a day was sealed may
	// still read the day's records.
	reportTime = time.Minute
)

// batch runs f, which deletes n records, in a transaction that also counts them in
// run, if there is one. The first that deletes any creates the run's row, so a run
// that removed something always has its own: store never adds it to an older one.
func (s *Service) batch(ctx context.Context, run *models.RetentionRun, f func(tx *gorm.DB) (n int64, err error)) (n int64, err error) {
	var next models.RetentionRun
	if run != nil {
		next = *run
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if n, err = f(tx); err != nil || n == 0 || run == nil {
			return err
		}
		next.RowsRemoved += n
		if next.ID == 0 {
			return tx.Create(&next).Error
		}
		return tx.Model(&next).Update("rows_removed", gorm.Expr("rows_removed + ?", n)).Error
	})
	if err != nil {
		return 0, err
	}
	if run != nil && n > 0 {
		run.ID, run.RowsRemoved = next.ID, run.RowsRemoved+n
	}
	return n, nil
}

// position is the last row that a run has deleted, in the order of time_stamp and
// id. Its next batch searches after it: from the oldest row, each would read again
// all that Postgres can't clean up yet, as something still reads, and all that is
// kept. A run that its time has stopped leaves it to the next (stopAt).
//
// It only leaves rows out, and every statement has all its conditions as well, so
// a wrong one can't delete more.
type position struct {
	// at is time_stamp as it is stored: SQLite compares the text, and the same time
	// can be written in several ways.
	at string
	id uint
}

// deletedRow is what a statement returns of each row, with returningRow.
type deletedRow struct {
	ID      uint
	At      string
	Counted bool // only of chat records
}

// returningRow is the SQL of a deletedRow. On Postgres it is in UTC, as the name of
// another zone can be ambiguous, and year first, whatever DateStyle says, as last
// compares it.
func returningRow(db *gorm.DB) string {
	if isPostgres(db) {
		return "id, to_char(time_stamp AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS.US') AS at"
	}
	return "id, CAST(time_stamp AS text) AS at"
}

// after is the SQL condition that a row of table comes after p.
func (p position) after(db *gorm.DB, table string) clause.Expr {
	if p.id == 0 {
		return clause.Expr{SQL: "1 = 1"}
	}
	at := "?"
	if isPostgres(db) {
		at = "CAST(? AS timestamp) AT TIME ZONE 'UTC'"
	}
	column := table + ".time_stamp"
	return clause.Expr{SQL: column + " >= " + at + " AND (" + column + " > " + at + " OR " + table + ".id > ?)", Vars: []any{p.at, p.at, p.id}}
}

// last returns the position after a batch. A row without At, whose time is
// -infinity on Postgres, comes before all others and doesn't move it.
func (p position) last(deleted []deletedRow) position {
	for _, d := range deleted {
		if d.At == "" {
			continue
		}
		if d.At > p.at || d.At == p.at && d.ID > p.id {
			p = position{at: d.At, id: d.ID}
		}
	}
	return p
}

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

// chosen are the rows that a batch may take. On SQLite, which has one writer at a
// time, they are searched for before the transaction: the search can go over many
// rows that stay, as at the end of a day. The DELETE has all the conditions of the
// search again, so chosen only leaves rows out, as position.
type chosen struct {
	ids  []uint
	done bool // the search
}

// hint keeps SQLite from searching again by the time.
func (c chosen) hint() clause.Expr {
	if c.done {
		return clause.Expr{SQL: "NOT INDEXED"}
	}
	return clause.Expr{}
}

// only is the SQL condition that id is one of them.
func (c chosen) only(id string) clause.Expr {
	if c.done {
		return clause.Expr{SQL: id + " IN ?", Vars: []any{c.ids}}
	}
	return clause.Expr{SQL: "1 = 1"}
}

// choose searches for the rows of a batch. none is true when there are none, so
// that no transaction is needed. On Postgres the DELETE does the search.
func (s *Service) choose(ctx context.Context, search func(db *gorm.DB, c chosen) clause.Expr) (c chosen, none bool, err error) {
	if isPostgres(s.db) {
		return c, false, nil
	}
	db := s.db.WithContext(ctx)
	err = db.Raw("?", search(db, c)).Scan(&c.ids).Error
	c.done = true
	return c, len(c.ids) == 0, err
}

// inSummary is the SQL condition that the record r, which has an id of the sealed
// day s, was stored before the seal, and that the seal is from before a time: with
// that of reportsDone, no report reads the record any more.
func inSummary(db *gorm.DB, before clause.Expr) clause.Expr {
	if isPostgres(db) {
		return clause.Expr{SQL: "r.created_at <= s.sealed_at AND s.sealed_at < ?", Vars: []any{before}}
	}
	return clause.Expr{
		SQL:  sqliteUTC("r.created_at") + " <= " + sqliteUTC("s.sealed_at") + " AND " + sqliteUTC("s.sealed_at") + " < " + sqliteUTC("?"),
		Vars: []any{before},
	}
}

// reportsDone is the SQL of the time reportTime ago. On Postgres it is that of the
// database, and goes on while the statement runs.
func (s *Service) reportsDone(db *gorm.DB) clause.Expr {
	if isPostgres(db) {
		return clause.Expr{SQL: "clock_timestamp() - make_interval(secs => ?)", Vars: []any{reportTime.Seconds()}}
	}
	return clause.Expr{SQL: "?", Vars: []any{s.now().UTC().Add(-reportTime)}}
}

// deleteSealedBatch deletes up to deleteBatch chat records of a sealed day that
// are in its summary and after p, which it moves, and counts them in
// usage_daily_state.purged. Only purgeDay may call it, as it doesn't check the
// day's count. A day is done when no such record is left, which fewer than a batch
// doesn't show: another replica can have deleted the same ones.
//
// It keeps a record with a created_at after the seal, or without one. If its id
// was given out twice, it isn't in the summary.
func (s *Service) deleteSealedBatch(ctx context.Context, day time.Time, p *position, run *models.RetentionRun) (int64, error) {
	day = models.UTCDay(day)
	next := day.AddDate(0, 0, 1)
	limits, err := s.Limits(ctx, models.RetentionChatRecords)
	if err != nil {
		return 0, err
	}
	before, size := s.reportsDone(s.db), s.batchSize(deleteBatch)
	search := func(db *gorm.DB, c chosen) clause.Expr {
		return clause.Expr{SQL: `SELECT r.id FROM llm_chat_records r ? JOIN usage_daily_state s ON s.day = ?
			WHERE ? AND ? AND r.id <= s.through_id AND ? AND ? AND ? ORDER BY r.time_stamp, r.id LIMIT ?`, Vars: []any{
			c.hint(), day, c.only("r.id"), models.TimeRange(db, "r.time_stamp", day, next), inSummary(db, before),
			s.expired(db, models.RetentionChatRecords, next, limits.Minimum), p.after(db, "r"), size,
		}}
	}
	rows, none, err := s.choose(ctx, search)
	if err != nil || none {
		return 0, err
	}
	var deleted []deletedRow
	n, err := s.batch(ctx, run, func(tx *gorm.DB) (int64, error) {
		// The time is checked again on the record that is deleted: on Postgres,
		// another transaction can have changed it since the inner query.
		err := tx.Raw("DELETE FROM llm_chat_records WHERE id IN (?) AND ? RETURNING deleted_at IS NULL AS counted, "+returningRow(tx),
			search(tx, rows), models.TimeRange(tx, "time_stamp", day, next)).Scan(&deleted).Error
		if err != nil {
			return 0, err
		}
		counted := 0
		for _, d := range deleted {
			if d.Counted {
				counted++
			}
		}
		if counted > 0 {
			err = tx.Model(&models.UsageDailyState{}).Where("day = ?", day).Update("purged", gorm.Expr("purged + ?", counted)).Error
		}
		return int64(len(deleted)), err
	})
	if err == nil {
		*p = p.last(deleted)
	}
	return n, err
}

// deleteEventsBatch deletes up to deleteBatch proxy logs or compliance events
// after p, which it moves, and from before cutoff, a UTC midnight. Both their own
// time and the time they were stored must be: an edge can report one long after it
// happened. One without either time is kept.
func (s *Service) deleteEventsBatch(ctx context.Context, dataset models.RetentionDataset, cutoff time.Time, p *position, run *models.RetentionRun) (int64, error) {
	if dataset != models.RetentionProxyLogs && dataset != models.RetentionComplianceEvents {
		return 0, fmt.Errorf("%w: %q has no events", ErrInvalid, dataset)
	}
	cutoff = models.UTCDay(cutoff)
	limits, err := s.Limits(ctx, dataset)
	if err != nil {
		return 0, err
	}
	db := s.db
	happened, stored := models.TimeRange(db, "time_stamp", time.Time{}, cutoff), models.TimeRange(db, "created_at", time.Time{}, cutoff)
	table, size := clause.Table{Name: string(dataset)}, s.batchSize(deleteBatch)
	search := func(db *gorm.DB, c chosen) clause.Expr {
		return clause.Expr{SQL: "SELECT id FROM ? ? WHERE ? AND ? AND ? AND ? AND ? ORDER BY time_stamp, id LIMIT ?", Vars: []any{
			table, c.hint(), c.only("id"), happened, stored, s.expired(db, dataset, cutoff, limits.Minimum), p.after(db, string(dataset)), size,
		}}
	}
	rows, none, err := s.choose(ctx, search)
	if err != nil || none {
		return 0, err
	}
	var deleted []deletedRow
	n, err := s.batch(ctx, run, func(tx *gorm.DB) (int64, error) {
		err := tx.Raw("DELETE FROM ? WHERE id IN (?) AND ? AND ? RETURNING "+returningRow(tx),
			table, search(tx, rows), happened, stored).Scan(&deleted).Error
		return int64(len(deleted)), err
	})
	if err == nil {
		*p = p.last(deleted)
	}
	return n, err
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
