package retention

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// Before the chat records of a UTC day are deleted, the day is sealed: its
// usage is summarised in usage_daily, which reports read from then on
// (models.ReadUsage), and per repository in repository_usage_daily
// (models.RepositoryUsages). In order:
//
//	p, err := s.pass(ctx)                        // checks the clock
//	settled, err := p.Settle(ctx)                // once for any number of days
//	day, ok, err := p.NextUnsealed(ctx, cutoff)  // oldest first
//	err = p.Seal(ctx, day, settled)
//	// a minute later, when no report reads the sealed records any more, for
//	// every sealed day that has records left:
//	err = p.purgeDay(ctx, w, day)                // checks the count first
//	n, err := s.unheld().AddLate(ctx)
//
// Purge does this. Each step can be repeated, and the process can stop between
// any two. AddLate has to run on every pass, not only after a seal: late records
// can come at any time. It doesn't depend on the clock, and goes on when pass
// returns ErrClock.

const (
	// settleTime is how long Settle gives transactions to end.
	settleTime = 2 * time.Minute
	// lateBatch is how many records AddLate moves in one transaction, if the disk
	// is fast enough (batchSize).
	lateBatch = 1000
	// insertBatch keeps an insert below the parameter limits of both databases.
	insertBatch = 500
)

var (
	// ErrWriting is returned by Settle when a transaction that writes chat
	// records is still open after the wait. Try again later.
	ErrWriting = errors.New("a transaction that writes chat records is still open")
	// ErrOutOfOrder is returned by Seal for a day with unsealed days before it,
	// or sealed ones after it.
	ErrOutOfOrder = errors.New("days are sealed oldest first")
	// errMoved is returned when another replica was adding the same late records.
	// None is lost, and the next pass finds what is left.
	errMoved = errors.New("another replica added some of the late chat records meanwhile")
	// errJustSealed is returned when reports can still be running that began
	// before the last seal.
	errJustSealed = errors.New("late chat records wait until a minute after a day was sealed")
	// ErrNotExpired is returned by Seal for a day that the setting, or a minimum
	// period, still keeps. Reports would be right, but AddLate would take each
	// new record of the day.
	ErrNotExpired = errors.New("the retention period of the day hasn't ended")
)

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Settled is what Settle found.
type Settled struct {
	// ThroughID is an id up to which no new chat record can appear.
	ThroughID uint
	// server is where that is true: after a failover, another server can give
	// the ids of commits it missed out again.
	server time.Time
}

// Settle returns the highest chat record id there is now, once no record with
// that id or a lower one can still appear: ids are given out before the
// transaction commits. It takes settleTime.
func (s *Service) Settle(ctx context.Context) (Settled, error) {
	db := s.db.WithContext(ctx)
	ids, err := readIDs(db)
	if err != nil {
		return Settled{}, err
	}
	settled := Settled{ThroughID: ids.HighestID, server: ids.Server}
	// Read after the id: a writer that isn't listed has committed, or got a
	// higher id.
	before, err := settled.writers(db)
	if err != nil {
		return Settled{}, err
	}
	if err := s.wait(ctx, settleTime); err != nil {
		return Settled{}, err
	}
	after, err := settled.writers(db)
	if err != nil {
		return Settled{}, err
	}
	for _, w := range after {
		if slices.Contains(before, w) {
			return Settled{}, fmt.Errorf("%w (%s, for more than %s)", ErrWriting, w, settleTime)
		}
	}
	return settled, nil
}

// writers are the open transactions that write chat records. SQLite has one
// writer at a time, so there an id is never visible before a lower one.
func (settled Settled) writers(db *gorm.DB) ([]string, error) {
	if !isPostgres(db) {
		return nil, nil
	}
	// Which server answers is read with the list: a standby doesn't have the
	// primary's writers, nor does the server after a failover.
	var row struct {
		Server  time.Time
		Standby bool
		Writers string
	}
	err := db.Raw(`SELECT pg_postmaster_start_time() AS server, pg_is_in_recovery() AS standby,
		(SELECT COALESCE(string_agg(DISTINCT virtualtransaction, ' '), '') FROM pg_locks
			WHERE locktype = 'relation' AND mode = 'RowExclusiveLock' AND granted
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
			AND relation = 'llm_chat_records'::regclass) AS writers`).Scan(&row).Error
	if err != nil {
		return nil, err
	}
	if err := settled.sameServer(row.Server, row.Standby); err != nil {
		return nil, err
	}
	return strings.Fields(row.Writers), nil
}

func (settled Settled) sameServer(server time.Time, standby bool) error {
	if standby || !server.Equal(settled.server) {
		return fmt.Errorf("%w: the database server restarted or changed. The next pass tries again", ErrIDs)
	}
	return nil
}

