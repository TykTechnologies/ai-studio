package models_test

import (
	"context"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/postgres"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	gormlogger "github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// windowIndexDef is the index's definition as the database reports it, or
// "" when it does not exist; valid is false for a Postgres build that did
// not finish.
func windowIndexDef(t *testing.T, db *gorm.DB) (def string, valid bool) {
	t.Helper()
	if db.Dialector.Name() != "postgres" {
		var sql []string
		require.NoError(t, db.Raw("SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ?", models.ProxyLogWindowIndex).Scan(&sql).Error)
		if len(sql) == 0 {
			return "", false
		}
		return sql[0], true
	}
	var rows []struct {
		Def   string
		Valid bool
	}
	require.NoError(t, db.Raw(`SELECT pg_get_indexdef(i.indexrelid) AS def, i.indisvalid AS valid
		FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relname = ? AND n.nspname = current_schema()`, models.ProxyLogWindowIndex).Scan(&rows).Error)
	if len(rows) == 0 {
		return "", false
	}
	return rows[0].Def, rows[0].Valid
}

func assertWindowIndex(t *testing.T, db *gorm.DB) {
	t.Helper()
	def, valid := windowIndexDef(t, db)
	require.True(t, valid, "the index exists and is valid: %q", def)
	norm := strings.ToLower(strings.Join(strings.Fields(def), " "))
	assert.Contains(t, norm, "proxy_logs")
	assert.Regexp(t, `\(\s*"?time_stamp"?\s*,\s*"?response_code"?\s*\)`, norm)
	assert.Regexp(t, `where \(*"?deleted_at"? is null\)*`, norm)
}

// The window index is created on both engines, and running the migrations
// and the ensure step again (every start) neither drops nor duplicates it:
// AutoMigrate leaves indexes it does not declare alone.
func TestProxyLogWindowIndex_CreatedAndKeptAcrossStarts(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
		require.NoError(t, models.EnsureConcurrentIndexes(context.Background(), db))
		assertWindowIndex(t, db)
		before, _ := windowIndexDef(t, db)

		var oid1, oid2 int64
		if db.Dialector.Name() == "postgres" {
			require.NoError(t, db.Raw("SELECT to_regclass(?)::oid", models.ProxyLogWindowIndex).Scan(&oid1).Error)
		}
		// A second start.
		require.NoError(t, models.InitModels(db))
		require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
		require.NoError(t, models.EnsureConcurrentIndexes(context.Background(), db))
		after, _ := windowIndexDef(t, db)
		assert.Equal(t, before, after)
		if db.Dialector.Name() == "postgres" {
			require.NoError(t, db.Raw("SELECT to_regclass(?)::oid", models.ProxyLogWindowIndex).Scan(&oid2).Error)
			assert.Equal(t, oid1, oid2, "the index was not dropped and rebuilt")
		}
	})
}

// On Postgres the compliance counts over a window (total, 401, 5xx, as gorm
// writes them with deleted_at IS NULL) can be answered from the index
// without reading table rows.
func TestProxyLogWindowIndex_CountsUseIt(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	require.NoError(t, models.EnsureConcurrentIndexes(context.Background(), db))
	// Drop the other indexes, but not the primary key's. Which one is
	// cheapest depends on how many pages VACUUM could mark all-visible, and any
	// other session with an old snapshot, such as autovacuum's, keeps it from
	// that.
	var others []string
	require.NoError(t, db.Raw(`SELECT indexname FROM pg_indexes WHERE schemaname = current_schema()
		AND tablename = 'proxy_logs' AND indexname NOT IN (?, 'proxy_logs_pkey')`, models.ProxyLogWindowIndex).Scan(&others).Error)
	require.NotEmpty(t, others)
	require.NoError(t, db.Exec("DROP INDEX "+strings.Join(others, ", ")).Error)

	from, to := time.Now().Add(-30*24*time.Hour), time.Now()
	queries := map[string]*gorm.DB{
		"total": db.Model(&models.ProxyLog{}).Where("time_stamp >= ? AND time_stamp < ?", from, to),
		"401":   db.Model(&models.ProxyLog{}).Where("time_stamp >= ? AND time_stamp < ? AND response_code = ?", from, to, 401),
		"5xx":   db.Model(&models.ProxyLog{}).Where("time_stamp >= ? AND time_stamp < ? AND response_code >= ? AND response_code <= ?", from, to, 500, 599),
	}
	for name, q := range queries {
		stmt := q.Session(&gorm.Session{DryRun: true}).Select("COUNT(*)").Find(&[]int64{}).Statement
		require.Contains(t, stmt.SQL.String(), "deleted_at", "gorm adds the soft-delete filter")
		// The planner's choice is not the point (on a small table it can
		// prefer a sequential scan): with table scans off and the other
		// indexes gone, the index must answer the count alone.
		var plan []string
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("SET LOCAL enable_seqscan = off").Error; err != nil {
				return err
			}
			if err := tx.Exec("SET LOCAL enable_bitmapscan = off").Error; err != nil {
				return err
			}
			return tx.Raw("EXPLAIN "+stmt.SQL.String(), stmt.Vars...).Scan(&plan).Error
		}))
		text := strings.Join(plan, "\n")
		assert.Contains(t, text, "Index Only Scan using "+models.ProxyLogWindowIndex, "%s count:\n%s", name, text)
	}
}

