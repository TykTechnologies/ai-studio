package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

// budgetSettingsPaths returns the settings path of one budget of each kind,
// in the default Workspace, with the resource whose permission it needs.
func budgetSettingsPaths(t *testing.T, api *API) map[string][2]string {
	db := api.service.DB
	def, err := api.service.DefaultWorkspaceID()
	require.NoError(t, err)
	llm := &models.LLM{Name: "L", Vendor: models.OPENAI, WorkspaceID: def}
	require.NoError(t, db.Create(llm).Error)
	app := &models.App{Name: "A", WorkspaceID: def}
	require.NoError(t, db.Create(app).Error)
	team := &models.Group{Name: "T"}
	require.NoError(t, db.Create(team).Error)
	p := &models.Project{Name: "P", BudgetCode: "P-1", WorkspaceID: def}
	require.NoError(t, db.Create(p).Error)
	require.NoError(t, db.Create(&models.ProjectMember{ProjectID: p.ID, UserID: 41, Status: models.ProjectMemberActive}).Error)
	require.NoError(t, db.Create(&models.ProjectMember{ProjectID: p.ID, Kind: models.ProjectMemberKindAgent, AppID: &app.ID, Status: models.ProjectMemberActive}).Error)
	require.NoError(t, models.SaveIdentityBudget(db, &models.IdentityBudget{Scope: models.IdentityBudgetUser, Key: "41", Amount: 5}))
	require.NoError(t, models.SaveIdentityBudget(db, &models.IdentityBudget{Scope: models.IdentityBudgetAgentType, Key: "team/reviewer", Amount: 5}))
	return map[string][2]string{
		"app":        {fmt.Sprintf("/apps/%d/budget-settings", app.ID), "apps"},
		"llm":        {fmt.Sprintf("/llms/%d/budget-settings", llm.ID), "llms"},
		"team":       {fmt.Sprintf("/groups/%d/budget-settings", team.ID), "groups"},
		"project":    {fmt.Sprintf("/projects/%d/budget-settings", p.ID), "projects"},
		"member":     {fmt.Sprintf("/projects/%d/members/41/budget-settings", p.ID), "projects"},
		"agent":      {fmt.Sprintf("/projects/%d/members/agents/%d/budget-settings", p.ID, app.ID), "projects"},
		"user":       {"/identity-budget-settings/user/41", "users"},
		"agent type": {"/identity-budget-settings/agent_type/team%2Freviewer", "agent-types"},
	}
}

func budgetSettingsOf(t *testing.T, w *httptest.ResponseRecorder) BudgetSettings {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var out BudgetSettingsBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	return out.Data
}

