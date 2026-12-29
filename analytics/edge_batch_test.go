package analytics

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func edgeBatchSQLite(t *testing.T) *gorm.DB {
	t.Helper()
	// A file, not ":memory:": an in-memory database belongs to one
	// connection, and a cancelled transaction discards its connection.
	// _txlock=immediate as the microgateway's own SQLite DSN has: writers
	// queue for the lock instead of failing when they upgrade a read.
	path := filepath.Join(t.TempDir(), "hub.db")
	db, err := gorm.Open(sqlite.Open(path+"?_busy_timeout=10000&_journal_mode=WAL&_txlock=immediate"), &gorm.Config{})
	require.NoError(t, err)
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			sqlDB.Close()
		}
	})
	return db
}

func edgeBatchHandler(t *testing.T, db *gorm.DB, opts ...Option) *DatabaseHandler {
	t.Helper()
	require.NoError(t, db.AutoMigrate(&models.LLMChatRecord{}, &models.ProxyLog{}, &models.ComplianceEvent{},
		&models.ToolCallRecord{}, &models.EdgeAnalyticsBatch{}))
	h := NewDatabaseHandler(context.Background(), db, opts...)
	t.Cleanup(h.Stop)
	return h
}

func testEdgeBatch(key string) *EdgeBatch {
	now := time.Now().UTC().Truncate(time.Second)
	return &EdgeBatch{
		Key:    key,
		EdgeID: "edge-1",
		ProxyLogs: []*models.ProxyLog{
			{AppID: 1, LLMID: 1, Vendor: "openai", ModelName: "gpt-4o", ResponseCode: 200, TimeStamp: now},
			{AppID: 1, LLMID: 1, Vendor: "openai", ModelName: "gpt-4o", ResponseCode: 403, TimeStamp: now},
		},
		ChatRecords: []*models.LLMChatRecord{
			{AppID: 1, LLMID: 1, Vendor: "openai", Name: "gpt-4o", TotalTokens: 30, Cost: 1500, Currency: "USD", TimeStamp: now},
		},
		ComplianceEvents: []*models.ComplianceEvent{
			{AppID: 1, FilterName: "pii", EventType: "block", Severity: "high", Metadata: `{"owner_visible":true}`, TimeStamp: now},
		},
		ToolCalls: []*models.ToolCallRecord{
			{ToolID: 3, Name: "getWeather", ExecTime: 12, TimeStamp: now},
		},
	}
}

type edgeBatchCounts struct {
	logs, records, events, calls, batches int64
	cost                                  float64
}

func countEdgeBatchRows(t *testing.T, db *gorm.DB) edgeBatchCounts {
	t.Helper()
	var c edgeBatchCounts
	require.NoError(t, db.Model(&models.ProxyLog{}).Count(&c.logs).Error)
	require.NoError(t, db.Model(&models.LLMChatRecord{}).Count(&c.records).Error)
	require.NoError(t, db.Model(&models.ComplianceEvent{}).Count(&c.events).Error)
	require.NoError(t, db.Model(&models.ToolCallRecord{}).Count(&c.calls).Error)
	require.NoError(t, db.Model(&models.EdgeAnalyticsBatch{}).Count(&c.batches).Error)
	require.NoError(t, db.Model(&models.LLMChatRecord{}).Select("COALESCE(SUM(cost), 0)").Scan(&c.cost).Error)
	return c
}

var oneEdgeBatch = edgeBatchCounts{logs: 2, records: 1, events: 1, calls: 1, batches: 1, cost: 1500}

// A batch is stored when RecordEdgeBatch returns, with its key; the same
// batch again stores nothing.
func testEdgeBatchStoredOnce(t *testing.T, db *gorm.DB) {
	h := edgeBatchHandler(t, db)
	ctx := context.Background()

	stored, err := h.RecordEdgeBatch(ctx, testEdgeBatch("k1"))
	require.NoError(t, err)
	require.True(t, stored)
	// No waiting for a background writer: it is committed.
	assert.Equal(t, oneEdgeBatch, countEdgeBatchRows(t, db))

	var event models.ComplianceEvent
	require.NoError(t, db.First(&event).Error)
	assert.True(t, event.OwnerVisible, "owner-visible events are marked as RecordComplianceEvents marks them")

	// The edge sends it again (fresh structs, as a second control plane
	// would build them from the same pulse).
	stored, err = h.RecordEdgeBatch(ctx, testEdgeBatch("k1"))
	require.NoError(t, err)
	assert.False(t, stored, "a repeated batch is reported as not stored")
	assert.Equal(t, oneEdgeBatch, countEdgeBatchRows(t, db), "and nothing of it is written")

	// Another batch is stored.
	stored, err = h.RecordEdgeBatch(ctx, testEdgeBatch("k2"))
	require.NoError(t, err)
	require.True(t, stored)
	c := countEdgeBatchRows(t, db)
	assert.EqualValues(t, 2, c.batches)
	assert.EqualValues(t, 2, c.records)
	assert.EqualValues(t, 3000, c.cost)
}

