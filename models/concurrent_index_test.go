package models_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// windowIndexDef is the index's definition as the database reports it, or
// "" when it does not exist; valid is false for a Postgres build that did
// not finish.
func windowIndexDef(t *testing.T, db *gorm.DB) (def string, valid bool) {
	t.Helper()
	if db.Dialector.Name() != "postgres" {
		var sql []string
		require.NoError(t, db.Raw("SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ?", models.ProxyLogWindowIndex).Scan(&sql).Error)
		if len(sql) == 0 {
			return "", false
		}
		return sql[0], true
	}
	var rows []struct {
		Def   string
		Valid bool
	}
	require.NoError(t, db.Raw(`SELECT pg_get_indexdef(i.indexrelid) AS def, i.indisvalid AS valid
		FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relname = ? AND n.nspname = current_schema()`, models.ProxyLogWindowIndex).Scan(&rows).Error)
	if len(rows) == 0 {
		return "", false
	}
	return rows[0].Def, rows[0].Valid
}

func assertWindowIndex(t *testing.T, db *gorm.DB) {
	t.Helper()
	def, valid := windowIndexDef(t, db)
	require.True(t, valid, "the index exists and is valid: %q", def)
	norm := strings.ToLower(strings.Join(strings.Fields(def), " "))
	assert.Contains(t, norm, "proxy_logs")
	assert.Regexp(t, `\(\s*"?time_stamp"?\s*,\s*"?response_code"?\s*\)`, norm)
	assert.Regexp(t, `where \(*"?deleted_at"? is null\)*`, norm)
}

// The window index is created on both engines, and running the migrations
// and the ensure step again (every start) neither drops nor duplicates it:
// AutoMigrate leaves indexes it does not declare alone.
func TestProxyLogWindowIndex_CreatedAndKeptAcrossStarts(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
		require.NoError(t, models.EnsureConcurrentIndexes(context.Background(), db))
		assertWindowIndex(t, db)
		before, _ := windowIndexDef(t, db)

		var oid1, oid2 int64
		if db.Dialector.Name() == "postgres" {
			require.NoError(t, db.Raw("SELECT to_regclass(?)::oid", models.ProxyLogWindowIndex).Scan(&oid1).Error)
		}
		// A second start.
		require.NoError(t, models.InitModels(db))
		require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
		require.NoError(t, models.EnsureConcurrentIndexes(context.Background(), db))
		after, _ := windowIndexDef(t, db)
		assert.Equal(t, before, after)
		if db.Dialector.Name() == "postgres" {
			require.NoError(t, db.Raw("SELECT to_regclass(?)::oid", models.ProxyLogWindowIndex).Scan(&oid2).Error)
			assert.Equal(t, oid1, oid2, "the index was not dropped and rebuilt")
		}
	})
}

// On Postgres the compliance counts over a window (total, 401, 5xx, as gorm
// writes them with deleted_at IS NULL) can be answered from the index
// without reading table rows.
func TestProxyLogWindowIndex_CountsUseIt(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	require.NoError(t, models.EnsureConcurrentIndexes(context.Background(), db))
	require.NoError(t, db.Exec(`INSERT INTO proxy_logs (created_at, updated_at, time_stamp, response_code)
		SELECT now(), now(), now() - (g % 4800) * interval '1 hour', (ARRAY[200, 200, 200, 401, 500, 503])[1 + g % 6]
		FROM generate_series(1, 20000) g`).Error)
	require.NoError(t, db.Exec("VACUUM ANALYZE proxy_logs").Error)

	from, to := time.Now().Add(-30*24*time.Hour), time.Now()
	queries := map[string]*gorm.DB{
		"total": db.Model(&models.ProxyLog{}).Where("time_stamp >= ? AND time_stamp < ?", from, to),
		"401":   db.Model(&models.ProxyLog{}).Where("time_stamp >= ? AND time_stamp < ? AND response_code = ?", from, to, 401),
		"5xx":   db.Model(&models.ProxyLog{}).Where("time_stamp >= ? AND time_stamp < ? AND response_code >= ? AND response_code <= ?", from, to, 500, 599),
	}
	for name, q := range queries {
		stmt := q.Session(&gorm.Session{DryRun: true}).Select("COUNT(*)").Find(&[]int64{}).Statement
		require.Contains(t, stmt.SQL.String(), "deleted_at", "gorm adds the soft-delete filter")
		// The planner's choice on this small table is not the point (it
		// can prefer a sequential scan when the window holds most rows):
		// with table scans off, the index must answer the count alone.
		var plan []string
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("SET LOCAL enable_seqscan = off").Error; err != nil {
				return err
			}
			if err := tx.Exec("SET LOCAL enable_bitmapscan = off").Error; err != nil {
				return err
			}
			return tx.Raw("EXPLAIN "+stmt.SQL.String(), stmt.Vars...).Scan(&plan).Error
		}))
		text := strings.Join(plan, "\n")
		assert.Contains(t, text, "Index Only Scan using "+models.ProxyLogWindowIndex, "%s count:\n%s", name, text)
	}
}

