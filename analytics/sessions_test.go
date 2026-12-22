package analytics

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func sessionRecord(session string) *models.LLMChatRecord {
	r := &models.LLMChatRecord{AppID: 1, Name: "m", Currency: "USD", TimeStamp: time.Now()}
	r.SessionID, r.SessionBinding = session, models.WorkUnitInferred
	return r
}

func forEachSessionDB(t *testing.T, f func(t *testing.T, db *gorm.DB)) {
	for name, open := range map[string]func(*testing.T) *gorm.DB{"sqlite": edgeBatchSQLite, "postgres": postgresSchemaDB} {
		t.Run(name, func(t *testing.T) {
			db := open(t)
			require.NoError(t, db.AutoMigrate(&models.WorkUnit{}))
			f(t, db)
		})
	}
}

// Every chat record that was stored before Stop returned has its session.
func TestSessions_WrittenOnStop_Postgres(t *testing.T) {
	forEachSessionDB(t, func(t *testing.T, db *gorm.DB) {
		h := edgeBatchHandler(t, db)
		const n = 40
		for i := range n {
			h.RecordChatRecord(context.Background(), sessionRecord(fmt.Sprintf("s%02d", i)))
		}
		require.Eventually(t, func() bool {
			var stored int64
			return db.Model(&models.LLMChatRecord{}).Count(&stored).Error == nil && stored > 0
		}, 10*time.Second, time.Millisecond)
		h.Stop()
		var recs []string
		require.NoError(t, db.Model(&models.LLMChatRecord{}).Order("session_id").Pluck("session_id", &recs).Error)
		var units []string
		require.NoError(t, db.Model(&models.WorkUnit{}).Order("external_key").Pluck("external_key", &units).Error)
		assert.NotEmpty(t, recs)
		assert.Equal(t, recs, units)

		h.queueSessions([]*models.LLMChatRecord{sessionRecord("late")})
		assert.Zero(t, h.sessions.pending.Len(), "nothing is kept that nobody writes")
	})
}

// While session rows cannot be written, the records still are.
func TestSessions_BlockedRowsDoNotDelayRecords_Postgres(t *testing.T) {
	db := postgresSchemaDB(t)
	require.NoError(t, db.AutoMigrate(&models.WorkUnit{}))
	h := edgeBatchHandler(t, db)
	blocker := db.Begin()
	require.NoError(t, blocker.Error)
	unblock := sync.OnceFunc(func() { blocker.Rollback() })
	t.Cleanup(unblock)
	require.NoError(t, blocker.Exec("LOCK TABLE work_units IN ACCESS EXCLUSIVE MODE").Error)

	h.RecordChatRecord(context.Background(), sessionRecord("a"))
	waitForBlockedWrite(t, db)
	h.RecordChatRecord(context.Background(), sessionRecord("b"))
	require.Eventually(t, func() bool {
		var n int64
		return db.Model(&models.LLMChatRecord{}).Count(&n).Error == nil && n == 2
	}, 10*time.Second, 10*time.Millisecond)

	unblock()
	h.Stop()
	assert.EqualValues(t, 2, countSessions(t, db))
}

// An edge's batch is committed while its sessions' rows are blocked, and they
// are written once they are free. Another batch of the edge is not held up
// either.
func TestSessions_BlockedRowsDoNotDelayEdgeBatches_Postgres(t *testing.T) {
	db := postgresSchemaDB(t)
	require.NoError(t, db.AutoMigrate(&models.WorkUnit{}))
	h := edgeBatchHandler(t, db)
	unblock := lockSessions(t, db)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for i, key := range []string{"k1", "k2"} {
		b := testEdgeBatch(key)
		b.ChatRecords[0].SessionID = key
		stored, err := h.RecordEdgeBatch(ctx, b)
		require.NoError(t, err)
		require.True(t, stored)
		var n int64
		require.NoError(t, db.Model(&models.LLMChatRecord{}).Count(&n).Error)
		assert.EqualValues(t, i+1, n)
		if i == 0 {
			waitForBlockedWrite(t, db)
		}
	}

	unblock()
	h.Stop()
	assert.EqualValues(t, 2, countSessions(t, db))
}

