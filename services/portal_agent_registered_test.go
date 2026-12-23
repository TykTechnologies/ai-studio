package services

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Only Studio marks an agent's registration complete: not a plugin's
// SetAppGovernanceState, and not an App's create, update or metadata patch,
// which can neither set nor remove the mark.
func TestPortalAgentRegistered_OnlyStudioWritesIt(t *testing.T) {
	svc, db := setupAppTest(t)
	user := createTestAppUser(t, svc, "owner@test.com", "Owner")
	forged := func() map[string]interface{} {
		return map[string]interface{}{"team": "ops", AppGovernanceFlagsKey: map[string]interface{}{
			PortalAgentRegisteredFlag: map[string]interface{}{"value": portalAgentRegisteredValue}}}
	}
	app, err := svc.CreateApp("bot", "", user.ID, nil, nil, nil, nil, nil, forged())
	require.NoError(t, err)
	marked := func() bool {
		t.Helper()
		var stored models.App
		require.NoError(t, db.First(&stored, app.ID).Error)
		return IsPortalAgentRegistered(&stored)
	}
	try := func(want bool) {
		t.Helper()
		require.Equal(t, want, marked())
		for _, metadata := range []map[string]interface{}{forged(), {"team": "x"}, nil} {
			_, err := svc.UpdateApp(app.ID, "bot", "", user.ID, nil, nil, nil, nil, nil, metadata)
			require.NoError(t, err)
			assert.Equal(t, want, marked(), "after an update with %v", metadata)
		}
		_, err = svc.PatchAppMetadata(app.ID, AppGovernanceFlagsKey, `{"`+PortalAgentRegisteredFlag+`":{"value":"true"}}`, false)
		assert.ErrorIs(t, err, ErrReservedAppMetadataKey)
		_, err = svc.PatchAppMetadata(app.ID, AppGovernanceFlagsKey, "", true)
		assert.ErrorIs(t, err, ErrReservedAppMetadataKey)
		inactive := false
		for _, v := range []string{"true", ""} {
			_, _, err = svc.SetAppGovernanceState(app.ID, &inactive, map[string]string{PortalAgentRegisteredFlag: v, "other": "x"}, "r", "plugin:1")
			assert.ErrorIs(t, err, ErrReservedGovernanceFlag)
		}
		assert.Equal(t, want, marked())
		got, err := svc.GetAppByID(app.ID)
		require.NoError(t, err)
		assert.True(t, got.IsActive, "a refused call changes nothing")
	}
	try(false)
	require.NoError(t, svc.MarkPortalAgentRegistered(app.ID, "registered", "portal"))
	try(true)
}

// The mark goes with the awaiting-approval flag, in the same write; other
// flags leave it alone.
func TestPortalAgentRegistered_GoesWithTheApprovalFlag(t *testing.T) {
	svc, _ := setupAppTest(t)
	user := createTestAppUser(t, svc, "owner@test.com", "Owner")
	app, err := svc.CreateApp("bot", "", user.ID, nil, nil, nil, nil, nil, nil)
	require.NoError(t, err)
	set := func(flags map[string]string) *models.App {
		t.Helper()
		got, _, err := svc.SetAppGovernanceState(app.ID, nil, flags, "r", "test")
		require.NoError(t, err)
		return got
	}
	assert.False(t, IsPortalAgentRegistered(set(map[string]string{TokenClientPendingApprovalFlag: TokenClientPendingApprovalValue})))
	require.NoError(t, svc.MarkPortalAgentRegistered(app.ID, "registered", "portal"))
	assert.True(t, IsPortalAgentRegistered(set(map[string]string{"ownerless": "x"})))
	assert.True(t, IsPortalAgentRegistered(set(map[string]string{TokenClientPendingApprovalFlag: TokenClientPendingApprovalValue})))
	cleared := map[string]string{TokenClientPendingApprovalFlag: ""}
	got := set(cleared)
	assert.False(t, IsPortalAgentRegistered(got))
	assert.Len(t, cleared, 1, "the caller's map is not changed")
	assert.Contains(t, got.Metadata[AppGovernanceFlagsKey], "ownerless")
}
