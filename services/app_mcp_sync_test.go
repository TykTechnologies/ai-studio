package services

import (
	"context"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/tykmcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// grantSyncs records whether the App could be used at each SyncAppGrants.
type grantSyncs struct {
	tykmcp.Service
	s      *Service
	usable []bool
}

func (g *grantSyncs) SyncAppGrants(_ context.Context, appID uint) error {
	var app models.App
	if err := g.s.DB.Preload("Credential").First(&app, appID).Error; err != nil {
		return err
	}
	g.usable = append(g.usable, app.IsActive && app.Credential.Active)
	return nil
}

// Every change of whether an App may be used is followed by a sync of its
// MCP grants, once it is saved.
func TestAppAccessChanges_SyncTheMCPGrants(t *testing.T) {
	s, db := setupAppTest(t)
	owner := createTestAppUser(t, s, "owner@example.com", "Owner")
	app := &models.App{Name: "A", UserID: owner.ID}
	require.NoError(t, app.Create(db))
	require.NoError(t, app.ActivateCredential(db))
	syncs := &grantSyncs{s: s}
	s.TykMCP = syncs

	setActive := func(v bool) {
		_, err := s.SetAppActive(app.ID, v, 1)
		require.NoError(t, err)
	}
	setActive(false)
	setActive(false) // no change
	setActive(true)
	assert.Equal(t, []bool{false, true}, syncs.usable)

	syncs.usable = nil
	require.NoError(t, s.DeactivateCredential(app.CredentialID))
	require.NoError(t, s.ActivateCredential(app.CredentialID))
	cred, err := s.GetCredentialByID(app.CredentialID)
	require.NoError(t, err)
	cred.Active = false
	require.NoError(t, s.UpdateCredential(cred))
	require.NoError(t, s.ActivateCredential(app.CredentialID))
	assert.Equal(t, []bool{false, true, false, true}, syncs.usable)

	syncs.usable = nil
	_, err = s.SetUserDisabled(owner.ID+1, owner.ID, true)
	require.NoError(t, err)
	assert.Equal(t, []bool{false}, syncs.usable)

	require.NoError(t, s.ActivateCredential(app.CredentialID))
	syncs.usable = nil
	require.NoError(t, s.DeleteCredential(app.CredentialID))
	assert.Equal(t, []bool{false}, syncs.usable)

	other := &models.App{Name: "B", UserID: owner.ID}
	require.NoError(t, other.Create(db))
	require.NoError(t, other.ActivateCredential(db))
	syncs.usable = nil
	require.NoError(t, s.DeleteUser(owner))
	assert.Equal(t, []bool{false, false}, syncs.usable, "both of the owner's apps")
}
