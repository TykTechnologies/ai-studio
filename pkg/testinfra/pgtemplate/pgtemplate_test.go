package pgtemplate

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// base is DATABASE_URL, by pgtest's rule (which imports this package).
func base(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		if os.Getenv("PGTEST_REQUIRED") == "1" {
			t.Fatal("PGTEST_REQUIRED=1: DATABASE_URL not set")
		}
		t.Skip("DATABASE_URL not set - skipping PostgreSQL tests")
	}
	return dsn
}

func connect(t testing.TB, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), dsn)
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

func value[T any](t testing.TB, conn *pgx.Conn, sql string, args ...any) (v T) {
	t.Helper()
	require.NoError(t, conn.QueryRow(context.Background(), sql, args...).Scan(&v))
	return v
}

func exec(t testing.TB, conn *pgx.Conn, sql string) {
	t.Helper()
	_, err := conn.Exec(context.Background(), sql)
	require.NoError(t, err, sql)
}

func exists(t testing.TB, conn *pgx.Conn, name string) bool {
	t.Helper()
	return value[bool](t, conn, "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", name)
}

func migrateProbe(dsn string) error {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, "CREATE TABLE probe (n int); INSERT INTO probe VALUES (1)")
	return err
}

// Parallel tests share one migration, and each has a copy to itself, dropped
// with the connections it left open.
func TestCopiesAreIsolated_Postgres(t *testing.T) {
	dsn := base(t)
	admin := connect(t, dsn)
	var migrations atomic.Int32
	tp := New(func(dsn string) error {
		migrations.Add(1)
		return migrateProbe(dsn)
	})
	names := make([]string, 6)
	t.Run("copies", func(t *testing.T) {
		for i := range names {
			t.Run(fmt.Sprint(i), func(t *testing.T) {
				t.Parallel()
				copied, err := tp.Copy(t, dsn)
				require.NoError(t, err)
				conn, err := pgx.Connect(context.Background(), copied) // left open
				require.NoError(t, err)
				names[i] = value[string](t, conn, "SELECT current_database()")
				exec(t, conn, "INSERT INTO probe VALUES (2)")
				assert.Equal(t, 2, value[int](t, conn, "SELECT count(*) FROM probe"))
			})
		}
	})
	assert.EqualValues(t, 1, migrations.Load())
	seen := map[string]bool{}
	for _, name := range names {
		assert.False(t, seen[name], name)
		seen[name] = true
		assert.False(t, exists(t, admin, name), "%s is left", name)
	}
}

func TestEmpty_Postgres(t *testing.T) {
	dsn, err := Empty(t, base(t))
	require.NoError(t, err)
	conn := connect(t, dsn)
	assert.Equal(t, Schema, value[string](t, conn, "SELECT current_schema()"))
	assert.Zero(t, value[int](t, conn, "SELECT count(*) FROM pg_tables WHERE schemaname IN ('public', current_schema())"))
}

// A failed migration runs once; every test gets its error, and nothing is left.
func TestFailedMigrationIsRemembered_Postgres(t *testing.T) {
	dsn := base(t)
	broken := errors.New("broken migration")
	for name, fail := range map[string]func() error{
		"error": func() error { return broken },
		"panic": func() error { panic(broken) },
	} {
		t.Run(name, func(t *testing.T) {
			var runs int
			var template string
			tp := New(func(dsn string) error {
				runs++
				conn, err := pgx.Connect(context.Background(), dsn)
				require.NoError(t, err)
				defer conn.Close(context.Background())
				template = value[string](t, conn, "SELECT current_database()")
				return fail()
			})
			for range 2 {
				_, err := tp.Copy(t, dsn)
				assert.ErrorContains(t, err, "broken migration")
				assert.NotErrorIs(t, err, ErrConnect)
				if name == "panic" {
					assert.ErrorContains(t, err, "pgtemplate_test.go", "the stack")
				}
			}
			assert.Equal(t, 1, runs)
			assert.False(t, exists(t, connect(t, dsn), template))
		})
	}
}

