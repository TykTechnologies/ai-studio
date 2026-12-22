package services

import (
	"context"
	"fmt"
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
	gone := map[string]projects.Asset{}
	deleted := createTestAppToolWithPrivacy(t, svc, "gone-tool", 5)
	require.NoError(t, svc.DeleteTool(deleted.ID))
	gone[models.ProjectAssetTool] = assetOf(models.ProjectAssetTool, deleted.ID)
	for _, typ := range []string{models.ProjectAssetLLM, models.ProjectAssetDatasource, models.ProjectAssetMCPServer, models.ProjectAssetModelRouter, models.ProjectAssetSemanticRouter} {
		gone[typ] = assetOf(typ, 9999)
	}
	for typ, a := range gone {
		for _, err := range []error{
			func() error {
				_, err := svc.CreateMemberApp(ctx, projects.MemberAppSpec{ProjectID: p.ID, OwnerID: owner.ID, Name: "Apollo: New",
					Assets: []projects.Asset{assetOf(models.ProjectAssetLLM, llm.ID), a}})
				return err
			}(),
			svc.SyncMemberApp(ctx, appIDs[0], projects.MemberAppSpec{ProjectID: p.ID, OwnerID: owner.ID, Name: "Apollo: New",
				Assets: []projects.Asset{assetOf(models.ProjectAssetLLM, llm.ID), a}}),
		} {
			assert.ErrorIs(t, err, projects.ErrConflict, typ)
			assert.ErrorContains(t, err, typ+" "+a.ID+" no longer exists")
		}
	}
	assert.ErrorIs(t, memberAppRefusal(ErrModelRouterNotVisible), projects.ErrConflict)
	assert.ErrorIs(t, memberAppRefusal(ErrSemanticRouterNotVisible), projects.ErrConflict)
	var before int64
	require.NoError(t, svc.DB.Model(&models.App{}).Count(&before).Error)
	for name, tc := range map[string]struct {
		asset  projects.Asset
		reason error
		says   string
	}{
		"privacy raised since": {assetOf(models.ProjectAssetTool, secret.ID), ERRPrivacyScoreMismatch, "secret-tool"},
		"plugin removed since": {projects.Asset{Type: models.ProjectAssetPluginResource, ID: "77:vectors:ns"}, projects.ErrConflict, `resource type "vectors" of plugin 77 no longer exists`},
	} {
		t.Run(name, func(t *testing.T) {
			spec := projects.MemberAppSpec{ProjectID: p.ID, OwnerID: owner.ID, Name: "Apollo: New",
				Assets: []projects.Asset{assetOf(models.ProjectAssetLLM, llm.ID), tc.asset}}
			_, err := svc.CreateMemberApp(ctx, spec)
			for _, err := range []error{err, svc.SyncMemberApp(ctx, appIDs[0], spec)} {
				assert.ErrorIs(t, err, projects.ErrConflict)
				assert.ErrorIs(t, err, tc.reason)
				assert.ErrorContains(t, err, tc.says)
			}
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

// chatOnlyMember is a project with an LLM (privacy score 10) and a chat-only
// tool (5), whose one member App holds the LLM.
func chatOnlyMember(t *testing.T, svc *Service) (appID uint, tool *models.Tool) {
	t.Helper()
	p, appIDs, llm, tool := fanOutOn(t, svc, 1)
	for _, a := range []projects.Asset{assetOf(models.ProjectAssetLLM, llm.ID), assetOf(models.ProjectAssetTool, tool.ID)} {
		require.NoError(t, svc.DB.Create(&models.ProjectAsset{ProjectID: p.ID, AssetType: a.Type, AssetID: a.ID}).Error)
	}
	require.NoError(t, svc.DB.Create(&models.ProjectMember{ProjectID: p.ID, Kind: models.ProjectMemberKindAgent,
		Status: models.ProjectMemberActive, AppID: &appIDs[0], JoinedAt: time.Now()}).Error)
	setToolAccess(t, svc, tool.ID, false)
	svc.ToolUpdated(context.Background(), tool.ID, 0)
	require.Empty(t, memberTools(t, svc, appIDs[0]))
	return appIDs[0], tool
}

// An update that turns access on and raises the privacy score above the
// provider's grants existing members nothing, as a new member is refused
// (znqr.334).
func TestToolAccessOnIsCheckedForExistingMembers(t *testing.T) {
	svc, _ := setupAppTest(t)
	toolAccessOnIsChecked(t, svc)
}

func TestToolAccessOnIsCheckedForExistingMembers_Postgres(t *testing.T) {
	toolAccessOnIsChecked(t, setupPostgresServiceTest(t))
}

func toolAccessOnIsChecked(t *testing.T, svc *Service) {
	appID, tool := chatOnlyMember(t, svc)
	save := func(rest bool, score int) {
		setToolAccess(t, svc, tool.ID, rest)
		stored, err := svc.GetToolByID(tool.ID)
		require.NoError(t, err)
		_, err = svc.UpdateTool(tool.ID, stored.Name, stored.Description, stored.ToolType, stored.OASSpec, score, stored.AuthSchemaName, stored.AuthKey)
		require.NoError(t, err)
	}
	save(true, 90)
	assert.Empty(t, memberTools(t, svc, appID))
	assert.ErrorIs(t, svc.syncMemberAppTool(context.Background(), tool.ID, 0), projects.ErrValidation, "logged with the reason")

	save(true, 5)
	assert.Equal(t, []uint{tool.ID}, memberTools(t, svc, appID), "granted once the set passes")

	save(false, 90)
	assert.Empty(t, memberTools(t, svc, appID), "a removal needs no check")

	// Another chat-only tool, which no member gets, is not in the way.
	var app models.App
	require.NoError(t, svc.DB.First(&app, appID).Error)
	other := createTestAppToolWithPrivacy(t, svc, "chat-only "+tool.Name, 90)
	setToolAccess(t, svc, other.ID, false)
	require.NoError(t, svc.DB.Create(&models.ProjectAsset{ProjectID: *app.ProjectID, AssetType: models.ProjectAssetTool,
		AssetID: assetOf(models.ProjectAssetTool, other.ID).ID}).Error)
	save(true, 5)
	assert.Equal(t, []uint{tool.ID}, memberTools(t, svc, appID))

	// Nor is a deleted one, which the project keeps.
	save(false, 5)
	gone := createTestAppToolWithPrivacy(t, svc, "gone "+tool.Name, 5)
	require.NoError(t, svc.DB.Create(&models.ProjectAsset{ProjectID: *app.ProjectID, AssetType: models.ProjectAssetTool,
		AssetID: assetOf(models.ProjectAssetTool, gone.ID).ID}).Error)
	require.NoError(t, svc.DeleteTool(gone.ID))
	save(true, 5)
	assert.Equal(t, []uint{tool.ID}, memberTools(t, svc, appID))
}

// A privacy score raised between the check and the grant refuses the grant:
// the update that raised it would not take the tool away again.
func TestToolAccessOnIsCheckedUnderTheLock(t *testing.T) {
	svc, _ := setupAppTest(t)
	toolAccessOnUnderTheLock(t, svc)
}

func TestToolAccessOnIsCheckedUnderTheLock_Postgres(t *testing.T) {
	toolAccessOnUnderTheLock(t, setupPostgresServiceTest(t))
}

func toolAccessOnUnderTheLock(t *testing.T, svc *Service) {
	appID, tool := chatOnlyMember(t, svc)
	setToolAccess(t, svc, tool.ID, true)
	raised := false
	require.NoError(t, svc.DB.Callback().Query().Before("gorm:query").Register("test:raise", func(q *gorm.DB) {
		if _, inTx := q.Statement.ConnPool.(gorm.TxCommitter); !inTx || raised || q.Statement.Table != "projects" {
			return
		}
		raised = true // the transaction's first statement, the project's lock
		conn := svc.DB
		if q.Dialector.Name() != "postgres" { // one writer: the same connection
			conn = q.Session(&gorm.Session{NewDB: true})
		}
		assert.NoError(t, conn.Exec("UPDATE tools SET privacy_score = 90 WHERE id = ?", tool.ID).Error)
	}))
	t.Cleanup(func() { _ = svc.DB.Callback().Query().Remove("test:raise") })
	err := svc.syncMemberAppTool(context.Background(), tool.ID, 0)
	require.True(t, raised)
	assert.ErrorIs(t, err, projects.ErrValidation)
	assert.ErrorIs(t, err, ERRPrivacyScoreMismatch)
	assert.Empty(t, memberTools(t, svc, appID))
}

// Each project's Apps follow its own check: a project that passes it gets the
// tool for its members only, not for those of one that was refused.
func TestToolAccessOnIsCheckedPerProject(t *testing.T) {
	svc, _ := setupAppTest(t)
	toolAccessOnPerProject(t, svc)
}

func TestToolAccessOnIsCheckedPerProject_Postgres(t *testing.T) {
	toolAccessOnPerProject(t, setupPostgresServiceTest(t))
}

func toolAccessOnPerProject(t *testing.T, svc *Service) {
	passes, tool := chatOnlyMember(t, svc)
	var first models.App
	require.NoError(t, svc.DB.First(&first, passes).Error)

	// The same project with a provider the tool's privacy score is too high for.
	low := &models.LLM{Name: "low " + tool.Name, Vendor: models.OPENAI, PrivacyScore: 1, Active: true}
	require.NoError(t, svc.DB.Create(low).Error)
	p := &models.Project{Name: "refused " + tool.Name, BudgetCode: "refused-" + tool.Name, Status: models.ProjectStatusActive}
	require.NoError(t, svc.DB.Create(p).Error)
	app, err := svc.CreateMemberApp(context.Background(), projects.MemberAppSpec{ProjectID: p.ID, OwnerID: first.UserID, Name: "refused " + tool.Name,
		Assets: []projects.Asset{assetOf(models.ProjectAssetLLM, low.ID)}})
	require.NoError(t, err)
	for _, a := range []projects.Asset{assetOf(models.ProjectAssetLLM, low.ID), assetOf(models.ProjectAssetTool, tool.ID)} {
		require.NoError(t, svc.DB.Create(&models.ProjectAsset{ProjectID: p.ID, AssetType: a.Type, AssetID: a.ID}).Error)
	}
	require.NoError(t, svc.DB.Create(&models.ProjectMember{ProjectID: p.ID, Kind: models.ProjectMemberKindAgent,
		Status: models.ProjectMemberActive, AppID: &app.ID, JoinedAt: time.Now()}).Error)

	setToolAccess(t, svc, tool.ID, true)
	err = svc.syncMemberAppTool(context.Background(), tool.ID, 0)
	assert.ErrorIs(t, err, projects.ErrValidation)
	assert.ErrorContains(t, err, fmt.Sprintf("project %d:", p.ID))
	assert.Equal(t, []uint{tool.ID}, memberTools(t, svc, passes))
	assert.Empty(t, memberTools(t, svc, app.ID))
}

// A tool applied by external id reaches the member Apps as an update does.
func TestMemberAppsFollowAnAppliedToolsAccess(t *testing.T) {
	svc, _ := setupAppTest(t)
	appID, tool := chatOnlyMember(t, svc)
	extID := "tools/member-apps"
	require.NoError(t, svc.DB.Model(&models.Tool{}).Where("id = ?", tool.ID).UpdateColumn("external_id", extID).Error)
	apply := func(rest bool, filters ...models.Filter) error {
		d, err := svc.GetToolByID(tool.ID)
		require.NoError(t, err)
		d.ID = 0
		d.RESTAccessDisabled, d.MCPAccessDisabled = !rest, true
		d.Filters = filters
		_, err = svc.ApplyTool(context.Background(), extID, d, ApplyOptions[models.Tool]{ManagedBy: "tyk-operator"})
		return err
	}
	require.NoError(t, apply(true))
	assert.Equal(t, []uint{tool.ID}, memberTools(t, svc, appID))
	require.NoError(t, apply(false))
	assert.Empty(t, memberTools(t, svc, appID))

	// An apply that fails after it stored the access leaves the Apps alone.
	// Repeated without the cause it changes nothing on the tool, and brings
	// the Apps in line.
	require.Error(t, apply(true, models.Filter{ID: 9999}))
	stored, err := svc.GetToolByID(tool.ID)
	require.NoError(t, err)
	require.False(t, stored.RESTAccessDisabled)
	assert.Empty(t, memberTools(t, svc, appID))
	require.NoError(t, apply(true))
	assert.Equal(t, []uint{tool.ID}, memberTools(t, svc, appID))
}

// So does an approved update of a contributed tool, and a rollback of it.
func TestMemberAppsFollowAContributedToolsAccess(t *testing.T) {
	svc, _ := setupAppTest(t)
	appID, tool := chatOnlyMember(t, svc)
	admin := createTestAppUser(t, svc, "admin@example.test", "Admin")
	require.NoError(t, svc.DB.Model(&models.Tool{}).Where("id = ?", tool.ID).UpdateColumn("user_id", admin.ID).Error)

	sub, err := svc.CreateUpdateSubmission(admin.ID, models.SubmissionResourceTypeTool, tool.ID, models.JSONMap{"rest_access_disabled": false},
		nil, 5, "", "c@test.com", "", "", nil, "", "", models.SubmissionStatusSubmitted)
	require.NoError(t, err)
	_, err = svc.ApproveSubmission(sub.ID, admin.ID, 5, nil, "")
	require.NoError(t, err)
	assert.Equal(t, []uint{tool.ID}, memberTools(t, svc, appID))

	versions, err := svc.GetResourceVersions(models.SubmissionResourceTypeTool, tool.ID)
	require.NoError(t, err)
	require.Len(t, versions, 1)
	require.NoError(t, svc.RollbackResource(models.SubmissionResourceTypeTool, tool.ID, versions[0].ID, admin.ID))
	assert.Empty(t, memberTools(t, svc, appID))
}

// Every tool update asks which Apps are out of line: a constant number of
// queries when none is, however many projects hold the tool.
func TestToolUpdatedQueriesWhenNothingChanged(t *testing.T) {
	svc, _ := setupAppTest(t)
	_, tool := chatOnlyMember(t, svc)
	var queries int
	require.NoError(t, svc.DB.Callback().Query().After("gorm:query").Register("test:count", func(tx *gorm.DB) {
		if !tx.DryRun { // a subquery is built with a dry run
			queries++
		}
	}))
	count := func() int {
		queries = 0
		svc.ToolUpdated(context.Background(), tool.ID, 0)
		return queries
	}
	require.Equal(t, 2, count(), "the tool, and the Apps out of line; no App is loaded")
	for _, code := range []string{"B-1", "B-2", "B-3"} {
		p := &models.Project{Name: code, BudgetCode: code, Status: models.ProjectStatusActive}
		require.NoError(t, svc.DB.Create(p).Error)
		require.NoError(t, svc.DB.Create(&models.ProjectAsset{ProjectID: p.ID, AssetType: models.ProjectAssetTool, AssetID: assetOf(models.ProjectAssetTool, tool.ID).ID}).Error)
	}
	assert.Equal(t, 2, count())
}
