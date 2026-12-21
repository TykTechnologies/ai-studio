package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An unknown scope is refused, never read as "both".
func TestPortalAgentApps_UnknownScope(t *testing.T) {
	db := setupTestDB(t)
	_, _, err := PortalAgentApps(db, 1, []uint{1}, PortalAgentFilter{Scope: "everyone"}, 0, 10)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "everyone")
}

// User 0 owns nothing: an App with user_id 0 is not listed as theirs.
func TestPortalAgentApps_UserZeroOwnsNothing(t *testing.T) {
	db := setupTestDB(t)
	app := &App{Name: "orphan agent", UserID: 0, Kind: AppKindAgent}
	require.NoError(t, app.Create(db))
	got, total, err := PortalAgentApps(db, 0, nil, PortalAgentFilter{}, 0, 10)
	require.NoError(t, err)
	assert.Empty(t, got)
	assert.Zero(t, total)
}
