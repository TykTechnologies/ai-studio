package retention

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ago is a UTC day.
func ago(days int) time.Time { return models.UTCDay(time.Now()).AddDate(0, 0, -days) }

// notAtMidnight waits when the UTC day is about to end: what has expired is
// counted in days.
func notAtMidnight() {
	if left := time.Until(ago(-1)); left < 2*time.Minute {
		time.Sleep(left + time.Second)
	}
}

// old are n records of a day that were stored then.
func old(t *testing.T, db *gorm.DB, day time.Time, n int) {
	t.Helper()
	records := make([]models.LLMChatRecord, n)
	for i := range records {
		records[i] = record(day.Add(time.Hour))
		records[i].CreatedAt = day.Add(2 * time.Hour)
	}
	require.NoError(t, db.CreateInBatches(&records, 200).Error)
}

// oldWithID stores a record with an id that is free.
func oldWithID(t *testing.T, db *gorm.DB, day time.Time, id uint, created time.Time) {
	t.Helper()
	r := record(day.Add(3 * time.Hour))
	r.ID, r.CreatedAt = id, created
	require.NoError(t, db.Create(&r).Error)
}

// sealedAgo moves the seals back, so that no report reads the records any more.
func sealedAgo(t *testing.T, db *gorm.DB, d time.Duration) {
	t.Helper()
	require.NoError(t, db.Exec("UPDATE usage_daily_state SET sealed_at = ?", time.Now().UTC().Add(-d)).Error)
}

func deleteDay(t *testing.T, s *Service, day time.Time) int {
	t.Helper()
	n, err := s.deleteSealedBatch(context.Background(), day)
	require.NoError(t, err)
	return n
}

func leftOf(t *testing.T, s *Service, day time.Time) int64 {
	t.Helper()
	left, err := s.checkDay(context.Background(), day)
	require.NoError(t, err)
	return left
}

func state(t *testing.T, db *gorm.DB, day time.Time) models.UsageDailyState {
	t.Helper()
	var row models.UsageDailyState
	require.NoError(t, db.Where("day = ?", day).First(&row).Error)
	return row
}

func mismatch(t *testing.T, s *Service, day time.Time) *CountError {
	t.Helper()
	_, err := s.checkDay(context.Background(), day)
	var found *CountError
	require.ErrorAs(t, err, &found)
	return found
}

func TestDelete_Batches_Postgres(t *testing.T) {
	notAtMidnight()
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := sealService(db)
		day, next := ago(50), ago(49)
		first, last, before, after := record(day), record(next.Add(-time.Millisecond)), record(day.Add(-time.Millisecond)), record(next)
		first.CreatedAt, last.CreatedAt = day, next
		store(t, db, first, last, before, after)
		old(t, db, day, 2*deleteBatch+300)
		// One that was deleted softly goes, and isn't in the count.
		require.NoError(t, db.Delete(&models.LLMChatRecord{}, 5).Error)
		seal(t, s, day.AddDate(0, 0, -1), day)
		reported := report(t, db)
		const summed = 2*deleteBatch + 301
		assert.EqualValues(t, summed, state(t, db, day).Records)

		assert.Zero(t, deleteDay(t, s, day), "a report can still read them")
		sealedAgo(t, db, reportTime-10*time.Second)
		assert.Zero(t, deleteDay(t, s, day), "a report can still read them")
		sealedAgo(t, db, reportTime+time.Second)
		store(t, db, record(day.Add(time.Hour))) // late
		remaining := summed + 1
		for _, want := range []int{deleteBatch, deleteBatch, 302, 0} {
			assert.EqualValues(t, remaining, leftOf(t, s, day))
			assert.Equal(t, want, deleteDay(t, s, day))
			remaining -= want
		}
		assert.Zero(t, leftOf(t, s, day))
		assert.EqualValues(t, summed, state(t, db, day).Purged)
		var left []uint
		require.NoError(t, db.Unscoped().Model(&models.LLMChatRecord{}).Order("id").Pluck("id", &left).Error)
		assert.Equal(t, []uint{3, 4, 2*deleteBatch + 305}, left, "the days beside it, and the late one")
		assert.Equal(t, reported, report(t, db))
		moved, err := s.AddLate(ctx)
		require.NoError(t, err)
		assert.EqualValues(t, 1, moved)
		assert.Zero(t, leftOf(t, s, day))

		assert.Zero(t, deleteDay(t, s, next), "not sealed")
	})
}