// A migration that had no connection fails its own test only: the next one
// migrates again.
func TestMigrationWithoutAConnectionIsTriedAgain_Postgres(t *testing.T) {
	dsn := base(t)
	var runs int
	tp := New(func(dsn string) error {
		runs++
		switch runs {
		case 1:
			return fmt.Errorf("migrating: %w", &pgconn.PgError{Code: "53300", Message: "sorry, too many clients already"})
		case 2:
			return migrateProbe("postgres://u:p@127.0.0.1:1/x?sslmode=disable")
		}
		return migrateProbe(dsn)
	})
	for range 2 {
		_, err := tp.Copy(t, dsn)
		require.Error(t, err)
	}
	for range 2 {
		copied, err := tp.Copy(t, dsn)
		require.NoError(t, err)
		assert.Equal(t, 1, value[int](t, connect(t, copied), "SELECT count(*) FROM probe"))
	}
	assert.Equal(t, 3, runs)
}

// A role that may not create databases is told so. The process has two
// connections to the server here, one per role, and neither waits for the other.
func TestRoleWithoutCreateDB_Postgres(t *testing.T) {
	dsn := base(t)
	_, err := Empty(t, dsn)
	require.NoError(t, err)
	admin := connect(t, dsn)
	role := fmt.Sprintf("pgtest_role_%d", owner)
	exec(t, admin, "CREATE ROLE "+role+" LOGIN NOCREATEDB PASSWORD 'secret'")
	t.Cleanup(func() { exec(t, admin, "DROP ROLE "+role) })
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	u.User = url.UserPassword(role, "secret")
	s, err := serverOf(u.String())
	require.NoError(t, err)
	t.Cleanup(func() {
		if s.conn != nil {
			s.conn.Close(context.Background())
		}
	})

	_, err = Empty(t, u.String())
	assert.ErrorContains(t, err, "permission denied to create database")
	assert.ErrorContains(t, err, "needs CREATEDB")
	assert.NotErrorIs(t, err, ErrConnect, "no reason to skip")
}

// A server that is down is not remembered as a failed migration.
func TestUnreachableServer(t *testing.T) {
	tp := New(migrateProbe)
	for range 2 {
		_, err := tp.Copy(t, "postgres://u:p@127.0.0.1:1/x?sslmode=disable")
		assert.ErrorIs(t, err, ErrConnect)
	}
	assert.Empty(t, tp.made)
	_, err := Empty(t, "host=localhost dbname=x")
	assert.ErrorContains(t, err, "URL")
}

// The databases of a dead process go. Those of a live one stay, also when it
// is connected to another database than the one that sweeps, and so does one
// that is in use.
func TestSweep_Postgres(t *testing.T) {
	dsn := base(t)
	ctx := context.Background()
	admin := connect(t, dsn)
	other, err := Empty(t, dsn)
	require.NoError(t, err)

	live, dead, used := rand.Int32(), rand.Int32(), rand.Int32()
	liveConn := connect(t, other)
	exec(t, liveConn, fmt.Sprintf("SELECT pg_advisory_lock(%d, %d)", lockClass, live))
	name := func(owner int32, n string) string { return fmt.Sprintf("pgtest_%d_%s", owner, n) }
	stranger := fmt.Sprintf("pgtest_%d_mine", dead)
	all := []string{name(live, "t1"), name(live, "2"), name(dead, "t1"), name(dead, "2"), name(used, "1"), stranger}
	for _, db := range all {
		exec(t, admin, "CREATE DATABASE "+db+" TEMPLATE template0")
		t.Cleanup(func() { exec(t, admin, "DROP DATABASE IF EXISTS "+db+" WITH (FORCE)") })
	}
	usedDSN, err := onDatabase(dsn, name(used, "1"))
	require.NoError(t, err)
	connect(t, usedDSN)
	mine, err := New(migrateProbe).Copy(t, dsn)
	require.NoError(t, err)

	sweep(ctx, admin)
	for _, db := range all {
		assert.Equal(t, !strings.HasPrefix(db, fmt.Sprintf("pgtest_%d_", dead)) || db == stranger, exists(t, admin, db), db)
	}
	connect(t, mine) // this process is alive too

	// The live process ends, however it does: its connection is gone.
	require.NoError(t, liveConn.Close(ctx))
	require.Eventually(t, func() bool {
		sweep(ctx, admin)
		return !exists(t, admin, name(live, "t1")) && !exists(t, admin, name(live, "2"))
	}, 30*time.Second, 50*time.Millisecond)
}

