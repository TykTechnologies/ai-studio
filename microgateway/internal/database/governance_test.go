package database

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A filter stored without a mode, by the sync or by an older edge, enforces.
func TestFilterModeDefaultsToEnforce(t *testing.T) {
	db := setupTestDB(t)
	f := &Filter{Name: "f"}
	require.NoError(t, db.Create(f).Error)
	require.NoError(t, db.Migrator().DropColumn(&Filter{}, "mode"))
	require.NoError(t, Migrate(db))
	var got Filter
	require.NoError(t, db.First(&got, f.ID).Error)
	assert.Equal(t, "enforce", got.Mode)
}

// The same session id under another App or user is another session.
func TestSessionSpendKey(t *testing.T) {
	db := setupTestDB(t)
	for _, s := range []SessionSpend{{AppID: 1, UserID: 1, SessionID: "s"}, {AppID: 1, UserID: 2, SessionID: "s"}, {AppID: 2, UserID: 1, SessionID: "s"}} {
		require.NoError(t, db.Create(&s).Error)
	}
	assert.Error(t, db.Create(&SessionSpend{AppID: 1, UserID: 1, SessionID: "s"}).Error)
}
