package pgtest

import (
	"context"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/postgres"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The helper itself: both engines open migrated, and concurrent inserts
// against a unique key leave one winner on Postgres.
func TestForEachEngineAndConcurrently_Postgres(t *testing.T) {
	ForEachEngine(t, func(t *testing.T, e Engine, db *gorm.DB) {
		require.NoError(t, db.Exec("CREATE TABLE pgtest_probe (k varchar(32) PRIMARY KEY)").Error)
		errs := Concurrently(10, func(i int) error {
			return db.Exec("INSERT INTO pgtest_probe (k) VALUES (?)", "same").Error
		})
		var ok int
		for _, err := range errs {
			if err == nil {
				ok++
			}
		}
		assert.Equal(t, 1, ok, fmt.Sprintf("%s: exactly one insert wins", e))
		assert.EqualValues(t, 0, ClusterEvents(t, db, "system.%"))
	})
}

// WarmPool leaves n connections open and idle, so a Concurrently that
// follows really runs its calls side by side; FreshConnections drops them.
func TestWarmPoolAndFreshConnections_Postgres(t *testing.T) {
	// The pool holds the concurrent calls plus spare connections for the
	// test's own queries while they wait.
	const (
		calls    = 10
		poolSize = calls + 2
	)
	db := OpenPostgres(t, poolSize)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	WarmPool(t, db, calls)
	assert.GreaterOrEqual(t, sqlDB.Stats().Idle, calls)

	// All the calls are inside the database at once: each waits until
	// every one of them has started.
	require.NoError(t, db.Exec("CREATE TABLE pgtest_arrivals (n int)").Error)
	FreshConnections(t, db)
	assert.Equal(t, 0, sqlDB.Stats().Idle)
	WarmPool(t, db, calls)
	errs := Concurrently(calls, func(i int) error {
		return Within(t, 30*time.Second, "arrival", func() error {
			if err := db.Exec("INSERT INTO pgtest_arrivals VALUES (?)", i).Error; err != nil {
				return err
			}
			for {
				var c int64
				if err := db.Table("pgtest_arrivals").Count(&c).Error; err != nil || c == calls {
					return err
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	})
	for _, err := range errs {
		assert.NoError(t, err)
	}
}

// A test that asks for more connections than its pool has, or that holds one
// WarmPool needs, is told the pool's limit instead of waiting forever.
func TestWarmPoolNamesTheLimit(t *testing.T) {
	db := OpenSQLite(t)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(2)
	require.NoError(t, warmPool(t.Context(), sqlDB, 2))
	assert.ErrorContains(t, warmPool(t.Context(), sqlDB, 3), "cannot warm 3 connections: the pool's limit is 2")

	held, err := sqlDB.Conn(t.Context())
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	err = warmPool(ctx, sqlDB, 2)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.ErrorContains(t, err, "connection 2 of 2 (the pool's limit is 2, 2 in use)")
	require.NoError(t, held.Close())
	assert.Zero(t, sqlDB.Stats().InUse, "a failed warm-up gives its connections back")
}

// When a test ends, the server has none of its connections left: not those of
// OpenPostgres, and not those of a pool that has CloseAtEnd.
func TestNoConnectionOutlivesItsTest_Postgres(t *testing.T) {
	admin := OpenPostgres(t, 2)
	u, err := url.Parse(DSN(t))
	require.NoError(t, err)
	name := fmt.Sprintf("pgtest_close_%d", time.Now().UnixNano())
	q := u.Query()
	q.Set("application_name", name)
	u.RawQuery = q.Encode()
	t.Setenv("DATABASE_URL", u.String())
	open := func() (n int, err error) {
		err = admin.Raw("SELECT COUNT(*) FROM pg_stat_activity WHERE application_name = ?", name).Scan(&n).Error
		return n, err
	}

	t.Run("test", func(t *testing.T) {
		OpenPostgres(t, 4)
		db, err := gorm.Open(postgres.Open(DSN(t)), quietConfig())
		require.NoError(t, err)
		CloseAtEnd(t, db)
		WarmPool(t, db, 3)
		n, err := open()
		require.NoError(t, err)
		require.GreaterOrEqual(t, n, 4+1)
	})
	// Postgres ends a session shortly after its client has closed it.
	require.Eventually(t, func() bool {
		n, err := open()
		return err == nil && n == 0
	}, 30*time.Second, 10*time.Millisecond, "connections are left open")
}
