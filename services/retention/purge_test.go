package retention

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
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
	n, err := s.deleteSealedBatch(context.Background(), day, &position{}, nil)
	require.NoError(t, err)
	return int(n)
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
		old(t, db, day, 1) // late, and only its id says so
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

// onFile is an SQLite database in a file, as Studio opens it, but one that doesn't
// wait for the write lock.
func onFile(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "studio.db")+"?_busy_timeout=0&_journal_mode=WAL&_txlock=immediate"), &gorm.Config{})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { pool.Close() })
	require.NoError(t, models.InitModels(db))
	events(t, db)
	return db
}

// batchesOf has a batch of each data set that deletes from before ago(40), and a
// function that stores n rows for it.
func batchesOf(t *testing.T, db *gorm.DB, s *Service) map[models.RetentionDataset]struct {
	store  func(n int)
	delete func(p *position) (int64, error)
} {
	day, ctx := ago(50), context.Background()
	type batch = struct {
		store  func(n int)
		delete func(p *position) (int64, error)
	}
	all := map[models.RetentionDataset]batch{chats: {
		store: func(n int) {
			old(t, db, day, n)
			seal(t, s, day)
			sealedAgo(t, db, time.Hour)
		},
		delete: func(p *position) (int64, error) { return s.deleteSealedBatch(ctx, day, p, nil) },
	}}
	for _, dataset := range []models.RetentionDataset{logs, compliance} {
		keep(db, dataset, ptr(40))
		all[dataset] = batch{
			store: func(n int) {
				for range n {
					storeEvent(t, db, dataset, day, day)
				}
			},
			delete: func(p *position) (int64, error) { return s.deleteEventsBatch(ctx, dataset, ago(40), p, nil) },
		}
	}
	return all
}

// On SQLite the search of a batch, which can take long, doesn't keep other writers
// waiting, and one that finds nothing doesn't wait for them either. The DELETE goes
// to the rows by their ids.
func TestDelete_SearchHoldsNoLock(t *testing.T) {
	db := onFile(t)
	s := sealService(db)
	for dataset, b := range batchesOf(t, db, s) {
		t.Run(string(dataset), func(t *testing.T) {
			b.store(3)
			var plan []string
			searched := 0
			name := "test:" + string(dataset)
			require.NoError(t, db.Callback().Row().After("*").Register(name, func(tx *gorm.DB) {
				if searchesIn(tx, dataset) {
					searched++
					assert.NoError(t, s.db.Exec("UPDATE apps SET name = name").Error)
				}
			}))
			require.NoError(t, db.Callback().Row().Before("*").Register(name+":plan", func(tx *gorm.DB) {
				if sql := tx.Statement.SQL.String(); strings.HasPrefix(sql, "DELETE FROM") {
					var rows []struct{ Detail string }
					assert.NoError(t, s.db.Session(&gorm.Session{NewDB: true}).Raw("EXPLAIN QUERY PLAN "+sql, tx.Statement.Vars...).Scan(&rows).Error)
					for _, row := range rows {
						plan = append(plan, row.Detail)
					}
				}
			}))
			n, err := b.delete(&position{})
			require.NoError(t, err)
			assert.EqualValues(t, 3, n)
			assert.Equal(t, 1, searched)
			require.NotEmpty(t, plan)
			for _, step := range plan {
				if strings.Contains(step, string(dataset)) || strings.Contains(step, "SEARCH r ") || strings.Contains(step, "SCAN r") {
					assert.Contains(t, step, "USING INTEGER PRIMARY KEY (rowid=?)", plan)
				}
			}

			require.NoError(t, db.Callback().Row().Remove(name))
			writer := db.Begin()
			require.NoError(t, writer.Error)
			defer writer.Rollback()
			n, err = b.delete(&position{})
			require.NoError(t, err)
			assert.Zero(t, n)
		})
	}
}