// A build that did not finish leaves an INVALID index; the next start drops
// it and builds it again.
func TestProxyLogWindowIndex_RebuildsAnInvalidIndex(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	// A concurrent unique build over duplicate values fails and leaves an
	// invalid index of that name behind, as an interrupted build does.
	require.NoError(t, db.Exec(`INSERT INTO proxy_logs (created_at, updated_at, time_stamp, response_code)
		VALUES (now(), now(), now(), 200), (now(), now(), now(), 200)`).Error)
	require.Error(t, db.Exec("CREATE UNIQUE INDEX CONCURRENTLY "+models.ProxyLogWindowIndex+" ON proxy_logs (response_code)").Error)
	def, valid := windowIndexDef(t, db)
	require.NotEmpty(t, def)
	require.False(t, valid)

	require.NoError(t, models.EnsureConcurrentIndexes(context.Background(), db))
	assertWindowIndex(t, db)
}

// holdBuild opens a transaction that has written to proxy_logs, on a
// connection of its own: a concurrent index build then waits for it (in
// its "waiting for writers" phase) until release commits it. It keeps the
// build in progress for as long as a test needs, whatever the machine's
// speed.
func holdBuild(t *testing.T, db *gorm.DB) (release func()) {
	t.Helper()
	tx := db.Begin()
	require.NoError(t, tx.Error)
	require.NoError(t, tx.Exec(`INSERT INTO proxy_logs (created_at, updated_at, time_stamp, response_code)
		VALUES (now(), now(), now(), 200)`).Error)
	var once sync.Once
	release = func() { once.Do(func() { require.NoError(t, tx.Commit().Error) }) }
	t.Cleanup(release)
	return release
}

// waitBuilding waits until a CREATE INDEX on proxy_logs waits for the writer
// that holdBuild keeps open. The INVALID index is in the catalog by then.
// Postgres lists the build from before that, so its being listed is not
// enough.
func waitBuilding(t *testing.T, db *gorm.DB) {
	t.Helper()
	require.Eventually(t, func() bool {
		var n int
		db.Raw(`SELECT COUNT(*) FROM pg_stat_progress_create_index
			WHERE relid = to_regclass('proxy_logs') AND phase = 'waiting for writers before build'`).Scan(&n)
		return n > 0
	}, 30*time.Second, 10*time.Millisecond, "the build waits for the open writer")
}

// buildListed reports whether Postgres lists a CREATE INDEX on proxy_logs,
// in any phase.
func buildListed(db *gorm.DB) bool {
	var n int
	db.Raw(`SELECT COUNT(*) FROM pg_stat_progress_create_index WHERE relid = to_regclass('proxy_logs')`).Scan(&n)
	return n > 0
}

func seedProxyLogs(t *testing.T, db *gorm.DB) {
	t.Helper()
	require.NoError(t, db.Exec(`INSERT INTO proxy_logs (created_at, updated_at, time_stamp, response_code)
		SELECT now(), now(), now() - g * interval '1 minute', 200 FROM generate_series(1, 100) g`).Error)
}

// The concurrent build lets proxy_logs take writes while it runs, and an
// instance starting meanwhile leaves the build alone.
func TestProxyLogWindowIndex_BuildDoesNotBlockWrites(t *testing.T) {
	db := pgtest.OpenPostgres(t, 6)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	seedProxyLogs(t, db)
	release := holdBuild(t, db)

	buildDone := make(chan error, 1)
	go func() { buildDone <- models.EnsureConcurrentIndexes(context.Background(), db) }()
	waitBuilding(t, db)

	// A write goes through while the build runs.
	insertCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, db.WithContext(insertCtx).Exec(`INSERT INTO proxy_logs (created_at, updated_at, time_stamp, response_code)
		VALUES (now(), now(), now(), 401)`).Error, "proxy_logs takes writes during the build")

	// Another session finding the build in progress leaves it alone (it
	// would otherwise drop the INVALID-looking index).
	require.NoError(t, models.EnsureConcurrentIndexes(insertCtx, db))
	_, valid := windowIndexDef(t, db)
	require.False(t, valid, "still building")

	release()
	require.NoError(t, <-buildDone)
	assertWindowIndex(t, db)
}

