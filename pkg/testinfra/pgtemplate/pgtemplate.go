// Package pgtemplate gives each test a Postgres database of its own without
// migrating it for every test: the Postgres twin of
// pkg/testinfra/sqlitetemplate. A Template is migrated once per test binary
// and server, and Copy makes a test's database from it with CREATE DATABASE
// ... TEMPLATE, a file copy that takes a fraction of a second where Studio's
// migration takes seconds under -race.
//
// The package imports no Studio package, so models' own tests and the
// microgateway's can use it. Most Studio tests want pkg/testinfra/pgtest.
//
// The tables are in a schema called Schema, not in public, which is there and
// empty: a query that names public instead of the current schema must fail in
// a test, as it does for a Studio with a DATABASE_SCHEMA of its own.
//
// The role in the DSN needs CREATEDB, and the server is Postgres 13 or later.
//
// # Names and leftovers
//
// Databases are called pgtest_<owner>_t<n> (templates) and pgtest_<owner>_<n>
// (tests' databases); <owner> is a random number of the test process. A test's
// database is dropped when the test ends. The template cannot be: a library
// does not learn that the test binary ends, and a killed run cleans up nothing.
// So the first use in every process drops what dead processes left. A process
// is alive while the server has its session advisory lock (lockClass, <owner>):
// Postgres releases it with the connection, however the process ends. That
// costs one connection per test process, which also runs all of its CREATE and
// DROP DATABASE statements.
package pgtemplate

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/url"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Schema is the schema of every database made here, and the whole search_path
// of its DSN.
const Schema = "pgtest_schema"

// ErrConnect is in the error of a server that cannot be reached.
var ErrConnect = errors.New("cannot connect to PostgreSQL")

// lockClass is the first key of the advisory lock of a live test process
// ("pgtp"); the second is its owner number.
const lockClass = 0x70677470

// statementTimeout bounds the wait for one CREATE or DROP DATABASE, so that a
// stuck server fails a test rather than using up go test's own limit.
const statementTimeout = 2 * time.Minute

var (
	owner = rand.Int32()
	seq   atomic.Int64

	serversMu sync.Mutex
	servers   = map[string]*server{}
)

// Template is a database migrated on first use and copied from then on.
type Template struct {
	migrate func(dsn string) error

	mu   sync.Mutex
	made map[*server]made
}

type made struct {
	name string
	err  error
}

// New returns a Template that migrate prepares. migrate opens the database at
// dsn itself, whose search_path is Schema, and must close its connections: a
// database that has any cannot be copied.
func New(migrate func(dsn string) error) *Template {
	return &Template{migrate: migrate, made: map[*server]made{}}
}

// Copy makes a copy of the template on the server of base, a postgres:// URL,
// and returns its DSN: base with another database and with Schema as its
// search_path.
// The copy is dropped when the test ends, also when connections to it are
// left. A transaction that is still open by then fails the test. Cleanups run
// last in, first out: open pools after Copy.
//
// What a migration does to a gorm handle rather than to the database
// (models.RegisterJoinModels) is not in the copy.
func (tp *Template) Copy(t testing.TB, base string) (dsn string, err error) {
	t.Helper()
	s, err := serverOf(base)
	if err != nil {
		return "", err
	}
	template, err := tp.on(s, base)
	if err != nil {
		return "", err
	}
	return s.create(t, base, template)
}

var empty = New(func(string) error { return nil })

// Empty is Copy of a database with nothing in it but the empty Schema.
func Empty(t testing.TB, base string) (dsn string, err error) {
	t.Helper()
	return empty.Copy(t, base)
}

// on returns the name of the template on s and makes it on first use. Tests
// that run in parallel wait for the one that makes it.
//
// A failed migration is remembered: it would fail again for every later test,
// after seconds each, so they all get its error at once. Without a connection
// (the server is down or has none free for a moment) the next test tries again.
func (tp *Template) on(s *server, base string) (string, error) {
	tp.mu.Lock()
	defer tp.mu.Unlock()
	if m, ok := tp.made[s]; ok {
		return m.name, m.err
	}
	name := fmt.Sprintf("pgtest_%d_t%d", owner, seq.Add(1))
	// Not from template1, the default: that one can have connections.
	if err := s.exec("CREATE DATABASE " + name + " TEMPLATE template0"); err != nil {
		return "", err
	}
	err := tp.prepare(s, name, base)
	if err != nil {
		err = fmt.Errorf("the template database (made once per test binary, for all of its tests): %w", err)
		_ = s.exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)")
		if noConnection(err) {
			return "", err
		}
		name = ""
	}
	tp.made[s] = made{name, err}
	return name, err
}

