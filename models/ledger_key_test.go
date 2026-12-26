package models_test

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func TestCurrentLedgerKey_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, engine pgtest.Engine, db *gorm.DB) {
		t.Setenv("TYK_AI_SECRET_KEY", "")
		_, _, err := models.CurrentLedgerKey(db)
		require.ErrorIs(t, err, models.ErrLedgerKeyUnusable, "a key is never stored unencrypted")
		var stored int64
		require.NoError(t, db.Model(&models.LedgerKey{}).Count(&stored).Error)
		require.Zero(t, stored)

		// Replicas that turn the ledger on together.
		t.Setenv("TYK_AI_SECRET_KEY", "ledger-test-key")
		got := make([][]byte, 8)
		var wg sync.WaitGroup
		for i := range got {
			wg.Go(func() {
				id, secret, err := models.CurrentLedgerKey(db)
				assert.NoError(t, err)
				assert.EqualValues(t, 1, id)
				got[i] = secret
			})
		}
		wg.Wait()
		assert.Len(t, got[0], contextledger.KeySize)
		assert.NotEqual(t, make([]byte, contextledger.KeySize), got[0])
		for _, secret := range got {
			assert.Equal(t, got[0], secret)
		}
		require.NoError(t, db.Model(&models.LedgerKey{}).Count(&stored).Error)
		assert.EqualValues(t, 1, stored)

		require.NoError(t, db.Create(&models.LedgerKey{ID: 2, SecretEncrypted: "not a key", CreatedAt: time.Now()}).Error)
		keys, err := models.LedgerKeys(db)
		require.NoError(t, err)
		want, err := contextledger.NewKey(1, got[0])
		require.NoError(t, err)
		assert.Equal(t, map[int32]*contextledger.Key{1: want}, keys, "without one that is not usable")
	})
}