func TestRecordEdgeBatch_StoredOnce(t *testing.T) { testEdgeBatchStoredOnce(t, edgeBatchSQLite(t)) }
func TestRecordEdgeBatch_StoredOnce_Postgres(t *testing.T) {
	testEdgeBatchStoredOnce(t, postgresSchemaDB(t))
}

// A batch whose transaction fails part-way (here the request is cancelled
// after the proxy logs were written, as when the control plane is shutting
// down) leaves nothing behind, its key included, so the edge's next attempt
// stores it whole.
func testEdgeBatchFailureStoresNothing(t *testing.T, db *gorm.DB) {
	h := edgeBatchHandler(t, db)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, db.Callback().Create().After("gorm:create").Register("test:cancel_after_proxy_logs", func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "proxy_logs" {
			cancel()
		}
	}))
	stored, err := h.RecordEdgeBatch(ctx, testEdgeBatch("k1"))
	require.NoError(t, db.Callback().Create().Remove("test:cancel_after_proxy_logs"))
	require.Error(t, err)
	assert.False(t, stored)
	assert.NotErrorIs(t, err, ErrEdgeBatchUnsupported)

	c := countEdgeBatchRows(t, db)
	assert.Zero(t, c.batches, "the key of a batch that was not stored is not recorded")
	assert.Zero(t, c.logs, "the records written before the failure are rolled back")
	assert.Zero(t, c.records)

	stored, err = h.RecordEdgeBatch(context.Background(), testEdgeBatch("k1"))
	require.NoError(t, err)
	require.True(t, stored, "the retry stores it")
	assert.Equal(t, oneEdgeBatch, countEdgeBatchRows(t, db))
}

func TestRecordEdgeBatch_FailureStoresNothing(t *testing.T) {
	testEdgeBatchFailureStoresNothing(t, edgeBatchSQLite(t))
}
func TestRecordEdgeBatch_FailureStoresNothing_Postgres(t *testing.T) {
	testEdgeBatchFailureStoresNothing(t, postgresSchemaDB(t))
}

// A failing key insert (the table is missing: a hub whose schema is behind)
// fails the batch; nothing is written without the key.
func TestRecordEdgeBatch_NoKeyTableStoresNothing(t *testing.T) {
	db := edgeBatchSQLite(t)
	h := edgeBatchHandler(t, db)
	require.NoError(t, db.Migrator().DropTable(&models.EdgeAnalyticsBatch{}))

	stored, err := h.RecordEdgeBatch(context.Background(), testEdgeBatch("k1"))
	require.Error(t, err)
	assert.False(t, stored)
	var n int64
	require.NoError(t, db.Model(&models.ProxyLog{}).Count(&n).Error)
	assert.Zero(t, n)
}

// One row the database refuses (an edge value over a column's size, which
// Postgres enforces) is left out; the rest of the batch and its key are
// stored, so the edge does not send the same batch for a day.
func TestRecordEdgeBatch_RefusedRowIsLeftOut_Postgres(t *testing.T) {
	db := postgresSchemaDB(t)
	h := edgeBatchHandler(t, db)
	b := testEdgeBatch("k1")
	b.ProxyLogs[1].RequestID = strings.Repeat("x", 200) // the column is 64 wide

	stored, err := h.RecordEdgeBatch(context.Background(), b)
	require.NoError(t, err)
	require.True(t, stored)
	c := countEdgeBatchRows(t, db)
	assert.EqualValues(t, 1, c.logs, "the refused row is left out, the other is written")
	assert.EqualValues(t, 1, c.records)
	assert.EqualValues(t, 1, c.batches)

	stored, err = h.RecordEdgeBatch(context.Background(), testEdgeBatch("k1"))
	require.NoError(t, err)
	assert.False(t, stored)
}