// lostSessions is the count of sessions reported as not recorded.
func lostSessions(t *testing.T) int {
	t.Helper()
	m := regexp.MustCompile(`(?m)^aistudio_agent_sessions_not_recorded_total\S* (\d+)$`).FindStringSubmatch(scrapeMetrics(t))
	if m == nil {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	require.NoError(t, err)
	return n
}

// waitForBlockedWrite returns when the session writer waits for a lock on
// work_units.
func waitForBlockedWrite(t *testing.T, db *gorm.DB) {
	t.Helper()
	require.Eventually(t, func() bool {
		var waiting int64
		return db.Raw("SELECT COUNT(*) FROM pg_locks WHERE relation = 'work_units'::regclass AND NOT granted").Scan(&waiting).Error == nil && waiting > 0
	}, 10*time.Second, 10*time.Millisecond)
}

// stopWithin has a test's handler give up sessions after flush, and Stop after
// wait.
func stopWithin(t *testing.T, h *DatabaseHandler, flush, wait time.Duration) {
	h.sessions.flushTime = flush
	was := stopWait
	stopWait = wait
	t.Cleanup(func() { stopWait = was })
}

// lockSessions keeps every other connection from writing sessions until
// unlock is called.
func lockSessions(t *testing.T, db *gorm.DB) (unlock func()) {
	t.Helper()
	blocker := db.Begin() // on SQLite, that alone takes the lock
	require.NoError(t, blocker.Error)
	unlock = sync.OnceFunc(func() { blocker.Rollback() })
	t.Cleanup(unlock)
	if db.Dialector.Name() == "postgres" {
		require.NoError(t, blocker.Exec("LOCK TABLE work_units IN ACCESS EXCLUSIVE MODE").Error)
	}
	return unlock
}

// Stop ends a write that waits for the database, so the last write has its
// time: it stores every session when the database is back in that time.
func TestSessions_StopDuringBlockedWrite_Postgres(t *testing.T) {
	metrics.Init()
	forEachSessionDB(t, func(t *testing.T, db *gorm.DB) {
		h := edgeBatchHandler(t, db)
		stopWithin(t, h, time.Minute, 2*time.Minute)
		before := lostSessions(t)
		unlock := lockSessions(t, db)
		h.queueSessions([]*models.LLMChatRecord{sessionRecord("a")})
		waitForWriter(t, h)
		h.queueSessions([]*models.LLMChatRecord{sessionRecord("b"), sessionRecord("c")})
		stopped := make(chan struct{})
		go func() { h.Stop(); close(stopped) }()
		<-h.ctx.Done()
		unlock()
		<-stopped
		assert.EqualValues(t, 3, countSessions(t, db))
		assert.Zero(t, lostSessions(t)-before)
	})
}

// While the database hangs, Stop returns in its time, the sessions are counted
// as lost, and none is written afterwards.
func TestSessions_StopWhileTheDatabaseHangs_Postgres(t *testing.T) {
	metrics.Init()
	forEachSessionDB(t, func(t *testing.T, db *gorm.DB) {
		h := edgeBatchHandler(t, db)
		stopWithin(t, h, 100*time.Millisecond, time.Minute)
		before := lostSessions(t)
		unlock := lockSessions(t, db)
		h.queueSessions([]*models.LLMChatRecord{sessionRecord("a")})
		waitForWriter(t, h)
		h.queueSessions([]*models.LLMChatRecord{sessionRecord("b"), sessionRecord("c")})
		start := time.Now()
		h.Stop()
		assert.Less(t, time.Since(start), 5*time.Second, "SQLite's busy timeout is ten here")
		assert.Equal(t, 3, lostSessions(t)-before)

		unlock()
		sqlDB, err := db.DB()
		require.NoError(t, err)
		require.Eventually(t, func() bool { return sqlDB.Stats().InUse == 0 }, 20*time.Second, 10*time.Millisecond, "the write returns")
		assert.Zero(t, countSessions(t, db))
		h.queueSessions([]*models.LLMChatRecord{sessionRecord("late")})
		assert.Zero(t, h.sessions.pending.Len())
		assert.Equal(t, 4, lostSessions(t)-before)
	})
}

// waitForWriter returns when the session writer has taken the queue.
func waitForWriter(t *testing.T, h *DatabaseHandler) {
	t.Helper()
	require.Eventually(t, func() bool {
		h.sessions.mu.Lock()
		defer h.sessions.mu.Unlock()
		return h.sessions.writing.Len() > 0
	}, 20*time.Second, time.Millisecond)
}

// sessionWrites counts the transactions that write sessions.
func sessionWrites(t *testing.T, db *gorm.DB) func() int {
	t.Helper()
	txs := map[gorm.ConnPool]bool{}
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("count_writes", func(tx *gorm.DB) {
		if tx.Statement.Table == "work_units" {
			txs[tx.Statement.ConnPool] = true
		}
	}))
	return func() int {
		n := len(txs)
		clear(txs)
		return n
	}
}