// NextUnsealed returns the oldest unsealed UTC day that has chat records and
// ended by cutoff. ok is false when there is none.
func (s *Service) NextUnsealed(ctx context.Context, cutoff time.Time) (day time.Time, ok bool, err error) {
	db := s.db.WithContext(ctx)
	from, err := models.SealedBefore(db)
	if err != nil {
		return time.Time{}, false, err
	}
	first, err := firstRecord(db, from, time.Time{})
	if err != nil || first == nil {
		return time.Time{}, false, err
	}
	day = models.UTCDay(*first)
	if db.Dialector.Name() != "postgres" {
		// First as text. A record written in another zone can be up to 26 h
		// older (+14h against -12h), so look for one from there on, but not
		// before from, nor before the zero time.
		day = models.UTCDay(first.Add(-26 * time.Hour))
		if day.Before(from) {
			day = from
		}
		for ; ; day = day.AddDate(0, 0, 1) {
			found, err := firstRecord(db, day, day.AddDate(0, 0, 1))
			if err != nil {
				return time.Time{}, false, err
			}
			if found != nil {
				break
			}
			if day.After(*first) {
				return time.Time{}, false, nil // deleted meanwhile
			}
		}
	}
	return day, !day.AddDate(0, 0, 1).After(cutoff), nil
}

// firstRecord returns the lowest time_stamp in [from, to), as the database
// orders them; nil when there is none.
func firstRecord(db *gorm.DB, from, to time.Time) (*time.Time, error) {
	q := db.Unscoped().Model(&models.LLMChatRecord{}).Select("time_stamp").Where("time_stamp IS NOT NULL").
		Where(models.TimeRange(db, "time_stamp", from, to))
	if !isPostgres(db) {
		// One that SQLite can't read ("2026-13-45") is never sealed. It must not
		// hide the ones after it.
		q = q.Where(sqliteUTC("time_stamp") + " IS NOT NULL")
	}
	var rows []models.LLMChatRecord
	if err := q.Order("time_stamp").Limit(1).Find(&rows).Error; err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0].TimeStamp, nil
}

// Seal summarises the chat records of an expired UTC day with an id up to
// settled.ThroughID, and marks the day as sealed. It does nothing for a day that
// is sealed already. A price change after it doesn't alter the day.
func (s *Service) Seal(ctx context.Context, day time.Time, settled Settled) error {
	day = models.UTCDay(day)
	next := day.AddDate(0, 0, 1)
	db := s.db.WithContext(ctx)
	var sealed int64
	if err := db.Model(&models.UsageDailyState{}).Where("day = ?", day).Count(&sealed).Error; err != nil || sealed > 0 {
		return err
	}
	limits, err := s.Limits(ctx, models.RetentionChatRecords)
	if err != nil {
		return err
	}
	// Outside the transaction, which on SQLite keeps every other writer waiting.
	// These records are settled: until the day is sealed only a price change can
	// alter them, and that counts for the day or doesn't. If the day is sealed
	// meanwhile, the rows are not used.
	rows, err := analytics.SummariseUsage(db.
		Where(models.TimeRange(db, "llm_chat_records.time_stamp", day, next)).
		Where("llm_chat_records.id <= ?", settled.ThroughID))
	if err != nil {
		return err
	}
	repositories, err := models.SummariseRepositories(db.
		Where(models.TimeRange(db, "llm_chat_records.time_stamp", day, next)).
		Where("llm_chat_records.id <= ?", settled.ThroughID))
	if err != nil {
		return err
	}
	var records int64
	for _, row := range rows {
		records += row.Requests
	}
	// The count finds a record that the sum didn't: it would be deleted uncounted.
	check := func(db *gorm.DB) error {
		left, err := countDay(db, day, settled.ThroughID)
		if err == nil && left != records {
			err = &CountError{Day: day, Records: records, Left: left}
		}
		return err
	}
	if !isPostgres(db) {
		// Outside the transaction, as the sum. Nothing gets in unseen between
		// this and the seal: Settle saw every record up to ThroughID, and SQLite
		// gives new ones higher ids. If its counter was set back, readIDs says so
		// in the transaction, or, when it has caught up since, checkDay later.
		if err := check(db); err != nil {
			return err
		}
		// A record of a day before this one that comes after it is late, as if it
		// had come after the seal.
		if err := passedOver(db, day); err != nil {
			return err
		}
	}
	return db.Transaction(func(tx *gorm.DB) error {
		// One Seal at a time, so that the checks below see every sealed day. Else a
		// day could be sealed while a later one is, and AddLate, in between, take
		// its records for late and add them again. SQLite has one writer at a time.
		if isPostgres(tx) {
			if err := tx.Exec("LOCK TABLE usage_daily_state IN SHARE ROW EXCLUSIVE MODE").Error; err != nil {
				return err
			}
		}
		state := models.UsageDailyState{Day: day, ThroughID: settled.ThroughID, SealedAt: s.now().UTC(), Records: records}
		created := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&state)
		if created.Error != nil || created.RowsAffected == 0 {
			return created.Error
		}
		ids, err := readIDs(tx)
		if err != nil {
			return err
		}
		if err := settled.sameServer(ids.Server, ids.Standby); err != nil {
			return err
		}
		if ids.LastID < settled.ThroughID {
			return fmt.Errorf("%w: the last id given out is %d, after %d", ErrIDs, ids.LastID, settled.ThroughID)
		}
		var expired bool
		if err := tx.Raw("SELECT ?", s.expired(tx, models.RetentionChatRecords, next, limits.Minimum)).Scan(&expired).Error; err != nil {
			return err
		}
		if !expired {
			return fmt.Errorf("sealing %s: %w", day.Format(time.DateOnly), ErrNotExpired)
		}
		sealedBefore, err := models.SealedBefore(tx)
		if err != nil {
			return err
		}
		if sealedBefore.After(next) {
			return fmt.Errorf("sealing %s: %w: %s is sealed", day.Format(time.DateOnly), ErrOutOfOrder, sealedBefore.AddDate(0, 0, -1).Format(time.DateOnly))
		}
		if isPostgres(tx) {
			if err := passedOver(tx, day); err != nil {
				return err
			}
		}
		if isPostgres(tx) {
			// A statement of its own, so it sees what was committed until now. A
			// record can still be committed before the seal is, if Settle was
			// wrong: checkDay finds that one.
			if err := check(tx); err != nil {
				return err
			}
		}
		if len(rows) > 0 {
			if err := tx.CreateInBatches(rows, insertBatch).Error; err != nil {
				return err
			}
		}
		if err := models.AddRepositoryUsage(tx, repositories); err != nil {
			return err
		}
		// Last, and by the clock that deleteSealedBatch uses: the count can take
		// longer than the minute it waits for reports.
		sealedAt := any(s.now().UTC())
		if isPostgres(tx) {
			sealedAt = gorm.Expr("clock_timestamp()")
		}
		return tx.Model(&models.UsageDailyState{}).Where("day = ?", day).Update("sealed_at", sealedAt).Error
	})
}

