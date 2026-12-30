// Package pgtest gives a test a Studio database on both engines: SQLite and,
// when DATABASE_URL names a Postgres server, Postgres in a database of its own
// (dropped afterwards) with enough connections for real concurrency. That
// database is a copy of one that models.InitModels migrated once per test
// binary (pkg/testinfra/pgtemplate). The role in DATABASE_URL needs CREATEDB.
//
// SQLite hides the behaviours the external_id work depends on (FOR UPDATE,
// partial unique indexes under concurrent inserts, sequences), so idempotency
// and concurrency tests run through ForEachEngine and the Postgres case runs
// in CI's Go Postgres Tests job (scripts/ci-postgres-tests.sh).
//
// Set PGTEST_REQUIRED=1 to fail instead of skip when DATABASE_URL is unset:
// a skipped Postgres case must not pass for one that never ran.
package pgtest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	applog "github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtemplate"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/postgres"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
)

// Engine names the database a case runs on.
type Engine string

const (
	SQLite   Engine = "sqlite"
	Postgres Engine = "postgres"
)

// DSN returns the Postgres server tests may use. The rule is the one the
// package-local Postgres helpers already follow (e.g.
// setupIsolatedPostgresService in services): skip when DATABASE_URL is unset.
// PGTEST_REQUIRED=1 turns that skip into a failure.
func DSN(t testing.TB) string {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		skipOrFail(t, "DATABASE_URL not set - skipping PostgreSQL tests")
	}
	return dsn
}

// skipOrFail skips the test, or fails it when PGTEST_REQUIRED=1.
func skipOrFail(t testing.TB, format string, args ...any) {
	t.Helper()
	if os.Getenv("PGTEST_REQUIRED") == "1" {
		t.Fatalf("PGTEST_REQUIRED=1: "+format, args...)
	}
	t.Skipf(format, args...)
}

// MaxConns is the largest pool OpenPostgres gives a test. CI runs four
// packages at a time (PG_TEST_JOBS=4, scripts/ci-postgres-tests.sh) on one
// server with Postgres's default max_connections=100, and four pools of this
// size fit with room to spare. Lower it if either number changes for the
// worse. A race of more calls than this queues for a connection.
const MaxConns = 20

// CloseAtEnd closes db's connections when the test ends. Every pool a test
// opens on the shared server needs it: one left open keeps its connections
// for the rest of the package's run, and the packages running beside it get
// "too many clients already". Cleanups run last in, first out, so call it
// right after opening the pool, before registering cleanups that use it.
func CloseAtEnd(t testing.TB, db *gorm.DB) {
	t.Helper()
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { sqlDB.Close() })
}

