package models_test

import (
	"context"
	"database/sql/driver"
	"fmt"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	gormlogger "github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
)

func ledgerRows(at time.Time, blocks int) *models.LedgerCallRows {
	c := &models.LedgerCallRows{Call: ledgerCall(at)}
	for i := range blocks {
		c.Blocks = append(c.Blocks, &models.LedgerBlock{CallID: c.Call.CallID, CalledAt: at, Part: contextledger.PartInput, Ordinal: i,
			Kind: contextledger.KindText, Role: contextledger.RoleUser, Fingerprint: hash('f'), ChainHash: hash('c'), Bytes: 4, Tokens: 1,
			CategoryID: contextledger.CategoryUserInput, Source: contextledger.SourceRule})
	}
	return c
}

// A call the database refuses is left out with its blocks: one of a day whose
// partition is gone or was never made, one that is already there, or one with a
// block it does not take. The others are stored with all their blocks, and so is
// what else the transaction writes.
func TestStoreLedgerCalls_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		now := time.Now().UTC().Truncate(time.Microsecond)
		want := 3
		if e == pgtest.Postgres {
			ledgerPartitions(t, db)
		} else {
			want = 5 // no partitions: any day has a place
		}
		require.NoError(t, db.AutoMigrate(&models.EdgeAnalyticsBatch{}))
		there := ledgerRows(now, 1)
		refused, why, err := models.StoreLedgerCalls(db, []*models.LedgerCallRows{there})
		require.NoError(t, err)
		require.NoError(t, why)
		require.Zero(t, refused)

		old := now.AddDate(0, 0, -40)
		again := ledgerRows(now, 2)
		again.Call.CallID, again.Blocks[0].CallID, again.Blocks[1].CallID = there.Call.CallID, there.Call.CallID, there.Call.CallID
		first, badBlock := ledgerRows(now, 2), ledgerRows(now, 3)
		badBlock.Blocks[2].Ordinal = 1 // there already
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			require.NoError(t, tx.Create(&models.EdgeAnalyticsBatch{Key: "k", AppliedAt: now}).Error)
			refused, why, err = models.StoreLedgerCalls(tx, []*models.LedgerCallRows{
				first, again, badBlock, ledgerRows(old, 1), ledgerRows(old, 1), ledgerRows(now, 0)})
			return err
		}))
		assert.Error(t, why)
		assert.Equal(t, 7-want, refused)

		for name, c := range map[string]struct {
			rows          *models.LedgerCallRows
			calls, blocks int64
		}{"stored": {first, 1, 2}, "already there": {there, 1, 1}, "bad block": {badBlock, 0, 0}} {
			var calls, blocks int64
			require.NoError(t, db.Model(&models.LedgerCall{}).Where("call_id = ?", c.rows.Call.CallID).Count(&calls).Error)
			require.NoError(t, db.Model(&models.LedgerBlock{}).Where("call_id = ?", c.rows.Call.CallID).Count(&blocks).Error)
			assert.Equal(t, []int64{c.calls, c.blocks}, []int64{calls, blocks}, name)
		}
		var calls, orphans, batches int64
		require.NoError(t, db.Model(&models.LedgerCall{}).Count(&calls).Error)
		assert.EqualValues(t, want, calls)
		require.NoError(t, db.Raw(`SELECT COUNT(*) FROM ledger_blocks b WHERE NOT EXISTS
			(SELECT 1 FROM ledger_calls c WHERE c.call_id = b.call_id AND c.called_at = b.called_at)`).Scan(&orphans).Error)
		assert.Zero(t, orphans)
		require.NoError(t, db.Model(&models.EdgeAnalyticsBatch{}).Count(&batches).Error)
		assert.EqualValues(t, 1, batches)
	})
}