// passedOver returns ErrOutOfOrder when an unsealed day before this one has
// records: reports would lose them.
func passedOver(db *gorm.DB, day time.Time) error {
	from, err := models.SealedBefore(db.Where("day < ?", day))
	if err != nil || !from.Before(day) {
		return err
	}
	older, err := firstRecord(db, from, day)
	if err == nil && older != nil {
		err = fmt.Errorf("sealing %s: %w: there are records from %s", day.Format(time.DateOnly), ErrOutOfOrder, older.UTC().Format(time.RFC3339))
	}
	return err
}

// AddLate moves the chat records that came too late for the summary of their
// day into it, and returns how many. Each is added and deleted in the same
// transaction. A day without records when later ones were sealed has no
// summary; its records are late too.
//
// It reads every record before the last sealed day's end, so call it after the
// sealed ones are deleted. Until it has run, reports leave late records out. As
// for the sealed ones, it moves none in the minute after a seal (errJustSealed):
// a report that began before it could find them in neither place.
func (s *Service) AddLate(ctx context.Context) (int64, error) {
	return s.addLate(ctx, nil, func() error { return nil })
}

// addLate is AddLate that calls next before every batch, stops when that fails,
// and counts in run.
func (s *Service) addLate(ctx context.Context, run *models.RetentionRun, next func() error) (int64, error) {
	late, err := s.lateRecords(ctx)
	if err != nil || len(late) == 0 {
		return 0, err
	}
	var total int64
	for len(late) > 0 {
		if err := next(); err != nil {
			return total, err
		}
		n := min(len(late), s.batchSize(lateBatch))
		batch := late[:n]
		late = late[n:]
		moved, err := s.addLateBatch(ctx, batch, run)
		total += moved
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// lateRecords returns the ids of the late records. The search is slow, so it is
// done once, and outside the transactions, as in Seal.
func (s *Service) lateRecords(ctx context.Context) (ids []uint, err error) {
	db := s.db.WithContext(ctx)
	sealedBefore, err := models.SealedBefore(db)
	if err != nil || sealedBefore.IsZero() {
		return nil, err
	}
	err = whereLate(db, sealedBefore).Pluck("id", &ids).Error
	return ids, err
}

// whereLate selects the late records, given what models.SealedBefore returns:
// the day of each is sealed without it, or is before a sealed one and so can't
// be sealed any more.
func whereLate(db *gorm.DB, sealedBefore time.Time) *gorm.DB {
	return db.Unscoped().Model(&models.LLMChatRecord{}).
		Where(models.TimeRange(db, "time_stamp", time.Time{}, sealedBefore)).
		Where("NOT EXISTS (SELECT 1 FROM usage_daily_state s WHERE s.day = " + stateDaySQL(db) + " AND s.through_id >= llm_chat_records.id)")
}

// stateDaySQL is the UTC day of time_stamp as usage_daily_state stores it.
func stateDaySQL(db *gorm.DB) string {
	if isPostgres(db) {
		return models.UTCDaySQL(db)
	}
	return models.UTCDaySQL(db) + " || ' 00:00:00+00:00'"
}

// addLateBatch moves those of the late records that are still there, and returns
// how many: another AddLate can have moved some.
func (s *Service) addLateBatch(ctx context.Context, late []uint, run *models.RetentionRun) (moved int64, err error) {
	return s.batch(ctx, run, func(tx *gorm.DB) (int64, error) {
		// The lock makes a second one wait, and then no longer find the same
		// records. (SQLite has one writer at a time.) It doesn't when a day is
		// sealed meanwhile, as the second one then locks another row: what
		// guarantees that a record is added once is the check of the number of
		// deleted records below.
		var last []models.UsageDailyState
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Order("day DESC").Limit(1).Find(&last).Error; err != nil || len(last) == 0 {
			return 0, err
		}
		// Days are sealed in order, so the last one was sealed last.
		if recent, err := s.justSealed(tx, last[0].SealedAt); err != nil {
			return 0, err
		} else if recent {
			return 0, errJustSealed
		}
		if _, err := readIDs(tx); err != nil {
			return 0, err
		}
		// Late is checked again: a record stays late, but after a failover that
		// lost it, a new record can have its id.
		var ids []uint
		if err := whereLate(tx, models.UTCDay(last[0].Day).AddDate(0, 0, 1)).Where("id IN ?", late).Pluck("id", &ids).Error; err != nil || len(ids) == 0 {
			return 0, err
		}
		rows, err := analytics.SummariseUsage(tx.Where("llm_chat_records.id IN ?", ids))
		if err != nil {
			return 0, err
		}
		if len(rows) > 0 {
			if err := tx.Clauses(addToSummary(tx)).CreateInBatches(rows, insertBatch).Error; err != nil {
				return 0, err
			}
		}
		repositories, err := models.SummariseRepositories(tx.Where("llm_chat_records.id IN ?", ids))
		if err != nil {
			return 0, err
		}
		if err := models.AddRepositoryUsage(tx, repositories); err != nil {
			return 0, err
		}
		deleted := tx.Unscoped().Where("id IN ?", ids).Delete(&models.LLMChatRecord{})
		if deleted.Error == nil && deleted.RowsAffected != int64(len(ids)) {
			return 0, fmt.Errorf("%w: deleted %d of %d", errMoved, deleted.RowsAffected, len(ids))
		}
		return deleted.RowsAffected, deleted.Error
	})
}

// databaseTime is the time by the clock that the deletion uses.
func (s *Service) databaseTime(db *gorm.DB) (now time.Time, err error) {
	if !isPostgres(db) {
		return s.now(), nil
	}
	err = db.Raw("SELECT clock_timestamp()").Scan(&now).Error
	return now, err
}

// justSealed says whether at is within lateAfter of now, by the clock that the
// deletion uses. A time further ahead is from a clock that was wrong, and must
// not keep late records out for as long as that.
func (s *Service) justSealed(db *gorm.DB, at time.Time) (bool, error) {
	now, err := s.databaseTime(db)
	return now.Sub(at).Abs() < s.lateAfter, err
}

// addToSummary adds an inserted summary to the one with the same day and
// dimensions.
func addToSummary(db *gorm.DB) clause.OnConflict {
	var set clause.Set
	assign := func(column, sql string) {
		set = append(set, clause.Assignment{Column: clause.Column{Name: column}, Value: gorm.Expr(sql)})
	}
	for _, sum := range models.UsageSums {
		assign(sum.Column, "usage_daily."+sum.Column+" + excluded."+sum.Column)
	}
	assign("first_at", models.EarliestSQL(db, "usage_daily.first_at", "excluded.first_at"))
	assign("last_at", models.LatestSQL(db, "usage_daily.last_at", "excluded.last_at"))
	return clause.OnConflict{Columns: []clause.Column{{Name: "day"}, {Name: "dimension_hash"}}, DoUpdates: set}
}