// An error that is not about a row fails the whole batch, at each of its
// tables: nothing is stored, the edge is told so, and what it sends again is
// stored whole, once.
func TestRecordEdgeBatch_DatabaseErrors_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		h := edgeBatchHandler(t, db)
		faults := map[string]error{"disk": sqlite3.Error{Code: sqlite3.ErrIoErr}, "full": sqlite3.Error{Code: sqlite3.ErrFull}, "locked": sqlite3.Error{Code: sqlite3.ErrBusy}}
		if e == pgtest.Postgres {
			faults = map[string]error{"full": &pgconn.PgError{Code: "53100"}, "lock timeout": &pgconn.PgError{Code: "55P03"}, "deadlock": &pgconn.PgError{Code: "40P01"}}
		}
		n := 0
		want := edgeBatchCounts{}
		for _, table := range []string{"proxy_logs", "llm_chat_records", "compliance_events", "tool_call_records"} {
			for name, fault := range faults {
				require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:fail", func(tx *gorm.DB) {
					if tx.Statement.Table == table {
						tx.AddError(fault)
					}
				}))
				n++
				key := fmt.Sprint("k", n)
				stored, err := h.RecordEdgeBatch(t.Context(), testEdgeBatch(key))
				require.NoError(t, db.Callback().Create().Remove("test:fail"))
				assert.Error(t, err, "%s %s", table, name)
				assert.False(t, stored, "%s %s", table, name)
				require.Equal(t, want, countEdgeBatchRows(t, db), "%s %s", table, name)

				for _, again := range []bool{true, false} {
					stored, err = h.RecordEdgeBatch(t.Context(), testEdgeBatch(key))
					require.NoError(t, err)
					assert.Equal(t, again, stored)
				}
				want = edgeBatchCounts{want.logs + 2, want.records + 1, want.events + 1, want.calls + 1, want.batches + 1, want.cost + 1500}
				require.Equal(t, want, countEdgeBatchRows(t, db), "%s %s", table, name)
			}
		}
	})
}

// A row that fails each time is left out alone, also when the driver does not
// take it, or an index: it must not keep an edge from delivering the others.
func TestRecordEdgeBatch_RowsThatNeverFit_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		h := edgeBatchHandler(t, db)
		b := testEdgeBatch("k1")
		b.ProxyLogs[1].AppID = 1 << 63 // SQLite takes it, as a negative number
		if e == pgtest.SQLite {
			for _, table := range []string{"proxy_logs", "llm_chat_records"} {
				require.NoError(t, db.Exec("CREATE TRIGGER refuse_"+table+" BEFORE INSERT ON "+table+
					" WHEN NEW.app_id < 0 OR NEW.user_id < 0 BEGIN SELECT RAISE(ABORT, 'refused'); END").Error)
			}
		}
		tooMany := *b.ChatRecords[0]
		tooMany.UserID = 1 << 63
		b.ChatRecords = append(b.ChatRecords, &tooMany)
		want := edgeBatchCounts{logs: 1, records: 1, events: 1, calls: 1, batches: 1, cost: 1500}
		if e == pgtest.Postgres {
			long := make([]byte, 10_000)
			_, _ = rand.Read(long)
			b.ComplianceEvents = append(b.ComplianceEvents, &models.ComplianceEvent{AppID: 1, FilterName: hex.EncodeToString(long), TimeStamp: time.Now()})
		}
		stored, err := h.RecordEdgeBatch(t.Context(), b)
		require.NoError(t, err)
		require.True(t, stored)
		assert.Equal(t, want, countEdgeBatchRows(t, db))
	})
}

// The same batch arriving at two replicas at once (the edge gave up on the
// first and sent it to the second while the first was still writing) is
// stored by exactly one of them.
func testEdgeBatchConcurrentRepeat(t *testing.T, db *gorm.DB) {
	h := edgeBatchHandler(t, db)
	const senders = 8
	var wg sync.WaitGroup
	results := make([]bool, senders)
	errs := make([]error, senders)
	for i := 0; i < senders; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = h.RecordEdgeBatch(context.Background(), testEdgeBatch("same"))
		}(i)
	}
	wg.Wait()
	stored := 0
	for i := range results {
		require.NoError(t, errs[i])
		if results[i] {
			stored++
		}
	}
	assert.Equal(t, 1, stored, "exactly one of the concurrent attempts stored the batch")
	assert.Equal(t, oneEdgeBatch, countEdgeBatchRows(t, db))
}