func TestBudgetSettings_API(t *testing.T) {
	withEnterpriseBudgets(t)
	api, admin, _ := setupAuthzAPI(t)
	api.service.Projects = &roleSpy{db: api.service.DB}
	paths := budgetSettingsPaths(t, api)
	do := func(method, path string, body any) *httptest.ResponseRecorder {
		return apitest.PerformAuthRequest(api.router, method, "/api/v1"+path, body, admin.APIKey)
	}
	def := []int{80, 100}
	for name, p := range paths {
		t.Run(name, func(t *testing.T) {
			path := p[0]
			got := budgetSettingsOf(t, do("GET", path, nil))
			assert.Equal(t, []int{}, got.AlertThresholds, "unset, not null")
			assert.Equal(t, def, got.DefaultAlertThresholds)

			got = budgetSettingsOf(t, do("PATCH", path, map[string]any{"alert_thresholds": []int{90, 50}}))
			assert.Equal(t, []int{50, 90}, got.AlertThresholds)
			for body, want := range map[string]string{
				`{"alert_thresholds":[0]}`:                       "from 1 to 100",
				`{"alert_thresholds":[50,101]}`:                  "from 1 to 100",
				`{"alert_thresholds":[50,50]}`:                   "twice",
				`{"alert_thresholds":[1,2,3,4,5,6,7,8,9,10,11]}`: "at most 10",
				`{"alert_thresholds":[50.5]}`:                    "malformed",
				`{"alert_thresholds":"50"}`:                      "malformed",
				`{"mode":"off"}`:                                 "mode must be",
				`{"action":"downgrade"}`:                         "malformed",
			} {
				w := do("PATCH", path, json.RawMessage(body))
				assert.Equal(t, http.StatusBadRequest, w.Code, body)
				assert.Contains(t, w.Body.String(), want, body)
			}
			assert.Equal(t, []int{50, 90}, budgetSettingsOf(t, do("PATCH", path, map[string]any{})).AlertThresholds, "nothing sent, nothing changed")
			assert.Equal(t, []int{50, 90}, budgetSettingsOf(t, do("GET", path, nil)).AlertThresholds)
			assert.Equal(t, []int{}, budgetSettingsOf(t, do("PATCH", path, map[string]any{"alert_thresholds": []int{}})).AlertThresholds)
		})
	}

	for _, path := range []string{"/apps/9999", "/llms/9999", "/groups/9999", "/projects/9999", strings.TrimSuffix(paths["project"][0], "/budget-settings") + "/members/9999"} {
		for _, method := range []string{"GET", "PATCH"} {
			assert.Equal(t, http.StatusNotFound, do(method, path+"/budget-settings", map[string]any{}).Code, "%s %s", method, path)
		}
	}
	assert.Equal(t, http.StatusNotFound, do("PATCH", "/identity-budget-settings/user/42", map[string]any{}).Code, "a user without a budget")
	assert.Equal(t, http.StatusBadRequest, do("GET", "/identity-budget-settings/team/1", nil).Code)

	// The App of a project member has its budget from the project.
	require.NoError(t, api.service.DB.Exec("UPDATE apps SET managed_by_project = ? WHERE name = ?", true, "A").Error)
	w := do("PATCH", paths["app"][0], map[string]any{"alert_thresholds": []int{10}})
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, "managed_by_project", decodeErrorCode(t, w.Body.Bytes()))
}

// Each budget's settings need the permission that the budget needs.
func TestBudgetSettings_Permissions(t *testing.T) {
	withEnterpriseBudgets(t)
	f := newWorkspaceFixture(t)
	f.api.service.Projects = &roleSpy{db: f.db}
	paths := budgetSettingsPaths(t, f.api)
	workspaceScoped := map[string]bool{"apps": true, "llms": true, "projects": true}
	run := func(grants authz.Grants, method, path string) int {
		engine := gin.New()
		g := engine.Group("/api/v1", func(c *gin.Context) {
			c.Set("user", &models.User{ID: 7})
			authz.WithContext(c, authz.NewGrantsContext(7, false, func() (authz.Grants, error) { return grants, nil }))
		}, f.api.requireRoutePermission())
		f.api.routePerms = nil
		f.api.registerBudgetSettingsRoutes(f.api.permGroup(g))
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(`{"alert_thresholds":[50]}`)))
		return w.Code
	}
	inWorkspace := func(ws uint, perms ...authz.Permission) authz.Grants {
		return authz.Grants{Global: authz.NewSet(), Workspaces: map[uint]authz.Set{ws: authz.NewSet(perms...)}}
	}
	for name, p := range paths {
		path, read, write := p[0], authz.Read(p[1]), authz.Write(p[1])
		assert.Equal(t, http.StatusForbidden, run(authz.GlobalGrants(authz.NewSet()), "GET", path), name)
		reader := authz.GlobalGrants(authz.NewSet(read))
		assert.Equal(t, http.StatusOK, run(reader, "GET", path), name)
		assert.Equal(t, http.StatusForbidden, run(reader, "PATCH", path), name)
		assert.Equal(t, http.StatusOK, run(authz.GlobalGrants(authz.NewSet(read, write)), "PATCH", path), name)
		if !workspaceScoped[p[1]] {
			continue
		}
		assert.Equal(t, http.StatusOK, run(inWorkspace(f.def, read, write), "PATCH", path), name)
		for _, method := range []string{"GET", "PATCH"} {
			code := run(inWorkspace(f.w1, read, write), method, path)
			assert.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, code, "%s %s from another Workspace", method, name)
		}
	}
	// The write permission of another kind of budget is not enough.
	assert.Equal(t, http.StatusForbidden, run(authz.GlobalGrants(authz.NewSet(authz.Write("users"))), "PATCH", paths["agent type"][0]))
	assert.Equal(t, http.StatusForbidden, run(authz.GlobalGrants(authz.NewSet(authz.Write("agent-types"))), "PATCH", paths["user"][0]))

	// An administrator's own budget is a full administrator's to change.
	require.NoError(t, f.db.Create(&models.User{ID: 41, Email: "root@example.test", IsAdmin: true}).Error)
	assert.Equal(t, http.StatusForbidden, run(authz.GlobalGrants(authz.NewSet(authz.Write("users"))), "PATCH", paths["user"][0]))
}

