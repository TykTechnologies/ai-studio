package services

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/postgres"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The lock Apply holds for the applies of one (kind, external_id)
// (external_id.go). The engine-specific part, the Postgres advisory lock,
// is confined to this file behind applyLocker.

// applyLocker takes the cross-replica lock of a key: it waits at most until
// waitCtx ends, holds the lock until the returned release (or until ctx
// ends), and never uses the connections of the database's own pool.
type applyLocker interface {
	lock(ctx, waitCtx context.Context, key string) (release func(), err error)
}

// errApplyLockNeedsDSN: a Postgres database opened on an existing
// connection pool, without its DSN, so no separate lock pool can be opened
// (locks on its own pool could starve the writes they serialize).
var errApplyLockNeedsDSN = errors.New("apply by external_id needs the Postgres database to be opened with its DSN (for its lock connections)")

// lockApply takes the lock of (kind, extID) and returns its release.
//
// The in-process keyed mutex comes first on every engine, so a replica
// waits for one external_id with a single goroutine; it is the whole lock
// on SQLite, which is single-process. On Postgres the advisory lock then
// serializes the replicas (postgresApplyLocker).
func lockApply(ctx context.Context, db *gorm.DB, kind ExternalKind, extID string, timeout time.Duration) (func(), error) {
	if timeout <= 0 {
		timeout = DefaultApplyLockTimeout
	}
	key := string(kind) + ":" + extID
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	releaseLocal, err := applyLocks.lock(waitCtx, key)
	if err != nil {
		return nil, lockWaitError(ctx, err)
	}
	locker, err := applyLockerFor(db)
	if err != nil {
		releaseLocal()
		return nil, err
	}
	if locker == nil {
		return releaseLocal, nil
	}
	releaseShared, err := locker.lock(ctx, waitCtx, key)
	if err != nil {
		releaseLocal()
		return nil, lockWaitError(ctx, err)
	}
	return func() {
		releaseShared()
		releaseLocal()
	}, nil
}

// applyLockerFor returns db's cross-replica locker; nil for an engine whose
// in-process mutex is the whole lock (SQLite).
func applyLockerFor(db *gorm.DB) (applyLocker, error) {
	if db.Dialector.Name() != "postgres" {
		return nil, nil
	}
	pool, err := applyLockPool(db)
	if err != nil {
		return nil, err
	}
	return postgresApplyLocker{pool: pool}, nil
}

// postgresApplyLocker holds pg_advisory_xact_lock(hashtext(key)) in a
// transaction on a connection of the lock pool: released when the
// transaction ends, also on any error or a dropped connection, and correct
// behind transaction-mode poolers.
type postgresApplyLocker struct{ pool *sql.DB }

func (l postgresApplyLocker) lock(ctx, waitCtx context.Context, key string) (func(), error) {
	// The connection is waited for at most until waitCtx ends; the
	// transaction lives on ctx (it holds the lock until the release) and
	// only the lock statement waits on waitCtx.
	conn, err := l.pool.Conn(waitCtx)
	if err != nil {
		return nil, err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if _, err := tx.ExecContext(waitCtx, "SELECT pg_advisory_xact_lock(hashtext($1))", key); err != nil {
		tx.Rollback()
		conn.Close()
		return nil, err
	}
	return func() {
		tx.Rollback()
		conn.Close()
	}, nil
}

// applyLockPoolSize caps each lock pool: the applies of different external
// IDs one replica runs at once (more wait for a lock connection, within
// their lock timeout). Applies are declarative-management traffic, far
// below this.
const applyLockPoolSize = 16

var (
	applyLockPoolsMu sync.Mutex
	// applyLockPools holds one lock pool per database a process uses (one
	// for Studio); entries live as long as the process, like the
	// database's own pool.
	applyLockPools = map[string]*sql.DB{}
)

// applyLockPool returns the connection pool Apply takes its Postgres
// advisory locks on: one per database (lockPoolDSN), opened on first use,
// separate from the database's own pool. A database opened without its DSN
// is refused (errApplyLockNeedsDSN) rather than locking on its own pool.
func applyLockPool(db *gorm.DB) (*sql.DB, error) {
	dsn := ""
	if d, ok := db.Dialector.(*postgres.Dialector); ok && d.Config != nil {
		dsn = d.Config.DSN
	}
	if dsn == "" {
		return nil, errApplyLockNeedsDSN
	}
	dsn = lockPoolDSN(dsn)
	applyLockPoolsMu.Lock()
	defer applyLockPoolsMu.Unlock()
	if pool, ok := applyLockPools[dsn]; ok {
		return pool, nil
	}
	pool, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(applyLockPoolSize)
	pool.SetMaxIdleConns(1)
	pool.SetConnMaxIdleTime(time.Minute)
	applyLockPools[dsn] = pool
	return pool, nil
}

// lockPoolDSN is the DSN of a lock pool: a URL DSN without its search_path,
// since advisory locks belong to the database, not a schema (databases
// opened on several schemas of one database share a lock pool).
func lockPoolDSN(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme == "" {
		return dsn
	}
	q := u.Query()
	if !q.Has("search_path") {
		return dsn
	}
	q.Del("search_path")
	u.RawQuery = q.Encode()
	return u.String()
}

// lockWaitError is the error of a lock wait that failed: the caller's own
// context ending, or ErrApplyLockTimeout.
func lockWaitError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "canceling statement") {
		return ErrApplyLockTimeout
	}
	return err
}

// applyLocks is the in-process lock of each (kind, external_id) being
// applied (every engine; see lockApply).
var applyLocks = &keyedLocks{m: map[string]*keyedLock{}}

type keyedLocks struct {
	mu sync.Mutex
	m  map[string]*keyedLock
}

type keyedLock struct {
	ch   chan struct{}
	refs int
}

// lock takes key's lock, waiting at most until ctx ends.
func (k *keyedLocks) lock(ctx context.Context, key string) (func(), error) {
	k.mu.Lock()
	l := k.m[key]
	if l == nil {
		l = &keyedLock{ch: make(chan struct{}, 1)}
		k.m[key] = l
	}
	l.refs++
	k.mu.Unlock()
	select {
	case l.ch <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() {
				<-l.ch
				k.release(key, l)
			})
		}, nil
	case <-ctx.Done():
		k.release(key, l)
		return nil, ctx.Err()
	}
}

func (k *keyedLocks) release(key string, l *keyedLock) {
	k.mu.Lock()
	defer k.mu.Unlock()
	l.refs--
	if l.refs == 0 {
		delete(k.m, key)
	}
}