// Cancelling the build (Studio stopping) is not an error; it leaves an
// INVALID index, which the next start drops and builds again.
func TestProxyLogWindowIndex_CancelledBuild(t *testing.T) {
	db := pgtest.OpenPostgres(t, 6)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	seedProxyLogs(t, db)
	release := holdBuild(t, db)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- models.EnsureConcurrentIndexes(ctx, db) }()
	waitBuilding(t, db)
	cancel()
	require.NoError(t, <-done)
	release()

	require.Eventually(t, func() bool { return !buildListed(db) }, 10*time.Second, 10*time.Millisecond, "the cancelled build has gone")
	def, valid := windowIndexDef(t, db)
	require.NotEmpty(t, def, "the cancelled build left its index behind")
	require.False(t, valid, "INVALID")

	require.NoError(t, models.EnsureConcurrentIndexes(context.Background(), db))
	assertWindowIndex(t, db)
}

// Cancelled so early that the index is not in the catalog yet, the build
// leaves nothing behind. That is not an error either, and the next start
// builds the index.
func TestProxyLogWindowIndex_CancelledBeforeTheIndexExists(t *testing.T) {
	db := pgtest.OpenPostgres(t, 6)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	seedProxyLogs(t, db)
	// Another transaction has taken the index's name and not committed: the
	// build is listed, but waits before it can add the index.
	tx := db.Begin()
	require.NoError(t, tx.Error)
	t.Cleanup(func() { tx.Rollback() })
	require.NoError(t, tx.Exec("CREATE SEQUENCE "+models.ProxyLogWindowIndex).Error)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- models.EnsureConcurrentIndexes(ctx, db) }()
	require.Eventually(t, func() bool { return buildListed(db) }, 30*time.Second, 10*time.Millisecond, "the build started")
	cancel()
	require.NoError(t, <-done)
	require.Eventually(t, func() bool { return !buildListed(db) }, 10*time.Second, 10*time.Millisecond, "the cancelled build has gone")
	require.NoError(t, tx.Rollback().Error)
	def, _ := windowIndexDef(t, db)
	require.Empty(t, def, "nothing is left behind")

	require.NoError(t, models.EnsureConcurrentIndexes(context.Background(), db))
	assertWindowIndex(t, db)
}

// A statement_timeout on the role or database (common on managed Postgres)
// does not cancel the build: it runs with no statement or lock timeout, and
// the connection gets its settings back afterwards.
func TestProxyLogWindowIndex_IgnoresStatementTimeout(t *testing.T) {
	db := pgtest.OpenPostgres(t, 6)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	seedProxyLogs(t, db)

	// A one-connection pool whose sessions start with a 100 ms statement
	// and lock timeout.
	var schema string
	require.NoError(t, db.Raw("SELECT current_schema()").Scan(&schema).Error)
	u, err := url.Parse(pgtest.DSN(t))
	require.NoError(t, err)
	q := u.Query()
	q.Set("search_path", schema)
	q.Set("statement_timeout", "100")
	q.Set("lock_timeout", "100")
	u.RawQuery = q.Encode()
	limited, err := gorm.Open(postgres.Open(u.String()), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	require.NoError(t, err)
	sqlDB, err := limited.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { sqlDB.Close() })
	var timeout string
	require.NoError(t, limited.Raw("SHOW statement_timeout").Scan(&timeout).Error)
	require.Equal(t, "100ms", timeout)

	// The build waits a second for a writer: ten times the timeout.
	release := holdBuild(t, db)
	done := make(chan error, 1)
	go func() { done <- models.EnsureConcurrentIndexes(context.Background(), limited) }()
	waitBuilding(t, db)
	time.Sleep(time.Second)
	release()
	require.NoError(t, <-done)
	assertWindowIndex(t, db)

	for _, setting := range []string{"statement_timeout", "lock_timeout"} {
		require.NoError(t, limited.Raw("SHOW "+setting).Scan(&timeout).Error)
		assert.Equal(t, "100ms", timeout, "%s is back to the session's own", setting)
	}
}