// A Lead sets a member's thresholds, as the allocation, but not the
// project's; a Coordinator reads.
func TestBudgetSettings_ProjectRoles(t *testing.T) {
	withEnterpriseBudgets(t)
	api, _, member := setupAuthzAPI(t)
	paths := budgetSettingsPaths(t, api)
	var p models.Project
	require.NoError(t, api.service.DB.First(&p, "budget_code = ?", "P-1").Error)
	for role, want := range map[string]map[string]int{
		models.ProjectRoleLead:        {"GET project": 200, "PATCH project": 403, "GET member": 200, "PATCH member": 200, "GET agent": 200, "PATCH agent": 200},
		models.ProjectRoleCoordinator: {"GET project": 200, "PATCH project": 403, "GET member": 200, "PATCH member": 403, "GET agent": 200, "PATCH agent": 403},
	} {
		api.service.Projects = &roleSpy{db: api.service.DB, roles: map[uint]map[uint]string{member.ID: {p.ID: role}}}
		for call, code := range want {
			method, budget, _ := strings.Cut(call, " ")
			w := apitest.PerformAuthRequest(api.router, method, "/api/v1"+paths[budget][0], map[string]any{"alert_thresholds": []int{50}}, member.APIKey)
			assert.Equal(t, code, w.Code, "%s: %s: %s", role, call, w.Body.String())
		}
	}
}

func TestBudgetSettings_CommunityAnswers402(t *testing.T) {
	if budget.IsEnterpriseAvailable() {
		t.Skip("Enterprise build")
	}
	api, admin, _ := setupAuthzAPI(t)
	for name, p := range budgetSettingsPaths(t, api) {
		for _, method := range []string{"GET", "PATCH"} {
			w := apitest.PerformAuthRequest(api.router, method, "/api/v1"+p[0], map[string]any{"alert_thresholds": []int{50}}, admin.APIKey)
			assert.Equal(t, http.StatusPaymentRequired, w.Code, "%s %s: %s", method, name, w.Body.String())
		}
	}
	for _, scope := range []models.BudgetScope{models.BudgetScopeApp, models.BudgetScopeTeam} {
		assert.False(t, api.service.AppliesBudgetBehaviour(scope))
	}
}

// logOnlyChecks is a budget service that applies log-only mode, but does not
// say which budget blocks an App on edges.
type logOnlyChecks struct{ budget.Service }

func (logOnlyChecks) CheckBudgetLogOnly(*models.App, *models.LLM) ([]*budget.Refusal, error) {
	return nil, nil
}

// logOnlyBudgets is a budget service that applies log-only mode.
type logOnlyBudgets struct{ logOnlyChecks }

func (logOnlyBudgets) EdgeRefusals() (map[uint]error, error) { return nil, nil }

