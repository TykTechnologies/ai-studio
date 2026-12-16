package analytics

import (
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GetAppsLastSeen is one grouped query: each asked-for App's newest proxy
// log at or after since; Apps with none (or only older ones, or only
// deleted ones), and Apps not asked for, are absent.
func runAppsLastSeenSuite(t *testing.T, db *gorm.DB) {
	require.NoError(t, models.InitModels(db))
	require.NoError(t, Migrate(db))
	now := time.Now().UTC().Truncate(time.Second)
	since := now.AddDate(0, 0, -90)
	log := func(app uint, at time.Time) *models.ProxyLog {
		l := &models.ProxyLog{AppID: app, TimeStamp: at, ResponseCode: 200}
		require.NoError(t, db.Create(l).Error)
		return l
	}
	log(1, now.Add(-48*time.Hour))
	log(1, now.Add(-time.Hour)) // newest for App 1
	log(1, now.AddDate(0, 0, -120))
	log(2, now.AddDate(0, 0, -100)) // App 2: only before since
	log(3, now.Add(-2*time.Hour))   // App 3: not asked for
	gone := log(4, now.Add(-3*time.Hour))
	require.NoError(t, db.Delete(gone).Error) // App 4: its only log deleted

	seen, err := GetAppsLastSeen(db, []uint{1, 2, 4, 5}, since)
	require.NoError(t, err)
	require.Len(t, seen, 1, "only App 1 was seen since then: %v", seen)
	assert.True(t, now.Add(-time.Hour).Equal(seen[1]), "App 1's newest log: got %v", seen[1])

	empty, err := GetAppsLastSeen(db, nil, since)
	require.NoError(t, err)
	assert.Empty(t, empty)
}

func TestGetAppsLastSeen_SQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	runAppsLastSeenSuite(t, db)
}

func TestGetAppsLastSeen_Postgres(t *testing.T) {
	runAppsLastSeenSuite(t, postgresSchemaDB(t))
}