// A record that is missing from the total stays, however many late ones are
// added to it since.
func TestDelete_ShortSealNotHiddenByLate_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := sealService(db)
		day := ago(50)
		old(t, db, day, 4)
		require.NoError(t, db.Unscoped().Delete(&models.LLMChatRecord{}, 2).Error)
		seal(t, s, day)
		oldWithID(t, db, day, 2, day.Add(3*time.Hour)) // Settle was wrong
		store(t, db, record(day.Add(time.Hour)))
		moved, err := s.AddLate(ctx)
		require.NoError(t, err)
		require.EqualValues(t, 1, moved)
		assert.EqualValues(t, 4, summaries(t, db)[0].Requests, "as many as are left")

		found := mismatch(t, s, day)
		assert.Equal(t, CountError{Day: day, Records: 3, Left: 4, Sealed: true}, *found)
		assert.ErrorContains(t, found, day.Format(time.DateOnly)+" needs a repair")
		assert.ErrorContains(t, found, "3 were summed, 0 of them deleted, and 4 are left: the day was sealed with a total that is too low")
	})
}

func TestCountError(t *testing.T) {
	for want, e := range map[string]CountError{
		"not sealed: 3 chat records were summed, but there are 4": {Records: 3, Left: 4},
		"something else removed":                                  {Records: 3, Purged: 1, Left: 1, Sealed: true},
		"given out again":                                         {Records: 3, Purged: 1, Left: 3, Newer: 1, Sealed: true},
		"come back, from a backup":                                {Records: 3, Purged: 1, Left: 3, Sealed: true},
		"total that is too low":                                   {Records: 3, Left: 4, Sealed: true},
	} {
		assert.ErrorContains(t, &e, want)
	}
}

// What counts is the period now, not the one the day was sealed under.
func TestDelete_KeepsByThePeriodNow_Postgres(t *testing.T) {
	notAtMidnight()
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := sealService(db)
		day := ago(50)
		old(t, db, day, 3)
		seal(t, s, day)
		sealedAgo(t, db, time.Hour)
		keep(db, models.RetentionChatRecords, nil)
		assert.Zero(t, deleteDay(t, s, day), "no setting")
		for _, days := range []int{0, -1, 90, 50} {
			keep(db, models.RetentionChatRecords, ptr(days))
			assert.Zero(t, deleteDay(t, s, day), "%d days", days)
		}
		keep(db, models.RetentionChatRecords, ptr(36))
		s.conf = performance(49)
		assert.Zero(t, deleteDay(t, s, day), "a minimum of 50 days")
		require.NoError(t, db.Exec("DELETE FROM retention_settings").Error)
		keep(db, models.RetentionProxyLogs, ptr(36))
		assert.Zero(t, deleteDay(t, s, day), "the setting of another data set")
		keep(db, models.RetentionChatRecords, ptr(49))
		s.conf = performance(48)
		assert.Equal(t, 3, deleteDay(t, s, day))
	})
}

// Sealing a day that is still kept would let AddLate take its new records.
func TestSeal_OnlyExpiredDays_Postgres(t *testing.T) {
	notAtMidnight()
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := sealService(db)
		day := ago(50)
		old(t, db, day, 1)
		settled, err := s.Settle(ctx)
		require.NoError(t, err)
		for _, days := range []*int{nil, ptr(50)} {
			keep(db, models.RetentionChatRecords, days)
			require.ErrorIs(t, s.Seal(ctx, day, settled), ErrNotExpired)
		}
		assert.Zero(t, count(t, db, &models.UsageDailyState{}))
		assert.Zero(t, count(t, db, &models.UsageDaily{}))
		keep(db, models.RetentionChatRecords, ptr(49))
		require.NoError(t, s.Seal(ctx, day, settled))
	})
}