func TestBudgetSettings_Mode(t *testing.T) {
	withEnterpriseBudgets(t)
	api, admin, member := setupAuthzAPI(t)
	api.service.Projects = &roleSpy{db: api.service.DB}
	paths := budgetSettingsPaths(t, api)
	do := func(method, path string, body any) *httptest.ResponseRecorder {
		return apitest.PerformAuthRequest(api.router, method, "/api/v1"+path, body, admin.APIKey)
	}
	noMode := map[string]bool{"team": true, "project": true}
	logOnly := map[string]any{"mode": models.BudgetModeLogOnly}

	// A build that would go on refusing, itself or on edges, takes no log-only
	// mode.
	real := api.service.Budget
	for _, svc := range []budget.Service{struct{ budget.Service }{real}, logOnlyChecks{real}} {
		api.service.Budget = svc
		for name, p := range paths {
			got := budgetSettingsOf(t, do("GET", p[0], nil))
			assert.False(t, got.ModeAvailable, "%T: %s", svc, name)
			if !noMode[name] {
				w := do("PATCH", p[0], logOnly)
				assert.Equal(t, http.StatusConflict, w.Code, "%T: %s: %s", svc, name, w.Body.String())
			}
		}
	}

	api.service.Budget = logOnlyBudgets{logOnlyChecks{real}}
	for name, p := range paths {
		if noMode[name] {
			w := do("PATCH", p[0], logOnly)
			assert.Equal(t, http.StatusBadRequest, w.Code, name)
			assert.Contains(t, w.Body.String(), "enforcement setting", name)
			got := budgetSettingsOf(t, do("GET", p[0], nil))
			assert.Empty(t, got.Mode, name)
			assert.False(t, got.ModeAvailable, name)
			continue
		}
		got := budgetSettingsOf(t, do("GET", p[0], nil))
		assert.Equal(t, models.BudgetModeEnforce, got.Mode, name)
		assert.True(t, got.ModeAvailable, name)
		assert.Nil(t, got.LogOnlyHits, name)
		require.NotNil(t, got.SomeEdgesWithoutLogOnlyBudgets, name)
		assert.False(t, *got.SomeEdgesWithoutLogOnlyBudgets, name)

		got = budgetSettingsOf(t, do("PATCH", p[0], logOnly))
		assert.Equal(t, models.BudgetModeLogOnly, got.Mode, name)
		got = budgetSettingsOf(t, do("PATCH", p[0], map[string]any{"alert_thresholds": []int{50}}))
		assert.Equal(t, models.BudgetModeLogOnly, got.Mode, "%s: a mode that is not sent stays", name)
	}

	// An older Microgateway, and the hits, are shown.
	var app models.App
	require.NoError(t, api.service.DB.First(&app, "name = ?", "A").Error)
	require.NoError(t, api.service.DB.Create(&models.EdgeInstance{EdgeID: "old", Status: models.EdgeStatusConnected}).Error)
	api.service.CountLogOnlyBudgetHits([]*models.ComplianceEvent{{
		EventType: budget.LogOnlyEvent, FilterScope: budget.LogOnlyEventScope, TimeStamp: time.Now(),
		Metadata: fmt.Sprintf(`{"budget_scope":"app","budget_id":%d,"hits":3}`, app.ID),
	}})
	got := budgetSettingsOf(t, do("GET", paths["app"][0], nil))
	require.NotNil(t, got.LogOnlyHits)
	assert.EqualValues(t, 3, got.LogOnlyHits.Count)
	assert.True(t, *got.SomeEdgesWithoutLogOnlyBudgets)
	require.Len(t, got.EdgesWithoutLogOnlyBudgets, 1)
	assert.Equal(t, "old", got.EdgesWithoutLogOnlyBudgets[0].EdgeID)
	assert.Equal(t, models.BudgetModeEnforce, budgetSettingsOf(t, do("PATCH", paths["app"][0], map[string]any{"mode": "enforce"})).Mode)

	// A Lead sets the thresholds of a member's budget, not its mode, and is
	// not told which Microgateways there are.
	var p models.Project
	require.NoError(t, api.service.DB.First(&p, "budget_code = ?", "P-1").Error)
	api.service.Projects = &roleSpy{db: api.service.DB, roles: map[uint]map[uint]string{member.ID: {p.ID: models.ProjectRoleLead}}}
	for _, name := range []string{"member", "agent"} {
		for _, body := range []map[string]any{{"mode": "enforce"}, {"mode": "log_only"}, {"mode": "enforce", "alert_thresholds": []int{70}}} {
			w := apitest.PerformAuthRequest(api.router, "PATCH", "/api/v1"+paths[name][0], body, member.APIKey)
			assert.Equal(t, http.StatusForbidden, w.Code, "%s %v: %s", name, body, w.Body.String())
			assert.Equal(t, authz.CodeProjectRoleLimit, decodeErrorCode(t, w.Body.Bytes()))
		}
		w := apitest.PerformAuthRequest(api.router, "PATCH", "/api/v1"+paths[name][0], map[string]any{"alert_thresholds": []int{60}}, member.APIKey)
		got := budgetSettingsOf(t, w)
		assert.Equal(t, models.BudgetModeLogOnly, got.Mode, "%s: unchanged", name)
		assert.Equal(t, []int{60}, got.AlertThresholds)
		assert.True(t, *got.SomeEdgesWithoutLogOnlyBudgets)
		assert.Empty(t, got.EdgesWithoutLogOnlyBudgets)
	}
}