func TestRecordEdgeBatch_ConcurrentRepeat(t *testing.T) {
	testEdgeBatchConcurrentRepeat(t, edgeBatchSQLite(t))
}
func TestRecordEdgeBatch_ConcurrentRepeat_Postgres(t *testing.T) {
	testEdgeBatchConcurrentRepeat(t, postgresSchemaDB(t))
}

func TestRecordEdgeBatch_NeedsAKeyAndARunningHandler(t *testing.T) {
	db := edgeBatchSQLite(t)
	h := edgeBatchHandler(t, db)
	_, err := h.RecordEdgeBatch(context.Background(), &EdgeBatch{})
	require.Error(t, err)

	h.Stop()
	_, err = h.RecordEdgeBatch(context.Background(), testEdgeBatch("k1"))
	require.Error(t, err, "a stopped handler stores nothing and says so, so the edge retries")
	assert.NotErrorIs(t, err, ErrEdgeBatchUnsupported)
}

// Batch records past their retention are pruned; recent ones stay.
func TestRecordEdgeBatch_PrunesOldKeys(t *testing.T) {
	db := edgeBatchSQLite(t)
	h := edgeBatchHandler(t, db)
	now := time.Now()
	require.NoError(t, db.Create(&[]models.EdgeAnalyticsBatch{
		{Key: "old", EdgeID: "e", AppliedAt: now.Add(-models.EdgeAnalyticsBatchRetention - time.Hour)},
		{Key: "recent", EdgeID: "e", AppliedAt: now.Add(-time.Hour)},
	}).Error)

	lastEdgeBatchPrune.Store(0)
	stored, err := h.RecordEdgeBatch(context.Background(), testEdgeBatch("new"))
	require.NoError(t, err)
	require.True(t, stored)

	var keys []string
	require.NoError(t, db.Model(&models.EdgeAnalyticsBatch{}).Order("key").Pluck("key", &keys).Error)
	assert.Equal(t, []string{"new", "recent"}, keys)

	// It does not prune again within the interval.
	require.NoError(t, db.Create(&models.EdgeAnalyticsBatch{Key: "old-2", EdgeID: "e", AppliedAt: now.Add(-100 * time.Hour)}).Error)
	_, err = h.RecordEdgeBatch(context.Background(), testEdgeBatch("newer"))
	require.NoError(t, err)
	var n int64
	require.NoError(t, db.Model(&models.EdgeAnalyticsBatch{}).Where("key = ?", "old-2").Count(&n).Error)
	assert.EqualValues(t, 1, n)
}

// edgeBatchSink records what a Tee hands its sinks.
type edgeBatchSink struct {
	teeRecorder
	smu    sync.Mutex
	events int
	calls  int
}

func (s *edgeBatchSink) RecordComplianceEvents(_ context.Context, es []*models.ComplianceEvent) {
	s.smu.Lock()
	s.events += len(es)
	s.smu.Unlock()
}
func (s *edgeBatchSink) RecordToolCall(context.Context, string, time.Time, int, uint) {
	s.smu.Lock()
	s.calls++
	s.smu.Unlock()
}

// Through a Tee the primary stores the batch once and the sinks get its
// records once: a repeated batch reaches neither.
func TestTee_RecordEdgeBatch(t *testing.T) {
	db := edgeBatchSQLite(t)
	h := edgeBatchHandler(t, db)
	sink := &edgeBatchSink{}
	tee := NewTee(h, sink)

	stored, err := tee.RecordEdgeBatch(context.Background(), testEdgeBatch("k1"))
	require.NoError(t, err)
	require.True(t, stored)
	stored, err = tee.RecordEdgeBatch(context.Background(), testEdgeBatch("k1"))
	require.NoError(t, err)
	require.False(t, stored)
	tee.Stop(5 * time.Second)

	chats, logs := sink.counts()
	assert.Equal(t, 1, chats)
	assert.Equal(t, 2, logs)
	sink.smu.Lock()
	assert.Equal(t, 1, sink.events)
	assert.Equal(t, 1, sink.calls)
	sink.smu.Unlock()
	assert.Equal(t, oneEdgeBatch, countEdgeBatchRows(t, db))

	// A primary that cannot store a batch once says so.
	plain := NewTee(&teeRecorder{})
	defer plain.Stop(time.Second)
	_, err = plain.RecordEdgeBatch(context.Background(), testEdgeBatch("k2"))
	assert.ErrorIs(t, err, ErrEdgeBatchUnsupported)
}