// With Studio's clock a year ahead, Postgres' own decides; with it behind,
// Studio's does.
func TestExpired_EarlierClock_Postgres(t *testing.T) {
	notAtMidnight()
	db := pgtest.OpenPostgres(t, 3)
	ctx := context.Background()
	s := sealService(db)
	studio := func(ahead time.Duration) { s.now = func() time.Time { return time.Now().Add(ahead) } }
	day, recent := ago(50), ago(10)
	old(t, db, day, 1)
	old(t, db, recent, 1)
	settled, err := s.Settle(ctx)
	require.NoError(t, err)
	studio(365 * 24 * time.Hour)
	require.NoError(t, s.Seal(ctx, day, settled))
	require.ErrorIs(t, s.Seal(ctx, recent, settled), ErrNotExpired)
	assert.WithinDuration(t, time.Now(), state(t, db, day).SealedAt, time.Minute, "by the database's clock")
	assert.Zero(t, deleteDay(t, s, day), "sealed just now")
	sealedAgo(t, db, time.Hour)
	studio(-30 * 24 * time.Hour)
	assert.Zero(t, deleteDay(t, s, day))

	events(t, db)
	for _, dataset := range []models.RetentionDataset{models.RetentionProxyLogs, models.RetentionComplianceEvents} {
		keep(db, dataset, ptr(40))
		storeEvent(t, db, dataset, recent, recent)
		studio(365 * 24 * time.Hour)
		n, err := s.deleteEventsBatch(ctx, dataset, ago(5))
		require.NoError(t, err)
		assert.Zero(t, n, dataset)
	}
}

// The minute that reports have starts when the seal is done, not when its count
// begins.
func TestSeal_TimeIsTakenLast_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 3)
	s := sealService(db)
	day := ago(50)
	old(t, db, day, 1)
	var counted time.Time
	require.NoError(t, db.Callback().Create().After("*").Register("test:clock", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.([]models.UsageDaily); ok {
			time.Sleep(50 * time.Millisecond)
			assert.NoError(t, db.Raw("SELECT clock_timestamp()").Scan(&counted).Error)
		}
	}))
	seal(t, s, day)
	require.False(t, counted.IsZero())
	assert.True(t, state(t, db, day).SealedAt.After(counted))
}

// A record that appears between the sum and the count, although Settle ruled it
// out, undoes the seal. The next pass has the right total.
func TestSeal_CountDiffers_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := sealService(db)
		day := ago(50)
		old(t, db, day, 4)
		require.NoError(t, db.Unscoped().Delete(&models.LLMChatRecord{}, 2).Error)
		settled, err := s.Settle(ctx)
		require.NoError(t, err)
		done := false
		require.NoError(t, db.Callback().Query().After("*").Register("test:slip", func(tx *gorm.DB) {
			if !done && strings.Contains(tx.Statement.SQL.String(), "utc_day") {
				done = true
				oldWithID(t, db, day, 2, day.Add(time.Hour))
			}
		}))
		err = s.Seal(ctx, day, settled)
		var found *CountError
		require.ErrorAs(t, err, &found)
		assert.Equal(t, CountError{Day: day, Records: 3, Left: 4}, *found)
		assert.Zero(t, count(t, db, &models.UsageDailyState{}))
		assert.Zero(t, count(t, db, &models.UsageDaily{}))

		require.NoError(t, s.Seal(ctx, day, settled))
		assert.EqualValues(t, 4, state(t, db, day).Records)
		assert.EqualValues(t, 4, leftOf(t, s, day))
	})
}

// repairIn runs the SQL that an error recommends.
func repairIn(t *testing.T, db *gorm.DB, err error) {
	t.Helper()
	_, repair, ok := strings.Cut(err.Error(), "Run: ")
	require.True(t, ok, err)
	require.NoError(t, db.Exec(regexp.MustCompile(`\. Then .*`).ReplaceAllString(repair, "")).Error)
}

// setLastID sets the counter that new ids come from.
func setLastID(t *testing.T, db *gorm.DB, id uint) {
	t.Helper()
	if isPostgres(db) {
		require.NoError(t, db.Exec("SELECT setval(pg_get_serial_sequence('llm_chat_records', 'id'), ?)", id).Error)
		return
	}
	require.NoError(t, db.Exec("UPDATE sqlite_sequence SET seq = ? WHERE name = 'llm_chat_records'", id).Error)
}

