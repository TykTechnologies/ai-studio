package retention

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
//	through, err := s.Settle(ctx)                // once for any number of days
//	day, ok, err := s.NextUnsealed(ctx, cutoff)  // oldest first
//	err = s.Seal(ctx, day, through)
//	// a minute later, when no report reads the sealed records any more:
//	//   delete the day's records with an id up to usage_daily_state.through_id
//	n, err := s.AddLate(ctx)
//
// Each step can be repeated, and the process can stop between any two. AddLate
// has to run on every pass, not only after a seal: late records can come at any
// time.

const (
	// settleTime is how long Settle gives transactions to end.
	settleTime = 2 * time.Minute
	// lateBatch is how many records AddLate moves in one transaction.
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

// Settle returns the highest chat record id there is now, once no record with
// that id or a lower one can still appear: ids are given out before the
// transaction commits. It takes settleTime.
func (s *Service) Settle(ctx context.Context) (throughID uint, err error) {
	db := s.db.WithContext(ctx)
	if err := db.Unscoped().Model(&models.LLMChatRecord{}).Select("COALESCE(MAX(id), 0)").Scan(&throughID).Error; err != nil {
		return 0, err
	}
	// Read after the id: a writer that isn't listed has committed, or got a
	// higher id.
	before, err := writers(db)
	if err != nil {
		return 0, err
	}
	if err := s.wait(ctx, settleTime); err != nil {
		return 0, err
	}
	after, err := writers(db)
	if err != nil {
		return 0, err
	}
	for _, w := range after {
		if slices.Contains(before, w) {
			return 0, fmt.Errorf("%w (%s, for more than %s)", ErrWriting, w, settleTime)
		}
	}
	return throughID, nil
}

// writers are the open transactions that write chat records. SQLite has one
// writer at a time, so there an id is never visible before a lower one.
func writers(db *gorm.DB) ([]string, error) {
	var out []string
	if db.Dialector.Name() != "postgres" {
		return nil, nil
	}
	err := db.Raw(`SELECT DISTINCT virtualtransaction FROM pg_locks
		WHERE locktype = 'relation' AND mode = 'RowExclusiveLock' AND granted
		AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
		AND relation = 'llm_chat_records'::regclass`).Scan(&out).Error
	return out, err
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
	var rows []models.LLMChatRecord
	if err := q.Order("time_stamp").Limit(1).Find(&rows).Error; err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0].TimeStamp, nil
}

// Seal summarises the chat records of a UTC day with an id up to throughID,
// which comes from Settle, and marks the day as sealed. It does nothing for a
// day that is sealed already. A price change after it doesn't alter the day.
func (s *Service) Seal(ctx context.Context, day time.Time, throughID uint) error {
	day = models.UTCDay(day)
	next := day.AddDate(0, 0, 1)
	db := s.db.WithContext(ctx)
	var sealed int64
	if err := db.Model(&models.UsageDailyState{}).Where("day = ?", day).Count(&sealed).Error; err != nil || sealed > 0 {
		return err
	}
	// Outside the transaction, which on SQLite keeps every other writer waiting.
	// These records are settled: until the day is sealed only a price change can
	// alter them, and that counts for the day or doesn't. If the day is sealed
	// meanwhile, the rows are not used.
	rows, err := analytics.SummariseUsage(db.
		Where(models.TimeRange(db, "llm_chat_records.time_stamp", day, next)).
		Where("llm_chat_records.id <= ?", throughID))
	if err != nil {
		return err
	}
	repositories, err := models.SummariseRepositories(db.
		Where(models.TimeRange(db, "llm_chat_records.time_stamp", day, next)).
		Where("llm_chat_records.id <= ?", throughID))
	if err != nil {
		return err
	}
	return db.Transaction(func(tx *gorm.DB) error {
		// One Seal at a time, so that the checks below see every sealed day. Else a
		// day could be sealed while a later one is, and AddLate, in between, take
		// its records for late and add them again. SQLite has one writer at a time.
		if tx.Dialector.Name() == "postgres" {
			if err := tx.Exec("LOCK TABLE usage_daily_state IN SHARE ROW EXCLUSIVE MODE").Error; err != nil {
				return err
			}
		}
		state := models.UsageDailyState{Day: day, ThroughID: throughID, SealedAt: time.Now().UTC()}
		created := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&state)
		if created.Error != nil || created.RowsAffected == 0 {
			return created.Error
		}
		sealedBefore, err := models.SealedBefore(tx)
		if err != nil {
			return err
		}
		if sealedBefore.After(next) {
			return fmt.Errorf("sealing %s: %w: %s is sealed", day.Format(time.DateOnly), ErrOutOfOrder, sealedBefore.AddDate(0, 0, -1).Format(time.DateOnly))
		}
		// Reports would lose the records of a day that is passed over.
		from, err := models.SealedBefore(tx.Where("day < ?", day))
		if err != nil {
			return err
		}
		if from.Before(day) {
			older, err := firstRecord(tx, from, day)
			if err != nil {
				return err
			}
			if older != nil {
				return fmt.Errorf("sealing %s: %w: there are records from %s", day.Format(time.DateOnly), ErrOutOfOrder, older.UTC().Format(time.RFC3339))
			}
		}
		if len(rows) == 0 {
			return nil
		}
		if err := tx.CreateInBatches(rows, insertBatch).Error; err != nil {
			return err
		}
		return models.AddRepositoryUsage(tx, repositories)
	})
}