// storedSessionIDs are the ids of the sessions that are stored.
func storedSessionIDs(t *testing.T, db *gorm.DB) (ids []string) {
	t.Helper()
	require.NoError(t, db.Model(&models.WorkUnit{}).Order("external_key").Pluck("external_key", &ids).Error)
	return ids
}

// queued returns a handler without workers, with these sessions queued.
func queued(db *gorm.DB, ids ...string) *DatabaseHandler {
	h := &DatabaseHandler{db: db, ctx: context.Background()}
	for _, id := range ids {
		h.queueSessions([]*models.LLMChatRecord{sessionRecord(id)})
	}
	return h
}

func numbered(n int) (ids []string) {
	for i := range n {
		ids = append(ids, fmt.Sprintf("s%05d", i))
	}
	return ids
}

// A session the database refuses does not take the others with it.
func TestSessions_RefusedAlone_Postgres(t *testing.T) {
	metrics.Init()
	forEachSessionDB(t, func(t *testing.T, db *gorm.DB) {
		// Two sessions "bad…" cannot both be stored: one is refused.
		require.NoError(t, db.Exec("CREATE UNIQUE INDEX one_bad ON work_units (binding_source) WHERE external_key LIKE 'bad%'").Error)
		before := lostSessions(t)
		h := queued(db, "a", "bad1", "bad2", "c")
		left, err := h.writeQueued(context.Background())
		require.NoError(t, err)
		assert.Zero(t, left)
		assert.Equal(t, []string{"a", "bad1", "c"}, storedSessionIDs(t, db))
		assert.Equal(t, 1, lostSessions(t)-before)

		// One in a full transaction is found by halving.
		ids := numbered(sessionWriteSize - 1)
		ids = append(ids, "bad3")
		h, writes := queued(db, ids...), sessionWrites(t, db)
		left, err = h.writeQueued(context.Background())
		require.NoError(t, err)
		assert.Zero(t, left)
		assert.LessOrEqual(t, writes(), 20)
		assert.EqualValues(t, 3+sessionWriteSize-1, countSessions(t, db))
		assert.Equal(t, 2, lostSessions(t)-before)
	})
}

