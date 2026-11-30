package pgtest

import (
	"fmt"
	"testing"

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