// studioSchema is what models.InitModels makes of an empty database. The two
// editions migrate and seed differently, so it is never shared between test
// binaries.
var studioSchema = pgtemplate.New(func(dsn string) error {
	db, err := gorm.Open(postgres.Open(dsn), quietConfig())
	if err != nil {
		return err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	defer sqlDB.Close()
	return models.InitModels(db)
})

// OpenPostgres opens a fresh database on the server of DATABASE_URL, as
// models.InitModels leaves an empty one, with maxConns open connections (at
// least 2: one would serialise the work and hide what concurrency tests look
// for; at most MaxConns), all kept when idle, and up to 10 of them opened
// before it returns (WarmPool). A test that needs more connections to the
// database takes its DSN from URL: DATABASE_URL names another one. The tables
// are in a schema of their own, not in public (pgtemplate.Schema).
func OpenPostgres(t testing.TB, maxConns int) *gorm.DB {
	t.Helper()
	db := openPostgres(t, maxConns, CopyDSN)
	// InitModels registers these on the handle it migrates, not in the
	// database. Without them the LLM filters lose their order.
	require.NoError(t, models.RegisterJoinModels(db))
	return db
}

// OpenEmptyPostgres is OpenPostgres without the migration: a database without
// tables, for tests of upgrades, migrations and first starts.
func OpenEmptyPostgres(t testing.TB, maxConns int) *gorm.DB {
	t.Helper()
	return openPostgres(t, maxConns, pgtemplate.Empty)
}

func openPostgres(t testing.TB, maxConns int, create func(t testing.TB, base string) (string, error)) *gorm.DB {
	t.Helper()
	require.LessOrEqual(t, maxConns, MaxConns, "a larger pool starves the packages tested beside this one (pgtest.MaxConns)")
	dsn, err := create(t, DSN(t))
	if errors.Is(err, pgtemplate.ErrConnect) {
		skipOrFail(t, "Failed to connect to PostgreSQL: %v", err)
	}
	require.NoError(t, err)
	db, err := gorm.Open(postgres.Open(dsn), quietConfig())
	require.NoError(t, err)
	CloseAtEnd(t, db)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	if maxConns < 2 {
		maxConns = 2
	}
	sqlDB.SetMaxOpenConns(maxConns)
	// Keep every opened connection: with database/sql's default of 2 idle
	// connections, a warmed pool drains back to 2 between statements.
	sqlDB.SetMaxIdleConns(maxConns)
	// Warm up to 10 connections (a Concurrently of 10 is the common case);
	// larger races call WarmPool themselves.
	WarmPool(t, db, min(maxConns, 10))
	return db
}

// CopyDSN returns the DSN of a database like OpenPostgres's on the server of
// base, for helpers that open it with a configuration and pools of their own.
// It is dropped when the test ends: open the pools after this call, so that
// they are closed first. Each handle needs models.RegisterJoinModels. The error
// wraps pgtemplate.ErrConnect when the server cannot be reached.
func CopyDSN(t testing.TB, base string) (string, error) {
	t.Helper()
	return studioSchema.Copy(t, base)
}

// URL returns the DSN db was opened with, its schema included, for a test that
// opens more connections to the same database.
func URL(t testing.TB, db *gorm.DB) string {
	t.Helper()
	d, ok := db.Dialector.(*postgres.Dialector)
	if !ok || d.Config == nil || d.Config.DSN == "" {
		t.Fatalf("pgtest.URL: the database was not opened with a Postgres DSN (%T)", db.Dialector)
	}
	return d.Config.DSN
}

// OpenSQLite opens a migrated SQLite file database with the settings Studio's
// own concurrent SQLite users need (WAL, busy timeout, immediate tx lock).
func OpenSQLite(t testing.TB) *gorm.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "studio.db")
	db, err := gorm.Open(sqlite.Open(path+"?_busy_timeout=10000&_journal_mode=WAL&_txlock=immediate"),
		quietConfig())
	require.NoError(t, err)
	t.Cleanup(func() {
		if s, err := db.DB(); err == nil {
			s.Close()
		}
	})
	require.NoError(t, models.InitModels(db))
	return db
}

// ForEachEngine runs body on SQLite and on Postgres (subtests "sqlite" and
// "postgres"; the latter skips without DATABASE_URL).
func ForEachEngine(t *testing.T, body func(t *testing.T, e Engine, db *gorm.DB)) {
	t.Run(string(SQLite), func(t *testing.T) { body(t, SQLite, OpenSQLite(t)) })
	t.Run(string(Postgres), func(t *testing.T) { body(t, Postgres, OpenPostgres(t, MaxConns)) })
}

// WarmPool opens n connections of db's pool at once and returns them to it
// idle, so the calls of a following Concurrently do not wait on connection
// setup. On a cold Postgres pool the first call can commit before the others
// have connected, and the race a concurrency test is for never happens.
// n must not exceed the pool's MaxOpenConns, and the test must not hold
// connections that n needs: it fails after a minute without one.
func WarmPool(t testing.TB, db *gorm.DB, n int) {
	t.Helper()
	sqlDB, err := db.DB()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	require.NoError(t, warmPool(ctx, sqlDB, n))
}