func (tp *Template) prepare(s *server, name, base string) (err error) {
	defer func() { // a panic must not leave later tests to try again
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
	}()
	dsn, err := onDatabase(base, name)
	if err != nil {
		return err
	}
	if err := createSchema(dsn); err != nil {
		return err
	}
	if err := tp.migrate(dsn); err != nil {
		return err
	}
	// Nobody can connect by mistake and block the copies.
	return s.exec("ALTER DATABASE " + name + " ALLOW_CONNECTIONS false")
}

// noConnection reports whether err is about the connection, not about what was
// run on it.
func noConnection(err error) bool {
	var connectErr *pgconn.ConnectError
	var opErr *net.OpError
	if errors.Is(err, ErrConnect) || errors.As(err, &connectErr) || errors.As(err, &opErr) ||
		errors.Is(err, driver.ErrBadConn) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	// too_many_connections, connection_exception, and a session or server that
	// was shut down.
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) &&
		(pgErr.Code == "53300" || strings.HasPrefix(pgErr.Code, "08") || strings.HasPrefix(pgErr.Code, "57P"))
}

func createSchema(dsn string) error {
	ctx, cancel := context.WithTimeout(context.Background(), statementTimeout)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, "CREATE SCHEMA "+Schema)
	return err
}

// server is this process's connection to one Postgres server.
type server struct {
	dsn string

	mu    sync.Mutex // one statement at a time
	conn  *pgx.Conn
	swept bool
}

// serverOf returns the server of base. DSNs that differ in the database or in
// settings only (application_name) share it, and so a template.
func serverOf(base string) (*server, error) {
	u, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("the DSN must be a URL: %w", err)
	}
	if u.Host == "" {
		return nil, errors.New("the DSN must be a postgres:// URL with a host")
	}
	key := u.User.Username() + "@" + u.Host
	serversMu.Lock()
	defer serversMu.Unlock()
	s := servers[key]
	if s == nil {
		s = &server{dsn: base}
		servers[key] = s
	}
	return s, nil
}

// create makes a database from template and drops it when t ends.
//
// There is no STRATEGY clause. Postgres 15 and later copy through the WAL by
// default, which is faster for a database this small than FILE_COPY with its
// two checkpoints, and older servers have only the latter and no such clause.
func (s *server) create(t testing.TB, base, template string) (string, error) {
	t.Helper()
	name := fmt.Sprintf("pgtest_%d_%d", owner, seq.Add(1))
	dsn, err := onDatabase(base, name)
	if err != nil {
		return "", err
	}
	if err := s.exec("CREATE DATABASE " + name + " TEMPLATE " + template); err != nil {
		return "", err
	}
	t.Cleanup(func() {
		s.checkTransactions(t, name)
		// FORCE (Postgres 13) ends the connections a test left, such as the
		// idle one of a pool that product code keeps for the process's life.
		if err := s.exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)"); err != nil {
			t.Logf("%v (a later test run removes it)", err)
		}
	})
	return dsn, nil
}

// leakGrace is how long a transaction may go on after its test has ended.
var leakGrace = 5 * time.Second