// Ids that start again below the sealed ones stop everything, until the counter
// is repaired. A record that got such an id is never deleted.
func TestDelete_IDsStartAgain_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := sealService(db)
		day := ago(50)
		old(t, db, day, 5)
		seal(t, s, day)
		sealedAgo(t, db, time.Hour)
		require.Equal(t, 5, deleteDay(t, s, day))
		settled, err := s.Settle(ctx)
		require.NoError(t, err, "with an empty table")
		settled.ThroughID = 5

		setLastID(t, db, 2)
		steps := func() []error {
			_, settle := s.Settle(ctx)
			_, late := s.AddLate(ctx)
			_, check := s.checkDay(ctx, day)
			return []error{settle, late, check, s.Seal(ctx, ago(49), settled)}
		}
		for i, err := range steps() {
			require.ErrorIs(t, err, ErrIDs, "step %d", i)
			assert.ErrorContains(t, err, "the last id given out is 2, but 5 was in use before")
		}
		assert.EqualValues(t, 1, count(t, db, &models.UsageDailyState{}))
		_, broken := s.Settle(ctx)

		// The counter passes the old ids by itself.
		late := record(day.Add(time.Hour))
		late.ID = 3
		store(t, db, late)
		setLastID(t, db, 9)
		for i, err := range steps()[:2] {
			require.NoError(t, err, "step %d", i)
		}
		assert.Zero(t, deleteDay(t, s, day), "it is in no total")
		found := mismatch(t, s, day)
		assert.Equal(t, CountError{Day: day, Records: 5, Purged: 5, Left: 1, Newer: 1, Sealed: true}, *found)
		assert.ErrorContains(t, found, "ids of records were given out again")

		// The repair raises the counter, and never lowers it.
		repairIn(t, db, broken)
		next := record(time.Now())
		require.NoError(t, db.Create(&next).Error)
		assert.EqualValues(t, 10, next.ID)
		require.NoError(t, db.Unscoped().Delete(&models.LLMChatRecord{}, []uint{3, 10}).Error)
		setLastID(t, db, 2)
		if !isPostgres(db) {
			require.NoError(t, db.Exec("DELETE FROM sqlite_sequence WHERE name = 'llm_chat_records'").Error)
		}
		_, err = s.Settle(ctx)
		require.ErrorIs(t, err, ErrIDs)
		repairIn(t, db, err)
		next.ID = 0
		require.NoError(t, db.Create(&next).Error)
		assert.EqualValues(t, 6, next.ID)
	})
}

// The ids that a restored table has can also be above the counter.
func TestSettle_CounterBelowRecords_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := sealService(db)
		old(t, db, ago(50), 5)
		setLastID(t, db, 4)
		_, err := s.Settle(context.Background())
		require.ErrorIs(t, err, ErrIDs)
	})
}

func TestSettle_Sequence_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 3)
	s := sealService(db)
	ctx := context.Background()
	refused := func(change, message string) error {
		t.Helper()
		require.NoError(t, db.Exec(change).Error)
		_, err := s.Settle(ctx)
		require.ErrorIs(t, err, ErrIDs)
		require.ErrorContains(t, err, message)
		return err
	}
	repairIn(t, db, refused("ALTER SEQUENCE llm_chat_records_id_seq CACHE 50", "has CACHE 50"))
	repairIn(t, db, refused("ALTER SEQUENCE llm_chat_records_id_seq OWNED BY NONE", "owns no sequence"))
	_, err := s.Settle(ctx)
	require.NoError(t, err)
	refused("ALTER SEQUENCE llm_chat_records_id_seq INCREMENT -1 MINVALUE -100 START 1", "counts down")
}

// After a failover, or a restart, what Settle found is no longer true.
func TestSettle_ServerChanged_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 3)
	ctx := context.Background()
	s := sealService(db)
	day := ago(50)
	old(t, db, day, 1)
	settled, err := s.Settle(ctx)
	require.NoError(t, err)
	require.False(t, settled.server.IsZero())
	require.NoError(t, settled.sameServer(settled.server, false))
	require.ErrorIs(t, settled.sameServer(settled.server, true), ErrIDs, "a standby")

	other := settled
	other.server = settled.server.Add(-time.Second)
	_, err = other.writers(db)
	require.ErrorIs(t, err, ErrIDs)
	require.ErrorIs(t, s.Seal(ctx, day, other), ErrIDs)
	assert.Zero(t, count(t, db, &models.UsageDailyState{}))

	// The new one has given out fewer ids.
	other = settled
	other.ThroughID = 100
	require.ErrorIs(t, s.Seal(ctx, day, other), ErrIDs)
	require.NoError(t, s.Seal(ctx, day, settled))
}