// The package function uses the handler for the context and reports a
// handler that cannot store a batch once.
func TestRecordEdgeBatch_HandlerForContext(t *testing.T) {
	db := edgeBatchSQLite(t)
	h := edgeBatchHandler(t, db)

	stored, err := RecordEdgeBatch(WithHandler(context.Background(), h), testEdgeBatch("k1"))
	require.NoError(t, err)
	assert.True(t, stored)

	_, err = RecordEdgeBatch(WithHandler(context.Background(), &teeRecorder{}), testEdgeBatch("k2"))
	assert.ErrorIs(t, err, ErrEdgeBatchUnsupported)
}

// The sessions of a batch's records are recorded once.
func testEdgeBatchRecordsSessions(t *testing.T, db *gorm.DB) {
	require.NoError(t, db.AutoMigrate(&models.WorkUnit{}))
	batch := func() *EdgeBatch {
		b := testEdgeBatch("k1")
		r := b.ChatRecords[0]
		r.SessionID, r.ParentSessionID, r.SessionBinding = "child", "root", models.WorkUnitInferred
		return b
	}
	for _, want := range []bool{true, false} {
		h := edgeBatchHandler(t, db)
		stored, err := h.RecordEdgeBatch(context.Background(), batch())
		require.NoError(t, err)
		require.Equal(t, want, stored)
		h.Stop() // writes the sessions
		var units []models.WorkUnit
		require.NoError(t, db.Order("external_key").Find(&units).Error)
		require.Len(t, units, 2)
		assert.Equal(t, "root", units[1].ExternalKey)
		require.NotNil(t, units[0].ParentID)
		assert.Equal(t, units[1].ID, *units[0].ParentID)
		assert.Equal(t, oneEdgeBatch, countEdgeBatchRows(t, db))
	}
}

func TestRecordEdgeBatch_Sessions(t *testing.T) {
	testEdgeBatchRecordsSessions(t, edgeBatchSQLite(t))
}
func TestRecordEdgeBatch_Sessions_Postgres(t *testing.T) {
	testEdgeBatchRecordsSessions(t, postgresSchemaDB(t))
}

// A call the database refused belongs to no session: it neither makes one nor
// extends one.
func TestRecordEdgeBatch_RefusedRecordHasNoSession_Postgres(t *testing.T) {
	db := postgresSchemaDB(t)
	require.NoError(t, db.AutoMigrate(&models.WorkUnit{}))
	h := edgeBatchHandler(t, db)
	b := testEdgeBatch("k1")
	at := b.ChatRecords[0].TimeStamp
	record := func(session string, at time.Time, turn string) *models.LLMChatRecord {
		r := *b.ChatRecords[0]
		r.SessionID, r.TimeStamp, r.TurnID = session, at, turn
		return &r
	}
	tooLong := strings.Repeat("x", 300) // the column is 255 wide
	b.ChatRecords = []*models.LLMChatRecord{record("kept", at, ""), record("kept", at.Add(time.Hour), tooLong), record("refused", at, tooLong)}
	stored, err := h.RecordEdgeBatch(context.Background(), b)
	require.NoError(t, err)
	require.True(t, stored)
	h.Stop() // writes the sessions
	var units []models.WorkUnit
	require.NoError(t, db.Find(&units).Error)
	require.Len(t, units, 1)
	assert.Equal(t, "kept", units[0].ExternalKey)
	require.NotNil(t, units[0].EndedAt)
	assert.WithinDuration(t, at, *units[0].EndedAt, time.Second)
}

// A session that cannot be recorded (here its table is missing) costs no
// spend: on Postgres a failed statement would otherwise abort the batch.
func testEdgeBatchSessionFailure(t *testing.T, db *gorm.DB) {
	h := edgeBatchHandler(t, db)
	b := testEdgeBatch("k1")
	b.ChatRecords[0].SessionID = "s"
	stored, err := h.RecordEdgeBatch(context.Background(), b)
	require.NoError(t, err)
	require.True(t, stored)
	assert.Equal(t, oneEdgeBatch, countEdgeBatchRows(t, db))
}

