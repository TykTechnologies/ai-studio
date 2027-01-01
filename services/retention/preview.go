package retention

import (
	"context"
	"errors"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	// previewCount is up to how many records Preview counts.
	previewCount = 1_000_000
	// previewTime is how long Preview searches, so that a page doesn't wait.
	previewTime = 2 * time.Second
)

// Preview is what a period would delete now.
type Preview struct {
	// Days is the period, and Cutoff the UTC midnight before which it lets go.
	Days   int
	Cutoff time.Time
	// Oldest is the time of the oldest record that would go; nil when there is
	// none, or it wasn't found in time.
	Oldest *time.Time
	// Records is how many would go, at most previewCount; More says that there are
	// more. It is nil when counting took too long.
	Records *int64
	More    bool
	// UpTo says that some of them can stay: chat records of a sealed day that are
	// still there. They wait for a repair (CountError), or a pass is deleting them.
	UpTo     bool
	Warnings []Warning
}

// Preview returns what the purge would delete of a data set if it were kept for
// that many days. It refuses what Save refuses. The chat records of a day whose
// count is wrong (CountError) are in it: they go once the day is repaired (UpTo).
func (s *Service) Preview(ctx context.Context, dataset models.RetentionDataset, days int) (Preview, error) {
	limits, err := s.allowed(ctx, dataset, days)
	if err != nil {
		return Preview{}, err
	}
	out := Preview{Days: days, Warnings: limits.WarningsFor(&days)}
	if out.Cutoff, err = s.daysAgo(ctx, days); err != nil {
		return Preview{}, err
	}
	limited, cancel := context.WithTimeout(ctx, s.previewTime)
	defer cancel()
	err = s.search(limited, dataset, &out)
	if err != nil && ctx.Err() == nil && errors.Is(limited.Err(), context.DeadlineExceeded) {
		err = nil
	}
	return out, err
}

func (s *Service) search(ctx context.Context, dataset models.RetentionDataset, out *Preview) error {
	db := s.db.WithContext(ctx)
	var sealedBefore time.Time
	expired := expiredEvents(db, dataset, out.Cutoff)
	if dataset == models.RetentionChatRecords {
		var err error
		if sealedBefore, err = models.SealedBefore(db); err != nil {
			return err
		}
		expired = s.expiredChatRecords(db, sealedBefore, out.Cutoff)
	}
	expired = expired.Session(&gorm.Session{})
	var n int64
	if err := db.Table("(?) AS expired", expired.Select("1 AS one").Limit(int(s.previewCount)+1)).Count(&n).Error; err != nil {
		return err
	}
	if !sealedBefore.IsZero() {
		var one []int
		err := expired.Where(models.TimeRange(db, "time_stamp", time.Time{}, sealedBefore)).
			Where("EXISTS (SELECT 1 FROM usage_daily_state s WHERE s.day = " + stateDaySQL(db) + " AND s.through_id >= llm_chat_records.id)").
			Select("1").Limit(1).Scan(&one).Error
		if err != nil {
			return err
		}
		out.UpTo = len(one) > 0
	}
	// Only now: without UpTo the number would say too much.
	if n > s.previewCount {
		n, out.More = s.previewCount, true
	}
	out.Records = &n
	// Last, as the number matters more: SQLite sorts all that has expired for it.
	order, dated := "time_stamp", "isfinite(time_stamp)" // -infinity has no date
	if !isPostgres(db) {
		order, dated = sqliteUTC(order), "1 = 1" // text, in the zone of its writer
	}
	var oldest []struct{ TimeStamp time.Time }
	if err := expired.Select("time_stamp").Where(dated).Order(order).Limit(1).Scan(&oldest).Error; err != nil {
		return err
	}
	if len(oldest) > 0 {
		at := oldest[0].TimeStamp.UTC()
		out.Oldest = &at
	}
	return nil
}

// expiredEvents selects what deleteEventsBatch deletes for a cutoff, in all its
// batches.
func expiredEvents(db *gorm.DB, dataset models.RetentionDataset, cutoff time.Time) *gorm.DB {
	return db.Table(string(dataset)).
		Where(models.TimeRange(db, "time_stamp", time.Time{}, cutoff)).
		Where(models.TimeRange(db, "created_at", time.Time{}, cutoff))
}

// expiredChatRecords selects what purgeChatRecords and purgeLate delete up to a
// cutoff, given what models.SealedBefore returns: all but what countKept counts,
// and what it would count once the day is sealed.
func (s *Service) expiredChatRecords(db *gorm.DB, sealedBefore, cutoff time.Time) *gorm.DB {
	usable := func(column, by string) string {
		if isPostgres(db) {
			return "COALESCE(" + column + " <= " + by + ", FALSE)"
		}
		return "COALESCE(" + sqliteUTC(column) + " <= " + sqliteUTC(by) + ", FALSE)"
	}
	stored := "llm_chat_records.created_at"
	q := db.Unscoped().Model(&models.LLMChatRecord{}).Where(models.TimeRange(db, "time_stamp", time.Time{}, cutoff))
	if sealedBefore.IsZero() {
		return q.Where(usable(stored, "?"), s.now().UTC())
	}
	return q.Where("(? OR "+usable(stored, "?")+")", models.TimeRange(db, "time_stamp", time.Time{}, sealedBefore), s.now().UTC()).
		Where("NOT EXISTS (SELECT 1 FROM usage_daily_state s WHERE s.day = " + stateDaySQL(db) + " AND s.through_id >= llm_chat_records.id AND NOT " + usable(stored, "s.sealed_at") + ")")
}