// A record without created_at, or with one from a clock that was ahead, is kept.
// That is no mismatch when it was summed.
func TestDelete_KeptRecords_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := sealService(db)
		day, second := ago(50), ago(49)
		old(t, db, day, 4)
		old(t, db, second, 2)
		require.NoError(t, db.Exec("UPDATE llm_chat_records SET created_at = NULL WHERE id IN (2, 5)").Error)
		require.NoError(t, db.Exec("UPDATE llm_chat_records SET created_at = ? WHERE id = 3", time.Now().Add(time.Hour)).Error)
		seal(t, s, day, second)
		sealedAgo(t, db, time.Hour)
		for _, want := range []int{2, 0} {
			assert.Equal(t, want, deleteDay(t, s, day))
			assert.EqualValues(t, 2, leftOf(t, s, day))
		}

		// One that was not summed.
		oldWithID(t, db, second, 1, time.Time{})
		require.NoError(t, db.Exec("UPDATE llm_chat_records SET created_at = NULL WHERE id = 1").Error)
		found := mismatch(t, s, second)
		assert.Equal(t, CountError{Day: second, Records: 2, Left: 3, Sealed: true}, *found)
	})
}

// Wherever a batch stops, the count is exact.
func TestDelete_Crash_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := sealService(db)
		at, moments := crashAt(t, db)
		day := ago(50)
		old(t, db, day, deleteBatch+20)
		require.NoError(t, db.Delete(&models.LLMChatRecord{}, 7).Error)
		seal(t, s, day)
		sealedAgo(t, db, time.Hour)
		left := int64(deleteBatch + 20)
		for _, batch := range []int{deleteBatch, 20} {
			crashes := 0
			for n := 1; ; n++ {
				at(n)
				deleted, err := s.deleteSealedBatch(ctx, day)
				done := moments() < n
				at(0)
				if done {
					require.NoError(t, err)
					require.Equal(t, batch, deleted)
					break
				}
				crashes++
				require.ErrorIs(t, err, errCrash, "moment %d", n)
				require.Zero(t, deleted)
				require.Equal(t, left, leftOf(t, s, day), "moment %d", n)
			}
			assert.GreaterOrEqual(t, crashes, 5)
			left -= int64(batch)
			assert.Equal(t, left, leftOf(t, s, day))
		}
		row := state(t, db, day)
		assert.Equal(t, row.Records, row.Purged)
	})
}

func TestDelete_TwoAtOnce_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 8)
	s := sealService(db)
	day := ago(50)
	old(t, db, day, 3*deleteBatch)
	seal(t, s, day)
	sealedAgo(t, db, time.Hour)
	for range 6 {
		for _, err := range pgtest.Concurrently(4, func(int) error {
			_, err := s.deleteSealedBatch(context.Background(), day)
			_, check := s.checkDay(context.Background(), day)
			return errors.Join(err, check)
		}) {
			require.NoError(t, err)
		}
	}
	assert.Zero(t, leftOf(t, s, day))
	assert.EqualValues(t, 3*deleteBatch, state(t, db, day).Purged)
}

// A record that another transaction moves to a day that is kept, while the
// DELETE waits for it, stays.
func TestDelete_RecordMoved_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 5)
	ctx := context.Background()
	s := sealService(db)
	keep(db, models.RetentionProxyLogs, ptr(40))
	day := ago(50)
	old(t, db, day, 2)
	seal(t, s, day)
	sealedAgo(t, db, time.Hour)
	events(t, db)
	storeEvent(t, db, models.RetentionProxyLogs, day, day)
	for table, del := range map[string]func() (int64, error){
		"llm_chat_records": func() (int64, error) { n, err := s.deleteSealedBatch(ctx, day); return int64(n), err },
		"proxy_logs":       func() (int64, error) { return s.deleteEventsBatch(ctx, models.RetentionProxyLogs, ago(40)) },
	} {
		var before int64
		require.NoError(t, db.Table(table).Count(&before).Error)
		tx := db.Begin()
		t.Cleanup(func() { tx.Rollback() })
		require.NoError(t, tx.Exec("UPDATE "+table+" SET time_stamp = ? WHERE id = 1", time.Now()).Error)
		var deleted int64
		done := make(chan error, 1)
		go func() {
			var err error
			deleted, err = del()
			done <- err
		}()
		require.Eventually(t, func() bool {
			var waiting int64
			err := db.Raw(`SELECT COUNT(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()
				AND query LIKE 'DELETE FROM%' || ? || '%'`, table).Scan(&waiting).Error
			return err == nil && waiting > 0
		}, 30*time.Second, 10*time.Millisecond, table)
		require.NoError(t, tx.Commit().Error)
		require.NoError(t, <-done)
		assert.Equal(t, before-1, deleted, table)
	}
}

