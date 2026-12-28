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

// GetAppsLastSeen is each asked-for App's newest call at or after since, a
// proxy log or an MCP call through a Tyk Gateway; Apps with none (or only
// older ones, or only deleted logs), and Apps not asked for, are absent. A
// call to one of Studio's tools does not count.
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

	mcp := func(app uint, at time.Time) {
		id := app
		require.NoError(t, db.Create(&models.MCPCallRecord{AppID: &id, ConnectionID: 1, Timestamp: at}).Error)
	}
	mcp(1, now.Add(-2*time.Hour))    // older than App 1's newest log
	mcp(6, now.Add(-30*time.Minute)) // App 6: MCP calls only
	mcp(6, now.Add(-5*time.Hour))
	mcp(7, now.AddDate(0, 0, -100)) // App 7: only before since

	toolApp := uint(5) // App 5: calls to Studio's tools only
	require.NoError(t, db.Create(&models.ToolCallRecord{ToolID: 1, Name: "find", TimeStamp: now.Add(-time.Hour), AppID: &toolApp}).Error)

	seen, err := GetAppsLastSeen(db, []uint{1, 2, 4, 5, 6, 7}, since)
	require.NoError(t, err)
	require.Len(t, seen, 2, "only Apps 1 and 6 were seen since then: %v", seen)
	assert.True(t, now.Add(-time.Hour).Equal(seen[1]), "App 1's newest call: got %v", seen[1])
	assert.True(t, now.Add(-30*time.Minute).Equal(seen[6]), "App 6's newest MCP call: got %v", seen[6])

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