// An error that every session would meet costs one write a pass, and no
// session.
func TestSessions_ErrorOfTheSchema_Postgres(t *testing.T) {
	metrics.Init()
	forEachSessionDB(t, func(t *testing.T, db *gorm.DB) {
		before := lostSessions(t)
		h, writes := queued(db, numbered(2*sessionWriteSize)...), sessionWrites(t, db)
		require.NoError(t, db.Migrator().RenameTable("work_units", "elsewhere"))
		for range 2 {
			left, err := h.writeQueued(context.Background())
			require.Error(t, err)
			assert.Equal(t, 2*sessionWriteSize, left)
			assert.Equal(t, 1, writes())
		}
		require.NoError(t, db.Migrator().RenameTable("elsewhere", "work_units"))
		left, err := h.writeQueued(context.Background())
		require.NoError(t, err)
		assert.Zero(t, left)
		assert.EqualValues(t, 2*sessionWriteSize, countSessions(t, db))
		assert.Zero(t, lostSessions(t)-before)
	})
}

// slowSessions has Postgres cancel every write of a session "slow…".
func slowSessions(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, sql := range []string{
		`CREATE FUNCTION wu_slow() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
			IF NEW.external_key LIKE 'slow%' THEN RAISE EXCEPTION 'canceling statement due to statement timeout' USING ERRCODE = '57014'; END IF;
			RETURN NEW; END $$`,
		`CREATE TRIGGER wu_slow BEFORE INSERT ON work_units FOR EACH ROW EXECUTE FUNCTION wu_slow()`,
	} {
		require.NoError(t, db.Exec(sql).Error)
	}
}

// A write that takes too long is halved too. When one session does, it is lost
// and the rest waits for the next pass.
func TestSessions_StatementTimeout_Postgres(t *testing.T) {
	metrics.Init()
	db := postgresSchemaDB(t)
	require.NoError(t, db.AutoMigrate(&models.WorkUnit{}))
	slowSessions(t, db)
	before := lostSessions(t)
	h, writes := queued(db, "a", "slow1", "slow2", "z"), sessionWrites(t, db)
	left, err := h.writeQueued(context.Background())
	require.Error(t, err)
	assert.Equal(t, 2, left)
	assert.Equal(t, 4, writes(), "four, two, a, slow1")
	assert.Equal(t, 1, lostSessions(t)-before)
	left, err = h.writeQueued(context.Background())
	require.Error(t, err)
	assert.Equal(t, 1, left)
	left, err = h.writeQueued(context.Background())
	require.NoError(t, err)
	assert.Zero(t, left)
	assert.Equal(t, []string{"a", "z"}, storedSessionIDs(t, db))
	assert.Equal(t, 2, lostSessions(t)-before)
}

// With a database too slow for any write, a pass ends after a few timeouts. The
// next one goes on with smaller writes, so that one slow session is found.
func TestSessions_TimeoutsAPass_Postgres(t *testing.T) {
	metrics.Init()
	db := postgresSchemaDB(t)
	require.NoError(t, db.AutoMigrate(&models.WorkUnit{}))
	slowSessions(t, db)
	before := lostSessions(t)
	var slow, rest []string
	for _, id := range numbered(sessionWriteSize) {
		slow, rest = append(slow, "slow-"+id), append(rest, "t-"+id)
	}
	h, writes := queued(db, slow...), sessionWrites(t, db)
	// The writes are of 500, 250, 125; 63, 32, 16; 8, 4, 2; 1 sessions.
	for _, want := range []struct{ writes, left int }{{3, 500}, {3, 500}, {3, 500}, {1, 499}} {
		left, err := h.writeQueued(context.Background())
		require.Error(t, err)
		assert.Equal(t, want.writes, writes())
		assert.Equal(t, want.left, left)
	}
	assert.Equal(t, 1, lostSessions(t)-before)
	assert.Zero(t, h.sessions.size, "full size again")

	// One slow session, written before the others.
	h = queued(db, append(rest, "slow")...)
	for passes, left := 0, 1; left > 0; passes++ {
		require.Less(t, passes, 5)
		left, _ = h.writeQueued(context.Background())
	}
	assert.Equal(t, 2, lostSessions(t)-before)
	assert.Equal(t, rest, storedSessionIDs(t, db))
}