// events creates the tables that analytics.Migrate does.
func events(t *testing.T, db *gorm.DB) {
	t.Helper()
	require.NoError(t, db.AutoMigrate(&models.ProxyLog{}, &models.ComplianceEvent{}))
}

func storeEvent(t *testing.T, db *gorm.DB, dataset models.RetentionDataset, happened, stored time.Time) {
	t.Helper()
	if dataset == models.RetentionProxyLogs {
		require.NoError(t, db.Create(&models.ProxyLog{Model: gorm.Model{CreatedAt: stored}, TimeStamp: happened}).Error)
		return
	}
	require.NoError(t, db.Create(&models.ComplianceEvent{Model: gorm.Model{CreatedAt: stored}, TimeStamp: happened}).Error)
}

func TestDeleteEvents_Postgres(t *testing.T) {
	notAtMidnight()
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		events(t, db)
		for _, dataset := range []models.RetentionDataset{models.RetentionProxyLogs, models.RetentionComplianceEvents} {
			s := New(db, performance(35))
			cutoff := ago(40)
			before := cutoff.Add(-time.Millisecond)
			table := string(dataset)
			storeEvent(t, db, dataset, before, before)
			storeEvent(t, db, dataset, before.In(time.FixedZone("", 13*3600)), before.In(time.FixedZone("", -10*3600)))
			storeEvent(t, db, dataset, cutoff, before)                        // 3: on the boundary
			storeEvent(t, db, dataset, before.AddDate(0, 0, -20), time.Now()) // 4: reported late
			storeEvent(t, db, dataset, before, before)                        // 5: no created_at
			storeEvent(t, db, dataset, before, before)                        // 6: no time_stamp
			storeEvent(t, db, dataset, before, before)                        // 7: deleted softly
			require.NoError(t, db.Exec("UPDATE "+table+" SET created_at = NULL WHERE id = 5").Error)
			require.NoError(t, db.Exec("UPDATE "+table+" SET time_stamp = NULL WHERE id = 6").Error)
			require.NoError(t, db.Exec("UPDATE "+table+" SET deleted_at = ? WHERE id = 7", before).Error)
			del := func(what string, want int64, cutoff time.Time) {
				t.Helper()
				n, err := s.deleteEventsBatch(ctx, dataset, cutoff)
				require.NoError(t, err)
				assert.Equal(t, want, n, "%s: %s", dataset, what)
			}
			del("no setting", 0, cutoff)
			keep(db, dataset, nil)
			del("keep everything", 0, cutoff)
			keep(db, dataset, ptr(41))
			del("raised since the cutoff was worked out", 0, cutoff)
			keep(db, dataset, ptr(40))
			del("a cutoff that is too late", 0, cutoff.AddDate(0, 0, 1))
			if dataset == models.RetentionComplianceEvents {
				require.NoError(t, db.Exec("UPDATE retention_settings SET confirmed_at = NULL").Error)
				del("not confirmed", 0, cutoff)
				keep(db, dataset, ptr(40))
			} else {
				s.conf = performance(40)
				del("a minimum of 41 days", 0, cutoff)
				s.conf = performance(35)
			}
			del("expired", 3, cutoff)
			del("again", 0, cutoff)
			var left []uint
			require.NoError(t, db.Table(table).Order("id").Pluck("id", &left).Error)
			assert.Equal(t, []uint{3, 4, 5, 6}, left, dataset)
		}
		_, err := New(db, performance(35)).deleteEventsBatch(ctx, models.RetentionChatRecords, ago(40))
		require.ErrorIs(t, err, ErrInvalid, "chat records are sealed first")
	})
}