func TestRecordEdgeBatch_SessionFailureKeepsTheSpend(t *testing.T) {
	testEdgeBatchSessionFailure(t, edgeBatchSQLite(t))
}
func TestRecordEdgeBatch_SessionFailureKeepsTheSpend_Postgres(t *testing.T) {
	testEdgeBatchSessionFailure(t, postgresSchemaDB(t))
}

// sessionsFailFirst makes the first n writes of session rows fail with a
// deadlock. A sequence keeps its count through a rollback.
func sessionsFailFirst(t *testing.T, db *gorm.DB, n int) {
	t.Helper()
	require.NoError(t, db.AutoMigrate(&models.WorkUnit{}))
	for _, sql := range []string{
		`CREATE SEQUENCE wu_writes`,
		fmt.Sprintf(`CREATE FUNCTION wu_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
			IF nextval('wu_writes') <= %d THEN RAISE EXCEPTION 'deadlock detected' USING ERRCODE = '40P01'; END IF;
			RETURN NEW; END $$`, n),
		`CREATE TRIGGER wu_fail BEFORE INSERT ON work_units FOR EACH STATEMENT EXECUTE FUNCTION wu_fail()`,
	} {
		require.NoError(t, db.Exec(sql).Error)
	}
}

func countSessions(t *testing.T, db *gorm.DB) (n int64) {
	t.Helper()
	require.NoError(t, db.Model(&models.WorkUnit{}).Count(&n).Error)
	return n
}

// A deadlock costs neither the sessions nor the spend, in an edge's batch and
// in Studio's own records. A lasting failure is counted.
func TestRecordSessions_RetriesAPassingError_Postgres(t *testing.T) {
	metrics.Init()
	lost := func() string {
		return regexp.MustCompile(`(?m)^aistudio_agent_sessions_not_recorded_total\S* .*$`).FindString(scrapeMetrics(t))
	}
	batch := func() *EdgeBatch {
		b := testEdgeBatch("k1")
		b.ChatRecords[0].SessionID, b.ChatRecords[0].ParentSessionID = "child", "root"
		return b
	}
	t.Run("edge batch", func(t *testing.T) {
		db := postgresSchemaDB(t)
		sessionsFailFirst(t, db, 3)
		h := edgeBatchHandler(t, db)
		before := lost()
		stored, err := h.RecordEdgeBatch(context.Background(), batch())
		require.NoError(t, err)
		require.True(t, stored)
		assert.Equal(t, oneEdgeBatch, countEdgeBatchRows(t, db))
		h.Stop()
		assert.EqualValues(t, 2, countSessions(t, db))
		assert.Equal(t, before, lost())
	})
	t.Run("own records", func(t *testing.T) {
		db := postgresSchemaDB(t)
		sessionsFailFirst(t, db, 3)
		h := edgeBatchHandler(t, db)
		h.queueSessions(batch().ChatRecords)
		assert.Eventually(t, func() bool { return countSessions(t, db) == 2 }, 20*time.Second, 50*time.Millisecond)
	})
	t.Run("lasting", func(t *testing.T) {
		db := postgresSchemaDB(t)
		sessionsFailFirst(t, db, 1000)
		h := edgeBatchHandler(t, db)
		before := lost()
		stored, err := h.RecordEdgeBatch(context.Background(), batch())
		require.NoError(t, err)
		require.True(t, stored)
		assert.Equal(t, oneEdgeBatch, countEdgeBatchRows(t, db))
		assert.Equal(t, before, lost(), "it is tried again until the handler stops")
		h.Stop()
		assert.Zero(t, countSessions(t, db))
		assert.NotEqual(t, before, lost())

		// The session's next call makes the row and the link after all.
		require.NoError(t, db.Exec(`DROP TRIGGER wu_fail ON work_units`).Error)
		h = edgeBatchHandler(t, db)
		h.queueSessions(batch().ChatRecords)
		h.Stop()
		assert.EqualValues(t, 2, countSessions(t, db))
		var child models.WorkUnit
		require.NoError(t, db.First(&child, "external_key = ?", "child").Error)
		assert.NotNil(t, child.ParentID)
	})
}