func warmPool(ctx context.Context, sqlDB *sql.DB, n int) error {
	limit := sqlDB.Stats().MaxOpenConnections // 0: no limit
	if limit > 0 && n > limit {
		return fmt.Errorf("cannot warm %d connections: the pool's limit is %d", n, limit)
	}
	for i := range n {
		c, err := sqlDB.Conn(ctx)
		if err == nil {
			defer c.Close() // all at the end, so that each is a new one
			err = c.PingContext(ctx)
		}
		if err != nil {
			return fmt.Errorf("warming connection %d of %d (the pool's limit is %d, %d in use): %w",
				i+1, n, limit, sqlDB.Stats().InUse, err)
		}
	}
	return nil
}

// FreshConnections closes db's idle connections, so the next statements run
// on new ones. Use it after a test's own DDL on Postgres: pgx's cached
// statements on the old connections fail with "cached plan must not change
// result type".
func FreshConnections(t testing.TB, db *gorm.DB) {
	t.Helper()
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxIdleConns(0)
	sqlDB.SetMaxIdleConns(sqlDB.Stats().MaxOpenConnections)
}

// Concurrently starts n calls of f at the same moment (behind one barrier)
// and returns their errors, index for index.
func Concurrently(n int, f func(i int) error) []error {
	start := make(chan struct{})
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					errs[i] = fmt.Errorf("panic: %v", r)
				}
			}()
			<-start
			errs[i] = f(i)
		}(i)
	}
	close(start)
	wg.Wait()
	return errs
}

// Within runs fn and fails the test if it has not returned within d: a lock
// regression hangs rather than erroring, and so do calls that hold every
// connection of the pool while each waits for one more.
func Within(t testing.TB, d time.Duration, what string, fn func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err
	case <-time.After(d):
		t.Fatalf("%s did not return within %s (deadlock, lock wait, or no free connection in the pool)", what, d)
		return nil
	}
}

// HoldIndexBuild opens a transaction that has written to proxy_logs, on a
// connection of its own: a concurrent index build there then waits for it (in
// its "waiting for writers" phase) until release commits it. It keeps the
// build in progress for as long as a test needs, whatever the machine's
// speed. Postgres only.
func HoldIndexBuild(t testing.TB, db *gorm.DB) (release func()) {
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

// WaitIndexBuildHeld waits until a CREATE INDEX on proxy_logs waits for the
// writer that HoldIndexBuild keeps open. The INVALID index is in the catalog
// by then. Postgres lists the build from before that, so its being listed is
// not enough.
func WaitIndexBuildHeld(t testing.TB, db *gorm.DB) {
	t.Helper()
	require.Eventually(t, func() bool {
		var n int
		err := db.Raw(`SELECT COUNT(*) FROM pg_stat_progress_create_index
			WHERE datname = current_database() AND relid = to_regclass('proxy_logs') AND phase = 'waiting for writers before build'`).Scan(&n).Error
		return err == nil && n > 0
	}, 30*time.Second, 10*time.Millisecond, "the build waits for the open writer")
}

// LiveRows counts rows of table with the given external_id that are not
// soft-deleted. softDelete is false for tables without deleted_at.
func LiveRows(t testing.TB, db *gorm.DB, table, externalID string, softDelete bool) int64 {
	t.Helper()
	q := db.Table(table).Where("external_id = ?", externalID)
	if softDelete {
		q = q.Where("deleted_at IS NULL")
	}
	var n int64
	require.NoError(t, q.Count(&n).Error)
	return n
}

// ClusterEvents counts cluster event log rows whose topic matches the SQL
// LIKE pattern (e.g. "system.llm.%"); Postgres replicas only. A no-op apply
// must leave this count unchanged.
func ClusterEvents(t testing.TB, db *gorm.DB, topicLike string) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Table("cluster_events").Where("topic LIKE ?", topicLike).Count(&n).Error)
	return n
}

// quietConfig is Studio's gorm configuration (logger.GetGormConfig, which
// every connection uses) with SQL logging silenced for tests.
func quietConfig() *gorm.Config {
	cfg := applog.GetGormConfig()
	cfg.Logger = cfg.Logger.LogMode(logger.Silent)
	return cfg
}