// downgradingBudgets is a budget service that can switch to a cheaper model.
type downgradingBudgets struct{ logOnlyBudgets }

func (downgradingBudgets) AnyBudgetDowngrades() bool                 { return true }
func (downgradingBudgets) SetBehaviourSource(budget.BehaviourSource) {}

func TestBudgetSettings_OnExhaustion(t *testing.T) {
	withEnterpriseBudgets(t)
	api, admin, member := setupAuthzAPI(t)
	api.service.Projects = &roleSpy{db: api.service.DB}
	paths := budgetSettingsPaths(t, api)
	do := func(method, path string, body any) *httptest.ResponseRecorder {
		return apitest.PerformAuthRequest(api.router, method, "/api/v1"+path, body, admin.APIKey)
	}
	on := func(action string, limit float64) map[string]any {
		return map[string]any{"on_exhaustion": map[string]any{"action": action, "model": "small", "hard_limit": limit}}
	}
	path := paths["app"][0]
	real := api.service.Budget
	api.service.Budget = logOnlyBudgets{logOnlyChecks{real}}
	assert.Equal(t, http.StatusConflict, do("PATCH", path, on("downgrade", 1e6)).Code, "this build would go on refusing")
	assert.False(t, budgetSettingsOf(t, do("GET", path, nil)).DowngradeAvailable)

	api.service.Budget = downgradingBudgets{logOnlyBudgets{logOnlyChecks{real}}}
	require.NoError(t, api.service.DB.Create(&models.EdgeInstance{EdgeID: "old", Status: models.EdgeStatusConnected}).Error)
	got := budgetSettingsOf(t, do("GET", path, nil))
	assert.True(t, got.DowngradeAvailable)
	assert.Equal(t, BudgetOnExhaustion{Action: "block"}, got.OnExhaustion)
	for _, bad := range []map[string]any{on("compact", 1), on("", 1), on("downgrade", 0), {"on_exhaustion": map[string]any{"action": "downgrade"}}} {
		assert.Equal(t, http.StatusBadRequest, do("PATCH", path, bad).Code, "%v", bad)
	}
	limit := 1e6
	got = budgetSettingsOf(t, do("PATCH", path, on("downgrade", limit)))
	assert.Equal(t, BudgetOnExhaustion{Action: "downgrade", Model: "small", HardLimit: &limit}, got.OnExhaustion)
	require.NotNil(t, got.SomeEdgesWithoutBudgetDowngrade)
	assert.True(t, *got.SomeEdgesWithoutBudgetDowngrade)
	require.Len(t, got.EdgesWithoutBudgetDowngrade, 1)
	assert.Equal(t, "old", got.EdgesWithoutBudgetDowngrade[0].EdgeID)
	got = budgetSettingsOf(t, do("PATCH", path, map[string]any{"alert_thresholds": []int{50}}))
	assert.Equal(t, "downgrade", got.OnExhaustion.Action, "what is not sent stays")
	assert.Equal(t, BudgetOnExhaustion{Action: "block"}, budgetSettingsOf(t, do("PATCH", path, on("block", 1))).OnExhaustion)

	// A Lead cannot change it for a member.
	var p models.Project
	require.NoError(t, api.service.DB.First(&p, "budget_code = ?", "P-1").Error)
	api.service.Projects = &roleSpy{db: api.service.DB, roles: map[uint]map[uint]string{member.ID: {p.ID: models.ProjectRoleLead}}}
	w := apitest.PerformAuthRequest(api.router, "PATCH", "/api/v1"+paths["member"][0], on("downgrade", 1e6), member.APIKey)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
}