// Between the search and the DELETE, on SQLite, everything can change. The DELETE
// takes none that it wouldn't find itself.
func TestDelete_ChangedAfterSearch(t *testing.T) {
	change := func(sql string, args ...any) func(t *testing.T, db *gorm.DB, table string) {
		return func(t *testing.T, db *gorm.DB, table string) {
			assert.NoError(t, db.Exec(strings.ReplaceAll(sql, "TABLE", table), args...).Error)
		}
	}
	now := time.Now().UTC()
	for name, c := range map[string]struct {
		change func(t *testing.T, db *gorm.DB, table string)
		want   []uint // what it deletes of 1, 2 and 3
		left   int64
		only   models.RetentionDataset
	}{
		"kept longer":        {change: change("UPDATE retention_settings SET retention_days = 90"), left: 3},
		"kept":               {change: change("UPDATE retention_settings SET retention_days = NULL"), left: 3},
		"deleted elsewhere":  {change: change("DELETE FROM TABLE WHERE id <> 2"), want: []uint{2}},
		"all of them":        {change: change("DELETE FROM TABLE")},
		"id given out again": {change: change("UPDATE TABLE SET time_stamp = ?, created_at = ? WHERE id = 3", now, now), want: []uint{1, 2}, left: 1},
		"stored since":       {change: change("UPDATE TABLE SET created_at = ? WHERE id = 3", now), want: []uint{1, 2}, left: 1},
		"not sealed":         {change: change("DELETE FROM usage_daily_state"), left: 3, only: chats},
		"sealed just now":    {change: change("UPDATE usage_daily_state SET sealed_at = ?", now), left: 3, only: chats},
		"sealed without it":  {change: change("UPDATE usage_daily_state SET through_id = 2"), want: []uint{1, 2}, left: 1, only: chats},
	} {
		for _, dataset := range []models.RetentionDataset{logs, compliance, chats} {
			if c.only != "" && c.only != dataset {
				continue
			}
			t.Run(name+" "+string(dataset), func(t *testing.T) {
				db := onFile(t)
				s := sealService(db)
				b := batchesOf(t, db, s)[dataset]
				b.store(3)
				changed := 0
				require.NoError(t, db.Callback().Row().After("*").Register("test:change", func(tx *gorm.DB) {
					if searchesIn(tx, dataset) {
						changed++
						c.change(t, s.db, string(dataset))
					}
				}))
				var p position
				n, err := b.delete(&p)
				require.NoError(t, err)
				require.Equal(t, 1, changed)
				assert.EqualValues(t, len(c.want), n)
				var left, last int64
				require.NoError(t, db.Table(string(dataset)).Count(&left).Error)
				assert.Equal(t, c.left, left)
				if len(c.want) > 0 {
					last = int64(c.want[len(c.want)-1])
				}
				assert.EqualValues(t, last, p.id)
				if dataset == chats && name != "not sealed" {
					assert.EqualValues(t, len(c.want), state(t, db, ago(50)).Purged)
				}
			})
		}
	}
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
		n, err := s.deleteEventsBatch(ctx, dataset, ago(5), &position{}, nil)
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
			_, check := s.checkDay(ctx, day)
			return []error{settle, check, s.Seal(ctx, ago(49), settled)}
		}
		for i, err := range steps() {
			require.ErrorIs(t, err, ErrIDs, "step %d", i)
			assert.ErrorContains(t, err, "the last id given out is 2, but 5 was in use before")
		}
		_, err = s.AddLate(ctx)
		require.NoError(t, err, "nothing is late (TestPurge_LateCounterSetBack)")
		assert.EqualValues(t, 1, count(t, db, &models.UsageDailyState{}))
		_, broken := s.Settle(ctx)

		// The counter passes the old ids by itself.
		late := record(day.Add(time.Hour))
		late.ID = 3
		store(t, db, late)
		setLastID(t, db, 9)
		_, err = s.Settle(ctx)
		require.NoError(t, err)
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
				deleted, err := s.deleteSealedBatch(ctx, day, &position{}, nil)
				done := moments() < n
				at(0)
				if done {
					require.NoError(t, err)
					require.EqualValues(t, batch, deleted)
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
			_, err := s.deleteSealedBatch(context.Background(), day, &position{}, nil)
			_, check := s.checkDay(context.Background(), day)
			return errors.Join(err, check)
		}) {
			require.NoError(t, err)
		}
	}
	assert.Zero(t, leftOf(t, s, day))
	assert.EqualValues(t, 3*deleteBatch, state(t, db, day).Purged)
}

