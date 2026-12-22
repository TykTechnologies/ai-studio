package analytics

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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

// Stop ends a write that waits for the database, so the last write has its
// time: it stores every session if the database is back by then, and counts
// them as lost if not.
func TestSessions_StopDuringBlockedWrite_Postgres(t *testing.T) {
	metrics.Init()
	for _, back := range []bool{true, false} {
		t.Run(fmt.Sprintf("database back %v", back), func(t *testing.T) {
			db := postgresSchemaDB(t)
			require.NoError(t, db.AutoMigrate(&models.WorkUnit{}))
			h := edgeBatchHandler(t, db)
			blocker := db.Begin()
			require.NoError(t, blocker.Error)
			unblock := sync.OnceFunc(func() { blocker.Rollback() })
			t.Cleanup(unblock)
			require.NoError(t, blocker.Exec("LOCK TABLE work_units IN ACCESS EXCLUSIVE MODE").Error)

			h.queueSessions([]*models.LLMChatRecord{sessionRecord("a")})
			waitForBlockedWrite(t, db)
			h.queueSessions([]*models.LLMChatRecord{sessionRecord("b"), sessionRecord("c")})
			before := lostSessions(t)
			if back {
				time.AfterFunc(time.Second, unblock)
			}
			h.Stop()

			select {
			case <-h.workerDone:
			default:
				t.Fatal("Stop gave up waiting for the session writer")
			}
			unblock()
			wantStored, wantLost := 0, 3
			if back {
				wantStored, wantLost = 3, 0
			}
			assert.EqualValues(t, wantStored, countSessions(t, db))
			assert.EqualValues(t, wantLost, lostSessions(t)-before)
		})
	}
}

// A session the database refuses does not take the others with it.
func TestSessions_RefusedAlone_Postgres(t *testing.T) {
	forEachSessionDB(t, func(t *testing.T, db *gorm.DB) {
		h := edgeBatchHandler(t, db)
		require.NoError(t, db.Migrator().DropTable(&models.WorkUnit{}))
		require.NoError(t, db.AutoMigrate(&models.WorkUnit{}))
		require.NoError(t, db.Exec("CREATE UNIQUE INDEX one_bad ON work_units (binding_source) WHERE external_key LIKE 'bad%'").Error)
		var b models.SessionBatch
		b.Add(sessionRecord("a"), sessionRecord("bad1"), sessionRecord("bad2"), sessionRecord("c"))
		left, err := h.writeSessions(context.Background(), &b)
		require.NoError(t, err)
		assert.Zero(t, left.Len())
		assert.EqualValues(t, 3, countSessions(t, db))
	})
}

func TestQueueSessions_Bounded(t *testing.T) {
	h := &DatabaseHandler{ctx: context.Background()}
	recs := make([]*models.LLMChatRecord, 0, maxPendingSessions+1)
	for i := range maxPendingSessions + 1 {
		recs = append(recs, sessionRecord(fmt.Sprint(i)))
	}
	h.queueSessions(recs)
	h.queueSessions(recs[:1]) // a session already waiting still counts
	assert.Equal(t, maxPendingSessions, h.sessions.pending.Len())

	// The limit includes the sessions being written: they may come back.
	writing := h.sessions.take(false)
	h.queueSessions([]*models.LLMChatRecord{sessionRecord("new")})
	h.sessions.putBack(writing)
	assert.Equal(t, maxPendingSessions, h.sessions.pending.Len())

	// Those that were stored make room.
	h.sessions.take(false)
	h.sessions.putBack(&models.SessionBatch{})
	h.queueSessions([]*models.LLMChatRecord{sessionRecord("new")})
	assert.Equal(t, 1, h.sessions.pending.Len())
}

// Sessions queued during a write that failed are kept next to those that came
// back.
func TestSessionQueue_PutBackKeepsBoth(t *testing.T) {
	h := &DatabaseHandler{ctx: context.Background()}
	h.queueSessions([]*models.LLMChatRecord{sessionRecord("a")})
	writing := h.sessions.take(false)
	h.queueSessions([]*models.LLMChatRecord{sessionRecord("b")})
	h.sessions.putBack(writing)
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
	h := &DatabaseHandler{db: db, ctx: context.Background()}
	var b models.SessionBatch
	const n = 2*sessionWriteSize + 1
	for i := range n {
		b.Add(sessionRecord(fmt.Sprint(i)))
	}
	left, err := h.writeSessions(context.Background(), &b)
	require.Error(t, err)
	assert.Equal(t, n, left.Len())
	left, err = h.writeSessions(context.Background(), left)
	require.NoError(t, err)
	assert.Zero(t, left.Len())
	assert.EqualValues(t, n, countSessions(t, db))
}

func TestPassingError(t *testing.T) {
	for code, want := range map[string]bool{
		"40P01": true, "40001": true, "55P03": true, "53300": true, "57P01": true,
		"57014": false, // the statement took too long, and will again
		"23505": false, "42P01": false, "": false,
	} {
		assert.Equal(t, want, passingError(fmt.Errorf("write: %w", &pgconn.PgError{Code: code})), code)
	}
	assert.True(t, passingError(errors.New("database is locked")))
	assert.False(t, passingError(errors.New("no such table: work_units")))
}
