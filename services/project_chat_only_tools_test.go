package services

import (
	"context"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Chat-only tools in a project (midsommar-clean-znqr.292): member Apps leave
// them out, and follow a tool's access methods when they change.

func setToolAccess(t *testing.T, svc *Service, toolID uint, rest bool) {
	t.Helper()
	require.NoError(t, svc.DB.Model(&models.Tool{}).Where("id = ?", toolID).
		UpdateColumns(map[string]interface{}{"rest_access_disabled": !rest, "mcp_access_disabled": true}).Error)
}

func memberTools(t *testing.T, svc *Service, appID uint) []uint {
	t.Helper()
	_, tools := appAssetIDs(t, svc, appID)
	return tools
}

func TestMemberAppsLeaveOutChatOnlyTools(t *testing.T) {
	svc, p, appIDs, llm, tool := fanOutFixture(t, 1)
	ctx := context.Background()
	chatOnly := createTestAppToolWithPrivacy(t, svc, "Generative UI", 5)
	setToolAccess(t, svc, chatOnly.ID, false)
	set := []projects.Asset{assetOf(models.ProjectAssetLLM, llm.ID), assetOf(models.ProjectAssetTool, tool.ID), assetOf(models.ProjectAssetTool, chatOnly.ID)}
	require.NoError(t, svc.ValidateProjectAssets(ctx, 0, set), "the project may hold it")

	// An existing member.
	require.NoError(t, svc.DB.Transaction(func(tx *gorm.DB) error {
		_, err := svc.ApplyMemberAppAssets(ctx, tx, appIDs, set, 0)
		return err
	}))
	assert.Equal(t, []uint{tool.ID}, memberTools(t, svc, appIDs[0]))

	// New ones, a user and an agent.
	owner := createTestAppUser(t, svc, "new@example.test", "New")
	for _, agent := range []*projects.MemberAgent{nil, {AgentType: "coding"}} {
		app, err := svc.CreateMemberApp(ctx, projects.MemberAppSpec{ProjectID: p.ID, OwnerID: owner.ID, Name: "Apollo: New", Agent: agent, Assets: set})
		require.NoError(t, err)
		assert.Equal(t, []uint{tool.ID}, memberTools(t, svc, app.ID))
	}

	// A tool the App already holds leaves it on a sync once it is chat only.
	setToolAccess(t, svc, tool.ID, false)
	require.NoError(t, svc.SyncMemberApp(ctx, appIDs[0], projects.MemberAppSpec{ProjectID: p.ID, OwnerID: owner.ID, Name: "Apollo: M0", Assets: set}))
	assert.Empty(t, memberTools(t, svc, appIDs[0]))
}

// What the App service still refuses is a conflict with the reason, not a
// failure, and leaves no App behind.
func TestMemberAppRefusalIsAConflict(t *testing.T) {
	svc, p, appIDs, llm, _ := fanOutFixture(t, 1)
	ctx := context.Background()
	secret := createTestAppToolWithPrivacy(t, svc, "secret-tool", 90)
	owner := createTestAppUser(t, svc, "new@example.test", "New")
	var before int64
	require.NoError(t, svc.DB.Model(&models.App{}).Count(&before).Error)
	for name, tc := range map[string]struct {
		asset  projects.Asset
		reason error
	}{
		"privacy raised since": {assetOf(models.ProjectAssetTool, secret.ID), ERRPrivacyScoreMismatch},
		"plugin removed since": {projects.Asset{Type: models.ProjectAssetPluginResource, ID: "77:vectors:ns"}, projects.ErrConflict},
	} {
		t.Run(name, func(t *testing.T) {
			spec := projects.MemberAppSpec{ProjectID: p.ID, OwnerID: owner.ID, Name: "Apollo: New",
				Assets: []projects.Asset{assetOf(models.ProjectAssetLLM, llm.ID), tc.asset}}
			_, err := svc.CreateMemberApp(ctx, spec)
			assert.ErrorIs(t, err, projects.ErrConflict)
			assert.ErrorIs(t, err, tc.reason)
			err = svc.SyncMemberApp(ctx, appIDs[0], spec)
			assert.ErrorIs(t, err, projects.ErrConflict)
			assert.ErrorIs(t, err, tc.reason)
		})
	}
	var after int64
	require.NoError(t, svc.DB.Model(&models.App{}).Count(&after).Error)
	assert.Equal(t, before, after)
}

func TestMemberAppsFollowAToolsAccess(t *testing.T) {
	svc, _ := setupAppTest(t)
	memberAppsFollowAToolsAccess(t, svc)
}

func TestMemberAppsFollowAToolsAccess_Postgres(t *testing.T) {
	memberAppsFollowAToolsAccess(t, setupPostgresServiceTest(t))
}

func memberAppsFollowAToolsAccess(t *testing.T, svc *Service) {
	p, appIDs, _, tool := fanOutOn(t, svc, 4)
	db := svc.DB
	require.NoError(t, db.Create(&models.ProjectAsset{ProjectID: p.ID, AssetType: models.ProjectAssetTool, AssetID: assetOf(models.ProjectAssetTool, tool.ID).ID}).Error)
	// Members 0 active, 1 suspended, 2 pending; 3 was removed.
	for i, status := range []string{models.ProjectMemberActive, models.ProjectMemberSuspended, models.ProjectMemberPending, models.ProjectMemberRemoved} {
		id := appIDs[i]
		require.NoError(t, db.Create(&models.ProjectMember{ProjectID: p.ID, Kind: models.ProjectMemberKindAgent, Status: status, AppID: &id, JoinedAt: time.Now()}).Error)
	}
	// An ordinary App holding the tool is not the project's to change.
	var member models.App
	require.NoError(t, db.First(&member, appIDs[0]).Error)
	plain, err := svc.CreateApp("plain", "", member.UserID, nil, nil, []uint{tool.ID}, nil, nil, nil)
	require.NoError(t, err)
	require.NoError(t, db.Model(&models.App{}).Where("id = ?", appIDs[0]).UpdateColumn("guardrail_capability", "attested").Error)

	all := append([]uint{plain.ID}, appIDs...)
	past := time.Now().Add(-time.Hour)
	moved := func() (n int64) {
		require.NoError(t, db.Model(&models.App{}).Where("id IN ? AND updated_at > ?", all, past.Add(time.Minute)).Count(&n).Error)
		require.NoError(t, db.Model(&models.App{}).Where("id IN ?", all).UpdateColumn("updated_at", past).Error)
		return n
	}
	save := func(rest bool) {
		setToolAccess(t, svc, tool.ID, rest)
		stored, err := svc.GetToolByID(tool.ID)
		require.NoError(t, err)
		_, err = svc.UpdateTool(tool.ID, stored.Name, stored.Description, stored.ToolType, stored.OASSpec, stored.PrivacyScore, stored.AuthSchemaName, stored.AuthKey)
		require.NoError(t, err)
	}
	moved()

	save(false)
	for _, id := range appIDs[:3] {
		assert.Empty(t, memberTools(t, svc, id))
	}
	assert.Equal(t, []uint{tool.ID}, memberTools(t, svc, appIDs[3]), "a removed member's App waits for a rejoin")
	assert.Equal(t, []uint{tool.ID}, memberTools(t, svc, plain.ID))
	assert.EqualValues(t, 3, moved(), "the changed Apps show in pending changes")
	var first models.App
	require.NoError(t, db.First(&first, appIDs[0]).Error)
	assert.Empty(t, first.GuardrailCapability, "an attested capability does not outlive the change")

	save(false)
	assert.Zero(t, moved(), "nothing is out of line: no App changes")

	save(true)
	for _, id := range appIDs[:3] {
		assert.Equal(t, []uint{tool.ID}, memberTools(t, svc, id))
	}
	assert.EqualValues(t, 3, moved())
}