// A record whose time another transaction changes to one that is kept, while the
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
	for range 3 {
		storeEvent(t, db, models.RetentionProxyLogs, day, day)
	}
	chats := func() (int64, error) { return s.deleteSealedBatch(ctx, day, &position{}, nil) }
	logs := func() (int64, error) {
		return s.deleteEventsBatch(ctx, models.RetentionProxyLogs, ago(40), &position{}, nil)
	}
	for _, c := range []struct {
		table, column string
		del           func() (int64, error)
	}{{"llm_chat_records", "time_stamp", chats}, {"proxy_logs", "time_stamp", logs}, {"proxy_logs", "created_at", logs}} {
		table, del := c.table, c.del
		var before int64
		require.NoError(t, db.Table(table).Count(&before).Error)
		tx := db.Begin()
		t.Cleanup(func() { tx.Rollback() })
		require.NoError(t, tx.Exec("UPDATE "+table+" SET "+c.column+" = ? WHERE id = (SELECT MIN(id) FROM "+table+" WHERE time_stamp < ?)", time.Now(), ago(40)).Error)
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
		assert.Positive(t, deleted, table)
		var after, moved int64
		require.NoError(t, db.Table(table).Count(&after).Error)
		require.NoError(t, db.Table(table).Where(c.column+" > ?", ago(1)).Count(&moved).Error)
		assert.Equal(t, before-deleted, after, table)
		assert.EqualValues(t, 1, moved, "%s: %s", table, c.column)
		if table == "proxy_logs" { // for the next one
			storeEvent(t, db, models.RetentionProxyLogs, day, day)
			storeEvent(t, db, models.RetentionProxyLogs, day, day)
		}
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
				n, err := s.deleteEventsBatch(ctx, dataset, cutoff, &position{}, nil)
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
		_, err := New(db, performance(35)).deleteEventsBatch(ctx, models.RetentionChatRecords, ago(40), &position{}, nil)
		require.ErrorIs(t, err, ErrInvalid, "chat records are sealed first")
	})
}

// More records of another day than a batch, with lower ids, don't take the
// batch's place.
func TestDelete_FindsItsDay_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := sealService(db)
		day := ago(50)
		old(t, db, ago(49), deleteBatch+1)
		old(t, db, day, 3)
		seal(t, s, day)
		sealedAgo(t, db, time.Hour)
		assert.Equal(t, 3, deleteDay(t, s, day))
		assert.EqualValues(t, deleteBatch+1, count(t, db, &models.LLMChatRecord{}))
	})
}

func TestDeleteEvents_Batches_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		events(t, db)
		s := New(db, performance(35))
		var logs []models.ProxyLog
		var compliance []models.ComplianceEvent
		add := func(n int, happened, stored time.Time) {
			for range n {
				logs = append(logs, models.ProxyLog{Model: gorm.Model{CreatedAt: stored}, TimeStamp: happened})
				compliance = append(compliance, models.ComplianceEvent{Model: gorm.Model{CreatedAt: stored}, TimeStamp: happened})
			}
		}
		// Those that are kept have lower ids, and don't take the batch's place.
		add(deleteBatch, ago(50), ago(1))
		add(deleteBatch, ago(1), ago(50))
		add(deleteBatch+5, ago(50), ago(50))
		require.NoError(t, db.CreateInBatches(&logs, 200).Error)
		require.NoError(t, db.CreateInBatches(&compliance, 200).Error)
		for _, dataset := range []models.RetentionDataset{models.RetentionProxyLogs, models.RetentionComplianceEvents} {
			keep(db, dataset, ptr(40))
			for _, want := range []int64{deleteBatch, 5, 0} {
				n, err := s.deleteEventsBatch(ctx, dataset, ago(40), &position{}, nil)
				require.NoError(t, err)
				assert.Equal(t, want, n, dataset)
			}
		}
	})
}

// The day is UTC's, whatever the time zone of the database session. The times are
// fixed, as the local date differs from UTC's for a part of the day only.
func TestExpired_SessionTimeZone_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 2)
	s := sealService(db)
	keep(db, models.RetentionChatRecords, ptr(40))
	today := ago(5)
	for zone, at := range map[string]time.Duration{
		"Pacific/Kiritimati": 12*time.Hour + 30*time.Minute, // tomorrow there
		"Pacific/Pago_Pago":  30 * time.Minute,              // yesterday there
		"UTC":                12 * time.Hour,
	} {
		s.now = func() time.Time { return today.Add(at) }
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			require.NoError(t, tx.Exec("SET LOCAL TIME ZONE '"+zone+"'").Error)
			for cutoff, want := range map[time.Time]bool{today.AddDate(0, 0, -40): true, today.AddDate(0, 0, -39): false} {
				var expired bool
				require.NoError(t, tx.Raw("SELECT ?", s.expired(tx, models.RetentionChatRecords, cutoff, 1)).Scan(&expired).Error)
				assert.Equal(t, want, expired, "%s: %s", zone, cutoff)
			}
			return nil
		}))
	}
}

