package models_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	buildWait = 30 * time.Second
	buildPoll = 10 * time.Millisecond
)

var partitionedIndex = models.ConcurrentIndex{Name: "idx_parted_window", On: "ON parted (time_stamp, code) WHERE code > 0"}

// openPartitioned is a database with a table "parted" of two months and a
// DEFAULT partition, with rows in each.
func openPartitioned(t *testing.T) *gorm.DB {
	t.Helper()
	db := pgtest.OpenPostgres(t, 6)
	for _, sql := range []string{
		"CREATE TABLE parted (id bigserial, time_stamp timestamptz, code int) PARTITION BY RANGE (time_stamp)",
		"CREATE TABLE parted_p202701 PARTITION OF parted FOR VALUES FROM ('2027-01-01 00:00+00') TO ('2027-02-01 00:00+00')",
		"CREATE TABLE parted_p202702 PARTITION OF parted FOR VALUES FROM ('2027-02-01 00:00+00') TO ('2027-03-01 00:00+00')",
		"CREATE TABLE parted_default PARTITION OF parted DEFAULT",
		"INSERT INTO parted (time_stamp, code) SELECT '2027-01-01'::timestamptz + g * interval '1 day', g FROM generate_series(1, 90) g",
	} {
		require.NoError(t, db.Exec(sql).Error, sql)
	}
	return db
}

// assertPartitionedIndex checks the index is valid on the parent and on n
// partitions, and that nothing else is indexed.
func assertPartitionedIndex(t *testing.T, db *gorm.DB, n int) {
	t.Helper()
	var parentValid bool
	require.NoError(t, db.Raw("SELECT indisvalid FROM pg_index WHERE indexrelid = to_regclass(?)", partitionedIndex.Name).Scan(&parentValid).Error)
	assert.True(t, parentValid, "valid on the parent")
	var children []struct {
		Partition string
		Valid     bool
		Attached  bool
	}
	require.NoError(t, db.Raw(`SELECT x.indrelid::regclass::text AS partition, x.indisvalid AS valid,
		EXISTS (SELECT 1 FROM pg_inherits a WHERE a.inhrelid = x.indexrelid AND a.inhparent = to_regclass(?)) AS attached
		FROM pg_inherits i JOIN pg_index x ON x.indrelid = i.inhrelid
		WHERE i.inhparent = 'parted'::regclass`, partitionedIndex.Name).Scan(&children).Error)
	assert.Len(t, children, n, "one index a partition: %v", children)
	for _, c := range children {
		assert.True(t, c.Valid, c.Partition)
		assert.True(t, c.Attached, c.Partition)
	}
}

func ensurePartitioned(ctx context.Context, db *gorm.DB) error {
	return models.EnsureConcurrentIndex(ctx, db, partitionedIndex)
}

func TestConcurrentIndex_PartitionedParent_Postgres(t *testing.T) {
	ctx := context.Background()

	t.Run("built on the parent and every partition, once", func(t *testing.T) {
		db := openPartitioned(t)
		require.NoError(t, ensurePartitioned(ctx, db))
		assertPartitionedIndex(t, db, 3)
		oid := func() (n int64) {
			require.NoError(t, db.Raw("SELECT to_regclass(?)::oid", partitionedIndex.Name).Scan(&n).Error)
			return n
		}
		before := oid()
		require.NoError(t, ensurePartitioned(ctx, db))
		assert.Equal(t, before, oid(), "a later start leaves it alone")

		// A partition added later gets the index from the parent.
		require.NoError(t, db.Exec("CREATE TABLE parted_p202801 (LIKE parted INCLUDING ALL)").Error)
		require.NoError(t, db.Exec("ALTER TABLE parted ATTACH PARTITION parted_p202801 FOR VALUES FROM ('2028-01-01 00:00+00') TO ('2028-02-01 00:00+00')").Error)
		assertPartitionedIndex(t, db, 4)
	})

	t.Run("no partitions yet", func(t *testing.T) {
		db := openPartitioned(t)
		require.NoError(t, db.Exec("DROP TABLE parted_p202701, parted_p202702, parted_default").Error)
		require.NoError(t, ensurePartitioned(ctx, db))
		assertPartitionedIndex(t, db, 0)
	})

	t.Run("an interrupted build finishes, with writes going on", func(t *testing.T) {
		db := openPartitioned(t)
		// A writer in February holds that partition's build up.
		tx := db.Begin()
		require.NoError(t, tx.Error)
		t.Cleanup(func() { tx.Rollback() })
		require.NoError(t, tx.Exec("INSERT INTO parted_p202702 (time_stamp, code) VALUES ('2027-02-02 00:00+00', 1)").Error)

		buildCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- ensurePartitioned(buildCtx, db) }()
		invalid := func() (n int64) {
			require.NoError(t, db.Raw(`SELECT count(*) FROM pg_index WHERE indrelid = 'parted_p202702'::regclass AND NOT indisvalid`).Scan(&n).Error)
			return n
		}
		require.Eventually(t, func() bool { return invalid() == 1 }, buildWait, buildPoll, "February's build waits for the writer")
		require.NoError(t, db.Exec("INSERT INTO parted (time_stamp, code) VALUES ('2027-02-03 00:00+00', 1), ('2027-01-03 00:00+00', 1)").Error, "the table takes writes during the build")
		cancel()
		require.NoError(t, <-done, "stopping is not an error")
		require.NoError(t, tx.Commit().Error)

		// The cancelled backend can outlive the client's cancel for a moment;
		// until it has gone its build is another session's.
		require.Eventually(t, func() bool {
			var n int64
			return db.Raw("SELECT count(*) FROM pg_stat_progress_create_index WHERE relid = 'parted_p202702'::regclass").Scan(&n).Error == nil && n == 0
		}, buildWait, buildPoll)
		require.EqualValues(t, 1, invalid(), "the interrupted build left its index behind")
		require.NoError(t, ensurePartitioned(ctx, db))
		assertPartitionedIndex(t, db, 3)
	})

	t.Run("stopped between building a partition's index and attaching it", func(t *testing.T) {
		db := openPartitioned(t)
		require.NoError(t, db.Exec("CREATE INDEX "+partitionedIndex.Name+" ON ONLY parted (time_stamp, code) WHERE code > 0").Error)
		var oid uint32
		require.NoError(t, db.Raw("SELECT 'parted_p202701'::regclass::oid").Scan(&oid).Error)
		require.NoError(t, db.Exec(fmt.Sprintf("CREATE INDEX %s_%d ON parted_p202701 (time_stamp, code) WHERE code > 0", partitionedIndex.Name, oid)).Error)
		require.NoError(t, ensurePartitioned(ctx, db))
		assertPartitionedIndex(t, db, 3) // not built twice
	})

	t.Run("the partition left to build is dropped", func(t *testing.T) {
		db := openPartitioned(t)
		require.NoError(t, db.Exec("CREATE INDEX "+partitionedIndex.Name+" ON ONLY parted (time_stamp, code) WHERE code > 0").Error)
		for _, p := range []string{"parted_p202701", "parted_default"} {
			require.NoError(t, db.Exec("CREATE INDEX "+p+"_w ON "+p+" (time_stamp, code) WHERE code > 0").Error)
			require.NoError(t, db.Exec("ALTER INDEX "+partitionedIndex.Name+" ATTACH PARTITION "+p+"_w").Error)
		}
		require.NoError(t, db.Exec("DROP TABLE parted_p202702").Error)
		require.NoError(t, ensurePartitioned(ctx, db))
		assertPartitionedIndex(t, db, 2)
	})
}
