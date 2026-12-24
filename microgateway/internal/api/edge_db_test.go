package api

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// openEdgeDB opens an empty database the way the gateway does (Connect): in
// a file, so that a write in the background locks no table that a test reads
// or writes, and with the callbacks registered before the first of them.
func openEdgeDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := database.Connect(database.DatabaseConfig{Type: "sqlite", DSN: "file:" + filepath.Join(t.TempDir(), "edge.db") + "?mode=rwc",
		MaxOpenConns: 10, MaxIdleConns: 5, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close(db) })
	require.NoError(t, database.Migrate(db))
	return db
}