// Sessions queued during the last write, by an edge's batch for example, are
// written as well while there is time.
func TestSessions_QueuedDuringTheLastWrite_Postgres(t *testing.T) {
	metrics.Init()
	forEachSessionDB(t, func(t *testing.T, db *gorm.DB) {
		h := edgeBatchHandler(t, db)
		before := lostSessions(t)
		late := sync.OnceFunc(func() { h.queueSessions([]*models.LLMChatRecord{sessionRecord("b")}) })
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register("late", func(tx *gorm.DB) {
			if tx.Statement.Table == "work_units" && h.ctx.Err() != nil {
				late()
			}
		}))
		h.queueSessions([]*models.LLMChatRecord{sessionRecord("a")})
		h.Stop()
		assert.Equal(t, []string{"a", "b"}, storedSessionIDs(t, db))
		assert.Zero(t, lostSessions(t)-before)
	})
}

// A write that the handler's end interrupts is no failure to warn about.
func TestSessions_NoWarningWhenStopped_Postgres(t *testing.T) {
	var logged syncBuilder
	was := logger.Log.Logger()
	logger.Use(zerolog.New(&logged))
	t.Cleanup(func() { logger.Use(was) })
	forEachSessionDB(t, func(t *testing.T, db *gorm.DB) {
		h := edgeBatchHandler(t, db)
		stopWithin(t, h, time.Minute, 2*time.Minute)
		unlock := lockSessions(t, db)
		h.queueSessions([]*models.LLMChatRecord{sessionRecord("a")})
		waitForWriter(t, h)
		stopped := make(chan struct{})
		go func() { h.Stop(); close(stopped) }()
		<-h.ctx.Done()
		unlock()
		<-stopped
		assert.EqualValues(t, 1, countSessions(t, db))
	})
	assert.NotContains(t, logged.String(), "trying again")
}

type syncBuilder struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuilder) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuilder) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// However many sessions are refused, a pass ends after some failed writes and
// the next goes on.
func TestSessions_ManyRefused_Postgres(t *testing.T) {
	metrics.Init()
	forEachSessionDB(t, func(t *testing.T, db *gorm.DB) {
		require.NoError(t, db.Exec("CREATE UNIQUE INDEX one_bad ON work_units (binding_source) WHERE external_key LIKE 'bad%'").Error)
		before := lostSessions(t)
		ids := []string{"good"}
		for i := range 100 {
			ids = append(ids, fmt.Sprintf("bad%03d", i))
		}
		h, writes := queued(db, ids...), sessionWrites(t, db)
		passes := 0
		for left := 1; left > 0; passes++ {
			require.Less(t, passes, 20)
			left, _ = h.writeQueued(context.Background())
			assert.Less(t, writes(), 2*maxFailedSessionWrites)
		}
		assert.Greater(t, passes, 1)
		assert.Equal(t, []string{"bad000", "good"}, storedSessionIDs(t, db))
		assert.Equal(t, 99, lostSessions(t)-before)
	})
}

// A panic of the writer costs the sessions it was writing, which are counted,
// and not those queued since.
func TestSessions_WriterPanics_Postgres(t *testing.T) {
	metrics.Init()
	forEachSessionDB(t, func(t *testing.T, db *gorm.DB) {
		h := edgeBatchHandler(t, db)
		before := lostSessions(t)
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register("panic", func(tx *gorm.DB) {
			if u, ok := tx.Statement.Dest.([]*models.WorkUnit); ok && u[0].ExternalKey == "a" {
				h.queueSessions([]*models.LLMChatRecord{sessionRecord("b")})
				panic("test")
			}
		}))
		h.queueSessions([]*models.LLMChatRecord{sessionRecord("a")})
		require.Eventually(t, func() bool { return countSessions(t, db) == 1 }, 20*time.Second, 10*time.Millisecond)
		h.Stop()
		assert.Equal(t, []string{"b"}, storedSessionIDs(t, db))
		assert.Equal(t, 1, lostSessions(t)-before)
	})
}

