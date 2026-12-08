package services

import (
	"context"
	"strconv"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Member Apps (midsommar-clean-uise.6): created and changed only by the
// projects service; every other path is refused with managed_by_project.

func memberAppFixture(t *testing.T) (*Service, *models.App, *models.User, *models.LLM) {
	t.Helper()
	svc, db := setupAppTest(t)
	owner := createTestAppUser(t, svc, "member@example.test", "Mia")
	llm := createTestAppLLM(t, svc, "member-llm", 10)
	p := &models.Project{Name: "Apollo", BudgetCode: "APL-6", Status: models.ProjectStatusActive}
	require.NoError(t, db.Create(p).Error)
	budget := 25.0
	app, err := svc.CreateMemberApp(context.Background(), projects.MemberAppSpec{
		ProjectID: p.ID, OwnerID: owner.ID, Name: "Apollo: Mia",
		Assets:        []projects.Asset{{Type: models.ProjectAssetLLM, ID: strconv.FormatUint(uint64(llm.ID), 10)}},
		MonthlyBudget: &budget, BudgetPeriod: "weekly",
	})
	require.NoError(t, err)
	return svc, app, owner, llm
}

func TestCreateMemberApp(t *testing.T) {
	svc, app, owner, llm := memberAppFixture(t)
	assert.True(t, app.ManagedByProject)
	require.NotNil(t, app.ProjectID)
	assert.Equal(t, owner.ID, app.UserID)
	assert.Equal(t, "Apollo: Mia", app.Name)
	require.NotNil(t, app.MonthlyBudget)
	assert.Equal(t, 25.0, *app.MonthlyBudget)
	assert.Equal(t, "weekly", app.BudgetPeriod)
	require.Len(t, app.LLMs, 1)
	assert.Equal(t, llm.ID, app.LLMs[0].ID)
	assert.True(t, app.Credential.Active, "approved: the key is on")

	// No limit stays no limit (no default App budget for member Apps).
	p := &models.Project{Name: "Open", BudgetCode: "OPN-6", Status: models.ProjectStatusActive}
	require.NoError(t, svc.DB.Create(p).Error)
	open, err := svc.CreateMemberApp(context.Background(), projects.MemberAppSpec{ProjectID: p.ID, OwnerID: owner.ID, Name: "Open: Mia"})
	require.NoError(t, err)
	assert.Nil(t, open.MonthlyBudget)

	// The portal list leaves member Apps out.
	apps, _, _, err := svc.ListAppsByUserID(owner.ID, 10, 1, true, "", models.ExcludeMemberApps)
	require.NoError(t, err)
	assert.Empty(t, apps)
}

func TestMemberAppGuard(t *testing.T) {
	svc, app, owner, llm := memberAppFixture(t)
	other := createTestAppUser(t, svc, "other@example.test", "Olaf")
	tool := createTestAppToolWithPrivacy(t, svc, "member-tool", 5)
	ds := createTestAppDatasource(t, svc, "member-ds", 5)
	llms := []uint{llm.ID}
	b := *app.MonthlyBudget

	refused := func(t *testing.T, err error) {
		t.Helper()
		require.Error(t, err)
		pe, ok := projects.AsError(err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, projects.CodeManagedByProject, pe.Code)
	}
	update := func(name string, user uint, llmIDs, toolIDs []uint, budget *float64, opts ...AppOption) error {
		_, err := svc.UpdateApp(app.ID, name, "", user, nil, llmIDs, toolIDs, budget, app.BudgetStartDate, nil, opts...)
		return err
	}
	other100 := 100.0
	refused(t, update("renamed", owner.ID, llms, nil, &b))
	refused(t, update(app.Name, other.ID, llms, nil, &b))
	refused(t, update(app.Name, owner.ID, nil, nil, &b))
	refused(t, update(app.Name, owner.ID, llms, []uint{tool.ID}, &b))
	refused(t, update(app.Name, owner.ID, llms, nil, &other100))
	refused(t, update(app.Name, owner.ID, llms, nil, &b, WithAppBudgetPeriod("daily")))
	refused(t, update(app.Name, owner.ID, llms, nil, &b, WithModelRouters([]uint{1})))
	// The same values with a new description pass.
	_, err := svc.UpdateApp(app.ID, app.Name, "for finance", owner.ID, nil, llms, nil, &b, app.BudgetStartDate, nil)
	require.NoError(t, err)

	refused(t, svc.AddDatasourceToApp(app.ID, ds.ID))
	refused(t, svc.RemoveLLMFromApp(app.ID, llm.ID))
	refused(t, svc.AddLLMToApp(app.ID, llm.ID))
	_, err = svc.AddToolToApp(app.ID, tool.ID)
	refused(t, err)
	refused(t, svc.RemoveToolFromApp(app.ID, tool.ID))
	mcp := &models.MCPServer{Name: "member-mcp"}
	require.NoError(t, svc.DB.Create(mcp).Error)
	_, err = svc.SetAppMCPServers(app.ID, []uint{mcp.ID})
	refused(t, err)
	_, err = svc.SetAppMCPServers(app.ID, nil)
	assert.NoError(t, err, "the same (empty) set is no change")
	refused(t, svc.SetAppPluginResources(app.ID, 1, []string{"inst-1"}))
	refused(t, svc.CheckMemberAppResources(app.ID, &[]uint{mcp.ID}, nil))
	refused(t, svc.DeleteApp(app.ID))
	refused(t, svc.ActivateAppCredential(app.ID))
	refused(t, svc.DeactivateAppCredential(app.ID))
	refused(t, svc.ActivateCredential(app.CredentialID))
	refused(t, svc.DeactivateCredential(app.CredentialID))
	refused(t, svc.DeleteCredential(app.CredentialID))
	key, err := svc.GetCredentialByID(app.CredentialID)
	require.NoError(t, err)
	refused(t, svc.UpdateCredential(key))
	_, err = svc.SetAppActive(app.ID, false, 0)
	refused(t, err)
	_, err = svc.SetAppActive(app.ID, true, 0)
	assert.NoError(t, err, "no change is no refusal")

	// The projects service may change it.
	require.NoError(t, svc.SetMemberAppBudget(context.Background(), app.ID, &other100, "daily"))
	reloaded, err := svc.GetAppByID(app.ID)
	require.NoError(t, err)
	assert.Equal(t, 100.0, *reloaded.MonthlyBudget)
	assert.Equal(t, "daily", reloaded.BudgetPeriod)
	assert.Equal(t, "for finance", reloaded.Description)

	require.NoError(t, svc.SetMemberAppActive(context.Background(), app.ID, false, models.CredentialSuspendedMembership))
	cred, err := svc.GetCredentialByID(reloaded.CredentialID)
	require.NoError(t, err)
	assert.False(t, cred.Active)
	assert.Equal(t, models.CredentialSuspendedMembership, cred.SuspendedReason)
	require.NoError(t, svc.SetMemberAppActive(context.Background(), app.ID, true, ""))
	cred, err = svc.GetCredentialByID(reloaded.CredentialID)
	require.NoError(t, err)
	assert.True(t, cred.Active)
	assert.Empty(t, cred.SuspendedReason)

	rotated, err := svc.RotateMemberAppKey(context.Background(), app.ID)
	require.NoError(t, err)
	assert.NotEqual(t, cred.Secret, rotated.Secret)
	assert.Equal(t, cred.KeyID, rotated.KeyID)

	// Sync replaces the assets.
	require.NoError(t, svc.SyncMemberApp(context.Background(), app.ID, projects.MemberAppSpec{
		ProjectID: *app.ProjectID, OwnerID: owner.ID, Name: "Apollo 2: Mia",
		Assets: []projects.Asset{
			{Type: models.ProjectAssetLLM, ID: strconv.FormatUint(uint64(llm.ID), 10)},
			{Type: models.ProjectAssetTool, ID: strconv.FormatUint(uint64(tool.ID), 10)},
		},
	}))
	reloaded, err = svc.GetAppByID(app.ID)
	require.NoError(t, err)
	assert.Equal(t, "Apollo 2: Mia", reloaded.Name)
	require.Len(t, reloaded.Tools, 1)
	assert.Nil(t, reloaded.MonthlyBudget)

	// Ordinary Apps are untouched by the guard.
	plain, err := svc.CreateApp("plain", "", owner.ID, nil, llms, nil, nil, nil, nil)
	require.NoError(t, err)
	_, err = svc.UpdateApp(plain.ID, "plain renamed", "", other.ID, nil, nil, nil, nil, nil, nil)
	require.NoError(t, err)
	require.NoError(t, svc.DeleteApp(plain.ID))
}