// A build that did not finish leaves an INVALID index; the next start drops
// it and builds it again.
func TestProxyLogWindowIndex_RebuildsAnInvalidIndex(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	// A concurrent unique build over duplicate values fails and leaves an
	// invalid index of that name behind, as an interrupted build does.
	require.NoError(t, db.Exec(`INSERT INTO proxy_logs (created_at, updated_at, time_stamp, response_code)
		VALUES (now(), now(), now(), 200), (now(), now(), now(), 200)`).Error)
	require.Error(t, db.Exec("CREATE UNIQUE INDEX CONCURRENTLY "+models.ProxyLogWindowIndex+" ON proxy_logs (response_code)").Error)
	def, valid := windowIndexDef(t, db)
	require.NotEmpty(t, def)
	require.False(t, valid)

	require.NoError(t, models.EnsureConcurrentIndexes(context.Background(), db))
	assertWindowIndex(t, db)
}

// The concurrent build lets proxy_logs take writes while it runs, and an
// instance starting meanwhile leaves the build to the instance running it.
func TestProxyLogWindowIndex_BuildDoesNotBlockWrites(t *testing.T) {
	db := pgtest.OpenPostgres(t, 6)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	// Enough rows that the build takes a moment.
	require.NoError(t, db.Exec(`INSERT INTO proxy_logs (created_at, updated_at, time_stamp, response_code)
		SELECT now(), now(), now() - g * interval '1 second', 200 FROM generate_series(1, 800000) g`).Error)

	var wg sync.WaitGroup
	wg.Add(1)
	var buildErr error
	go func() {
		defer wg.Done()
		buildErr = models.EnsureConcurrentIndexes(context.Background(), db)
	}()

	// Wait for the build to start.
	deadline := time.Now().Add(30 * time.Second)
	building := false
	for time.Now().Before(deadline) {
		require.NoError(t, db.Raw(`SELECT EXISTS (SELECT 1 FROM pg_stat_progress_create_index
			WHERE relid = to_regclass('proxy_logs'))`).Scan(&building).Error)
		if building {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	require.True(t, building, "the build started")

	// A write goes through while the build runs.
	insertCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	require.NoError(t, db.WithContext(insertCtx).Exec(`INSERT INTO proxy_logs (created_at, updated_at, time_stamp, response_code)
		VALUES (now(), now(), now(), 401)`).Error, "proxy_logs takes writes during the build")

	// Another instance starting now leaves the index to this build.
	require.NoError(t, models.EnsureConcurrentIndexes(context.Background(), db))

	wg.Wait()
	require.NoError(t, buildErr)
	assertWindowIndex(t, db)
}

// Cancelling the build (Studio stopping) is not an error; the index it
// leaves is built again on the next start.
func TestProxyLogWindowIndex_CancelledBuild(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	require.NoError(t, db.Exec(`INSERT INTO proxy_logs (created_at, updated_at, time_stamp, response_code)
		SELECT now(), now(), now() - g * interval '1 second', 200 FROM generate_series(1, 800000) g`).Error)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- models.EnsureConcurrentIndexes(ctx, db) }()
	deadline := time.Now().Add(30 * time.Second)
	for building := false; !building && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		require.NoError(t, db.Raw(`SELECT EXISTS (SELECT 1 FROM pg_stat_progress_create_index
			WHERE relid = to_regclass('proxy_logs'))`).Scan(&building).Error)
	}
	cancel()
	require.NoError(t, <-done)
	// The cancelled backend has gone (it would otherwise look like another
	// instance's build).
	require.Eventually(t, func() bool {
		var n int
		db.Raw(`SELECT COUNT(*) FROM pg_stat_progress_create_index WHERE relid = to_regclass('proxy_logs')`).Scan(&n)
		return n == 0
	}, 10*time.Second, 20*time.Millisecond)
	_, valid := windowIndexDef(t, db)
	require.False(t, valid, "the cancelled build left no usable index")

	require.NoError(t, models.EnsureConcurrentIndexes(context.Background(), db))
	assertWindowIndex(t, db)
}
