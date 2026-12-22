package analytics

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
	// The session writer is now waiting for the lock.
	require.Eventually(t, func() bool {
		var waiting int64
		return db.Raw("SELECT COUNT(*) FROM pg_locks WHERE relation = 'work_units'::regclass AND NOT granted").Scan(&waiting).Error == nil && waiting > 0
	}, 10*time.Second, 10*time.Millisecond)
	h.RecordChatRecord(context.Background(), sessionRecord("b"))
	require.Eventually(t, func() bool {
		var n int64
		return db.Model(&models.LLMChatRecord{}).Count(&n).Error == nil && n == 2
	}, 10*time.Second, 10*time.Millisecond)

	unblock()
	h.Stop()
	assert.EqualValues(t, 2, countSessions(t, db))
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
}