func TestQueueSessions_Bounded(t *testing.T) {
	metrics.Init()
	var logged strings.Builder
	was := logger.Log.Logger()
	logger.Use(zerolog.New(&logged))
	t.Cleanup(func() { logger.Use(was) })
	one := func(id string) []*models.LLMChatRecord { return []*models.LLMChatRecord{sessionRecord(id)} }
	before := lostSessions(t)
	h := queued(nil, numbered(maxPendingSessions)...)
	h.queueSessions(one("new"))
	h.queueSessions(one("newer"))
	h.queueSessions(one("s00000")) // a session already waiting
	assert.Equal(t, maxPendingSessions, h.sessions.pending.Len())
	assert.Equal(t, 2, lostSessions(t)-before)
	assert.Equal(t, 1, strings.Count(logged.String(), "too many wait"), "one warning, not one a record")

	// The limit includes the sessions being written: they may come back. A
	// call of one of them is no new session.
	writing := h.sessions.take()
	h.queueSessions(one("new"))
	h.queueSessions(one("s00001"))
	assert.Equal(t, 1, h.sessions.pending.Len())
	h.sessions.putBack(writing, errors.New("test"))
	assert.Equal(t, maxPendingSessions, h.sessions.pending.Len())
	assert.Equal(t, 3, lostSessions(t)-before)

	// Those that were stored make room, and the next time is logged again.
	h.sessions.take()
	h.sessions.putBack(&models.SessionBatch{}, nil)
	h.queueSessions(one("new"))
	assert.Equal(t, 1, h.sessions.pending.Len())
	assert.False(t, h.sessions.refusing)
}

// Sessions queued during a write that failed are kept next to those that came
// back.
func TestSessionQueue_PutBackKeepsBoth(t *testing.T) {
	h := &DatabaseHandler{ctx: context.Background()}
	h.queueSessions([]*models.LLMChatRecord{sessionRecord("a")})
	writing := h.sessions.take()
	h.queueSessions([]*models.LLMChatRecord{sessionRecord("b")})
	h.sessions.putBack(writing, nil)
	for _, id := range []string{"a", "b"} {
		assert.True(t, h.sessions.pending.Has(models.SessionKey{AppID: 1, SessionID: id}), id)
	}
	assert.Equal(t, 2, h.sessions.pending.Len())
}

// After a passing error every session not yet written is tried again, not only
// those of the transaction that failed.
func TestWriteSessions_ReturnsAllThatIsLeft_Postgres(t *testing.T) {
	db := postgresSchemaDB(t)
	sessionsFailFirst(t, db, 1)
	const n = 2*sessionWriteSize + 1
	h := queued(db, numbered(n)...)
	left, err := h.writeQueued(context.Background())
	require.Error(t, err)
	assert.Equal(t, n, left)
	left, err = h.writeQueued(context.Background())
	require.NoError(t, err)
	assert.Zero(t, left)
	assert.EqualValues(t, n, countSessions(t, db))
}

func TestSessionMayBeWhy(t *testing.T) {
	for code, want := range map[string]bool{
		"40P01": false, "40001": false, "55P03": false, "53300": false, "57P01": false,
		"42P01": false, "42703": false, "42501": false, "25006": false, "": false,
		"23505": true, "22021": true, "54000": true, "57014": true,
	} {
		assert.Equal(t, want, sessionMayBeWhy(fmt.Errorf("write: %w", &pgconn.PgError{Code: code})), code)
	}
	for msg, want := range map[string]bool{
		"database is locked": false, "no such table: work_units": false, "table work_units has no column named x": false,
		"attempt to write a readonly database": false, "database or disk is full": false, "disk I/O error": false,
		"UNIQUE constraint failed: work_units.app_id": true, "something else": true,
	} {
		assert.Equal(t, want, sessionMayBeWhy(errors.New(msg)), msg)
	}
}