// An error that is not about the rows, here a timeout while another session
// locks the blocks' table, fails the transaction: neither its key nor a call is
// stored, and the same batch is stored once when it comes again.
func TestStoreLedgerCalls_TimeoutKeepsNothing_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, pgtest.MaxConns)
	ledgerPartitions(t, db)
	require.NoError(t, db.AutoMigrate(&models.EdgeAnalyticsBatch{}))
	now := time.Now().UTC().Truncate(time.Microsecond)
	count := func() (n [3]int64) {
		for i, m := range []any{&models.LedgerCall{}, &models.LedgerBlock{}, &models.EdgeAnalyticsBatch{}} {
			require.NoError(t, db.Model(m).Count(&n[i]).Error)
		}
		return n
	}
	there := ledgerRows(now, 0)
	_, _, err := models.StoreLedgerCalls(db, []*models.LedgerCallRows{there})
	require.NoError(t, err)
	again := ledgerRows(now, 0)
	again.Call.CallID = there.Call.CallID

	want := [3]int64{1, 0, 0}
	for _, tc := range []struct {
		setting, code string
		calls         []*models.LedgerCallRows
		refused       int
	}{
		{"lock_timeout", "55P03", []*models.LedgerCallRows{ledgerRows(now, 2), ledgerRows(now, 1)}, 0},
		{"statement_timeout", "57014", []*models.LedgerCallRows{ledgerRows(now, 2), ledgerRows(now, 1)}, 0},
		// The call that is there already sends the others in one by one.
		{"lock_timeout", "55P03", []*models.LedgerCallRows{ledgerRows(now, 2), again, ledgerRows(now, 1)}, 1},
	} {
		key := tc.setting + strconv.Itoa(tc.refused)
		store := func() (claimed bool, refused int, err error) {
			err = db.Transaction(func(tx *gorm.DB) error {
				require.NoError(t, tx.Exec("SET LOCAL "+tc.setting+" = '300ms'").Error)
				var err error
				if claimed, err = models.ClaimEdgeAnalyticsBatch(tx, key, "edge-1", now); err != nil || !claimed {
					return err
				}
				refused, _, err = models.StoreLedgerCalls(tx, tc.calls)
				return err
			})
			return claimed, refused, err
		}
		lock := db.Begin()
		require.NoError(t, lock.Exec("LOCK TABLE ledger_blocks IN SHARE MODE").Error)
		_, _, err := store()
		require.NoError(t, lock.Rollback().Error)
		var pg *pgconn.PgError
		require.ErrorAs(t, err, &pg)
		assert.Equal(t, tc.code, pg.Code)
		assert.Equal(t, want, count(), "nothing of the batch is stored")

		claimed, refused, err := store()
		require.NoError(t, err)
		assert.True(t, claimed)
		assert.Equal(t, tc.refused, refused)
		want[0], want[1], want[2] = want[0]+2, want[1]+3, want[2]+1
		assert.Equal(t, want, count())
		claimed, _, err = store()
		require.NoError(t, err)
		assert.False(t, claimed)
		assert.Equal(t, want, count(), "a repeat stores nothing")
	}
}

// Only errors about the rows themselves refuse them.
func TestRefusesData_SQLite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	open := func(translate bool) *gorm.DB {
		db, err := gorm.Open(sqlite.Open(path+"?_busy_timeout=0&_foreign_keys=1"), &gorm.Config{TranslateError: translate, Logger: gormlogger.Discard})
		require.NoError(t, err)
		pool, err := db.DB()
		require.NoError(t, err)
		pool.SetMaxOpenConns(1)
		t.Cleanup(func() { pool.Close() })
		return db
	}
	db, other := open(false), open(false)
	for _, sql := range []string{"CREATE TABLE a (id INTEGER PRIMARY KEY, n INTEGER NOT NULL CHECK (n > 0))", "CREATE TABLE b (a INTEGER REFERENCES a (id))", "INSERT INTO a VALUES (1, 1)"} {
		require.NoError(t, db.Exec(sql).Error)
	}
	for _, d := range []*gorm.DB{db, open(true)} {
		for name, sql := range map[string]string{
			"unique": "INSERT INTO a VALUES (1, 1)", "not null": "INSERT INTO a VALUES (2, NULL)", "check": "INSERT INTO a VALUES (2, 0)",
			"foreign key": "INSERT INTO b VALUES (9)", "type": "INSERT INTO a VALUES ('x', 1)", "too big": "INSERT INTO a VALUES (2, zeroblob(2000000000))",
		} {
			err := d.Exec(sql).Error
			require.Error(t, err, name)
			assert.True(t, models.RefusesData(err), "%s: %v", name, err)
			assert.True(t, models.RefusesData(fmt.Errorf("storing: %w", err)), name)
			assert.False(t, models.DatabaseFault(err), name)
		}
	}

	refuses := func(name, contains string, err error) {
		t.Helper()
		require.ErrorContains(t, err, contains, name)
		assert.False(t, models.RefusesData(err), "%s: %v", name, err)
		assert.Equal(t, name != "canceled" && name != "connection", models.DatabaseFault(err), "%s: %v", name, err)
	}
	require.NoError(t, other.Exec("BEGIN IMMEDIATE").Error)
	refuses("busy", "database is locked", db.Exec("INSERT INTO a VALUES (3, 1)").Error)
	require.NoError(t, other.Exec("ROLLBACK").Error)
	require.NoError(t, db.Exec("PRAGMA max_page_count = 1").Error)
	refuses("full", "full", db.Exec("CREATE TABLE c AS SELECT zeroblob(100000)").Error)
	refuses("statement", "no such table", db.Exec("INSERT INTO missing VALUES (1)").Error)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	refuses("canceled", "canceled", db.WithContext(ctx).Exec("INSERT INTO a VALUES (4, 1)").Error)
	refuses("connection", "bad connection", driver.ErrBadConn)
	assert.False(t, models.DatabaseFault(nil))
}
