package models_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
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
		refused, err := models.StoreLedgerCalls(db, []*models.LedgerCallRows{there})
		require.NoError(t, err)
		require.Zero(t, refused)

		old := now.AddDate(0, 0, -40)
		again := ledgerRows(now, 2)
		again.Call.CallID, again.Blocks[0].CallID, again.Blocks[1].CallID = there.Call.CallID, there.Call.CallID, there.Call.CallID
		first, badBlock := ledgerRows(now, 2), ledgerRows(now, 3)
		badBlock.Blocks[2].Ordinal = 1 // there already
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			require.NoError(t, tx.Create(&models.EdgeAnalyticsBatch{Key: "k", AppliedAt: now}).Error)
			refused, err = models.StoreLedgerCalls(tx, []*models.LedgerCallRows{
				first, again, badBlock, ledgerRows(old, 1), ledgerRows(old, 1), ledgerRows(now, 0)})
			return nil
		}))
		assert.Error(t, err)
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
