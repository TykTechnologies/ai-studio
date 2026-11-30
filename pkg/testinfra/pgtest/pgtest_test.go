package pgtest

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