// What is committed while Seal waits for its lock is still seen by its checks.
func TestSeal_ChecksAfterLock_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 5)
	ctx := context.Background()
	s := sealService(db)
	day := ago(50)
	old(t, db, day, 4)
	require.NoError(t, db.Unscoped().Delete(&models.LLMChatRecord{}, 2).Error)
	settled, err := s.Settle(ctx)
	require.NoError(t, err)
	sealing := func(meanwhile func()) error {
		t.Helper()
		tx := db.Begin()
		t.Cleanup(func() { tx.Rollback() })
		require.NoError(t, tx.Exec("LOCK TABLE usage_daily_state IN SHARE ROW EXCLUSIVE MODE").Error)
		done := make(chan error, 1)
		go func() { done <- s.Seal(ctx, day, settled) }()
		require.Eventually(t, func() bool {
			var waiting int64
			err := db.Raw(`SELECT COUNT(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()
				AND query LIKE 'LOCK TABLE usage_daily_state%'`).Scan(&waiting).Error
			return err == nil && waiting > 0
		}, 30*time.Second, 10*time.Millisecond)
		meanwhile()
		require.NoError(t, tx.Commit().Error)
		return <-done
	}
	require.ErrorIs(t, sealing(func() { oldWithID(t, db, ago(51), 2, ago(51)) }), ErrOutOfOrder)
	require.NoError(t, db.Unscoped().Delete(&models.LLMChatRecord{}, 2).Error)
	var found *CountError
	require.ErrorAs(t, sealing(func() { oldWithID(t, db, day, 2, day) }), &found)
	assert.Equal(t, CountError{Day: day, Records: 3, Left: 4}, *found)
	assert.Zero(t, count(t, db, &models.UsageDailyState{}))
}

// Records of a day that is passed over, which come after Seal has looked for
// them, are late: AddLate adds them.
func TestSeal_RecordsAfterTheSearch_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := sealService(db)
		first, between, day := ago(52), ago(51), ago(50)
		old(t, db, first, 1)
		old(t, db, day, 2)
		seal(t, s, first)
		settled, err := s.Settle(ctx)
		require.NoError(t, err)
		done := false
		require.NoError(t, db.Callback().Query().After("*").Register("test:after", func(tx *gorm.DB) {
			if done || !strings.Contains(tx.Statement.SQL.String(), "time_stamp IS NOT NULL") {
				return
			}
			done = true
			old(t, db, between, 3)
			old(t, db, first.AddDate(0, 0, -1), 1)
		}))
		require.NoError(t, s.Seal(ctx, day, settled))
		require.True(t, done)
		moved, err := s.AddLate(ctx)
		require.NoError(t, err)
		assert.EqualValues(t, 4, moved)
		requests := map[string]int64{}
		for _, row := range summaries(t, db) {
			requests[row.Day.Format(time.DateOnly)] += row.Requests
		}
		want := map[string]int64{}
		for d, n := range map[time.Time]int64{first.AddDate(0, 0, -1): 1, first: 1, between: 3, day: 2} {
			want[d.Format(time.DateOnly)] = n
		}
		assert.Equal(t, want, requests)
		assert.EqualValues(t, 1, leftOf(t, s, first))
		assert.EqualValues(t, 2, leftOf(t, s, day))
	})
}

// Fewer records than were summed is a mismatch too. The reason names only the
// records that were stored after the seal, are in the count and have a sealed id.
func TestCheckDay_Mismatch_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := sealService(db)
		day := ago(50)
		old(t, db, day, 5)
		require.NoError(t, db.Unscoped().Delete(&models.LLMChatRecord{}, []uint{2, 3}).Error)
		seal(t, s, day)
		sealedAgo(t, db, time.Hour)
		require.NoError(t, db.Unscoped().Delete(&models.LLMChatRecord{}, 1).Error)
		found := mismatch(t, s, day)
		assert.Equal(t, CountError{Day: day, Records: 3, Left: 2, Sealed: true}, *found)
		assert.ErrorContains(t, found, "something else removed records")

		oldWithID(t, db, day, 1, day)
		assert.EqualValues(t, 3, leftOf(t, s, day))
		oldWithID(t, db, day, 2, time.Now())
		oldWithID(t, db, day, 3, time.Now())
		require.NoError(t, db.Delete(&models.LLMChatRecord{}, 3).Error)
		store(t, db, record(day.Add(time.Hour))) // late
		found = mismatch(t, s, day)
		assert.Equal(t, CountError{Day: day, Records: 3, Left: 4, Newer: 1, Sealed: true}, *found)
		assert.ErrorContains(t, found, "given out again")
	})
}