// AddLate moves the chat records that came too late for the summary of their
// day into it, and returns how many. Each is added and deleted in the same
// transaction. A day without records when later ones were sealed has no
// summary; its records are late too.
//
// It reads every record before the last sealed day's end, so call it after the
// sealed ones are deleted. As for those, that is at least a minute after Seal.
// Until then reports leave late records out.
func (s *Service) AddLate(ctx context.Context) (int64, error) {
	late, err := s.lateRecords(ctx)
	if err != nil {
		return 0, err
	}
	var total int64
	for batch := range slices.Chunk(late, lateBatch) {
		moved, err := s.addLateBatch(ctx, batch)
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
	day := models.UTCDaySQL(db)
	if db.Dialector.Name() != "postgres" {
		day += " || ' 00:00:00+00:00'" // as usage_daily_state stores it
	}
	return db.Unscoped().Model(&models.LLMChatRecord{}).
		Where(models.TimeRange(db, "time_stamp", time.Time{}, sealedBefore)).
		Where("NOT EXISTS (SELECT 1 FROM usage_daily_state s WHERE s.day = " + day + " AND s.through_id >= llm_chat_records.id)")
}

// addLateBatch moves those of the late records that are still there, and returns
// how many: another AddLate can have moved some.
func (s *Service) addLateBatch(ctx context.Context, late []uint) (moved int64, err error) {
	db := s.db.WithContext(ctx)
	err = db.Transaction(func(tx *gorm.DB) error {
		// The lock makes a second one wait, and then no longer find the same
		// records. (SQLite has one writer at a time.) It doesn't when a day is
		// sealed meanwhile, as the second one then locks another row: what
		// guarantees that a record is added once is the check of the number of
		// deleted records below.
		var last []models.UsageDailyState
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Order("day DESC").Limit(1).Find(&last).Error; err != nil || len(last) == 0 {
			return err
		}
		// Late is checked again: a record stays late, but after a failover that
		// lost it, a new record can have its id.
		var ids []uint
		if err := whereLate(tx, models.UTCDay(last[0].Day).AddDate(0, 0, 1)).Where("id IN ?", late).Pluck("id", &ids).Error; err != nil || len(ids) == 0 {
			return err
		}
		rows, err := analytics.SummariseUsage(tx.Where("llm_chat_records.id IN ?", ids))
		if err != nil {
			return err
		}
		if len(rows) > 0 {
			if err := tx.Clauses(addToSummary(tx)).CreateInBatches(rows, insertBatch).Error; err != nil {
				return err
			}
		}
		repositories, err := models.SummariseRepositories(tx.Where("llm_chat_records.id IN ?", ids))
		if err != nil {
			return err
		}
		if err := models.AddRepositoryUsage(tx, repositories); err != nil {
			return err
		}
		deleted := tx.Unscoped().Where("id IN ?", ids).Delete(&models.LLMChatRecord{})
		if deleted.Error != nil {
			return deleted.Error
		}
		if deleted.RowsAffected != int64(len(ids)) {
			return fmt.Errorf("adding late chat records: deleted %d of %d", deleted.RowsAffected, len(ids))
		}
		moved = deleted.RowsAffected
		return nil
	})
	if err != nil {
		return 0, err
	}
	return moved, nil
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