// After its connection is lost the process connects again and has its lock.
func TestLostConnection_Postgres(t *testing.T) {
	dsn := base(t)
	tp := New(migrateProbe)
	_, err := tp.Copy(t, dsn)
	require.NoError(t, err)
	admin := connect(t, dsn)
	const holders = `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND granted
		AND classid = $1::bigint::oid AND objid = $2::bigint::oid`
	require.Equal(t, 1, value[int](t, admin, holders, int64(lockClass), int64(owner)))
	exec(t, admin, fmt.Sprintf(`SELECT pg_terminate_backend(pid, 10000) FROM pg_locks WHERE locktype = 'advisory'
		AND classid = %d::bigint::oid AND objid = %d::bigint::oid`, lockClass, owner))

	_, err = tp.Copy(t, dsn)
	require.NoError(t, err)
	assert.Equal(t, 1, value[int](t, admin, holders, int64(lockClass), int64(owner)))
}

// ending is a testing.TB whose end the test chooses; it records the errors.
type ending struct {
	testing.TB
	cleanups []func()
	errors   []string
}

func (e *ending) Cleanup(f func()) { e.cleanups = append(e.cleanups, f) }
func (e *ending) Errorf(format string, args ...any) {
	e.errors = append(e.errors, fmt.Sprintf(format, args...))
}
func (e *ending) end() {
	for len(e.cleanups) > 0 {
		f := e.cleanups[len(e.cleanups)-1]
		e.cleanups = e.cleanups[:len(e.cleanups)-1]
		f()
	}
}

// A transaction that outlives its test fails it, and the database goes all the
// same. One that ends soon after is fine, and so is an idle connection.
func TestOpenTransactionAtTheEnd_Postgres(t *testing.T) {
	dsn := base(t)
	ctx := context.Background()
	admin := connect(t, dsn)
	open := func() (*ending, *pgx.Conn, string) {
		e := &ending{TB: t}
		t.Cleanup(e.end)
		copied, err := Empty(e, dsn)
		require.NoError(t, err)
		conn := connect(t, copied)
		return e, conn, value[string](t, conn, "SELECT current_database()")
	}

	t.Run("idle connection", func(t *testing.T) {
		e, _, name := open()
		e.end()
		assert.Empty(t, e.errors)
		assert.False(t, exists(t, admin, name))
	})
	t.Run("ends in time", func(t *testing.T) {
		e, conn, name := open()
		exec(t, conn, "BEGIN")
		committed := make(chan error, 1)
		go func() {
			time.Sleep(500 * time.Millisecond)
			_, err := conn.Exec(ctx, "COMMIT")
			committed <- err
		}()
		e.end()
		require.NoError(t, <-committed, "it was not cut off")
		assert.Empty(t, e.errors)
		assert.False(t, exists(t, admin, name))
	})
	t.Run("leaked", func(t *testing.T) {
		grace := leakGrace
		leakGrace = 300 * time.Millisecond
		t.Cleanup(func() { leakGrace = grace })
		e, conn, name := open()
		exec(t, conn, "BEGIN")
		exec(t, conn, "SELECT 'the leak'")
		pid := conn.PgConn().PID()
		e.end()
		require.Len(t, e.errors, 1)
		assert.Contains(t, e.errors[0], fmt.Sprintf("pid %d, idle in transaction: SELECT 'the leak'", pid))
		assert.False(t, exists(t, admin, name))
	})
}