// checkTransactions fails the test when a transaction on its database does not
// end: the test leaked it, or work it started still runs. FORCE would hide
// that. Connections without a transaction are allowed.
func (s *server) checkTransactions(t testing.TB, name string) {
	t.Helper()
	for end := time.Now().Add(leakGrace); ; time.Sleep(50 * time.Millisecond) {
		var open []string
		err := s.do(func(ctx context.Context, conn *pgx.Conn) error {
			// Client backends only: autovacuum has transactions too.
			rows, err := conn.Query(ctx, `SELECT format('pid %s, %s: %s', pid, state, query) FROM pg_stat_activity
				WHERE datname = $1 AND xact_start IS NOT NULL AND backend_type = 'client backend'`, name)
			if err != nil {
				return err
			}
			open, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		})
		if err != nil {
			t.Errorf("looking for open transactions on %s: %v", name, err)
			return
		}
		if len(open) == 0 {
			return
		}
		if time.Now().After(end) {
			t.Errorf("transactions still open on the test's database %s after the test has ended:\n%s", leakGrace, strings.Join(open, "\n"))
			return
		}
	}
}

// do runs f on the process's connection, one call at a time.
func (s *server) do(f func(ctx context.Context, conn *pgx.Conn) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), statementTimeout)
	defer cancel()
	if err := s.connect(ctx); err != nil {
		return err
	}
	return f(ctx, s.conn)
}

// exec runs one statement on the process's connection. That puts the copies
// of parallel tests in a queue. Other processes have templates of their own,
// so they do not get in the way.
func (s *server) exec(sql string) error {
	return s.do(func(ctx context.Context, conn *pgx.Conn) error {
		for try := 1; ; try++ {
			_, err := conn.Exec(ctx, sql)
			// "is being accessed by other users": the migration's connections, or
			// autovacuum, are not gone yet. Postgres itself has waited 5 s.
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "55006" && try < 5 {
				continue
			}
			if pgErr != nil && pgErr.Code == "42501" {
				return fmt.Errorf("%s: %w: the role in the DSN needs CREATEDB (ALTER ROLE ... CREATEDB)", sql, err)
			}
			if err != nil {
				return fmt.Errorf("%s: %w", sql, err)
			}
			return nil
		}
	})
}

// connect makes sure of a working connection that has the process's lock. A
// new one, after the old was lost, takes the lock again.
func (s *server) connect(ctx context.Context) error {
	if s.conn != nil {
		if s.conn.Ping(ctx) == nil {
			return nil
		}
		s.conn.Close(ctx)
		s.conn = nil
	}
	conn, err := pgx.Connect(ctx, s.dsn)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrConnect, err)
	}
	// Before the first database is made: see sweep. Shared, as the process can
	// have a second connection to the server, with another role or host name,
	// which must not wait for the first.
	if _, err := conn.Exec(ctx, fmt.Sprintf("SELECT pg_advisory_lock_shared(%d, %d)", lockClass, owner)); err != nil {
		conn.Close(ctx)
		return fmt.Errorf("the lock of this test process: %w", err)
	}
	s.conn = conn
	if !s.swept {
		s.swept = true
		sweep(ctx, conn)
	}
	return nil
}

// sweep drops the databases of dead processes. pg_locks has the advisory locks
// of all databases, so it does not matter which one the owner is connected to.
// The list of databases is as of the start of the query and the locks are read
// after that, so the owner of a new database is never missed.
//
// A database with connections is left alone, without FORCE: a live process
// that has lost its lock, or one that is just ending. Errors are ignored: another
// process may be dropping the same database, or it belongs to another role.
func sweep(ctx context.Context, conn *pgx.Conn) {
	rows, err := conn.Query(ctx, `SELECT d.datname FROM pg_database d
		WHERE d.datname ~ '^pgtest_[0-9]+_t?[0-9]+$'
		AND NOT EXISTS (SELECT 1 FROM pg_locks l WHERE l.locktype = 'advisory' AND l.granted
			AND l.classid = $1::bigint::oid AND l.objid::text = split_part(d.datname, '_', 2) AND l.objsubid = 2)
		AND NOT EXISTS (SELECT 1 FROM pg_stat_activity a WHERE a.datname = d.datname)`, int64(lockClass))
	if err != nil {
		return
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return
	}
	for _, name := range names {
		_, _ = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+name)
	}
}

// onDatabase returns base with another database, on Schema alone whatever
// search_path base has.
func onDatabase(base, name string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	u.Path = "/" + name
	q := u.Query()
	q.Set("search_path", Schema)
	u.RawQuery = q.Encode()
	return u.String(), nil
}
