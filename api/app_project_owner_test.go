package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The user who created an App its project owns (owner_type project: an
// agent member, or a project-owned agent) is not its owner on the user
// routes: they cannot read its key, nor its owner views, nor list it as
// theirs. Their own App is answered as before.
func TestUserRoutes_ProjectOwnedAppIsNotItsCreators(t *testing.T) {
	db := apitest.SetupTestDB(t)
	require.NoError(t, analytics.Migrate(db))
	service := apitest.SetupTestService(db)
	cfg := apitest.SetupTestAuthConfig(db, service)
	cfg.TestMode = false
	authService := apitest.SetupTestAuthService(db, service)
	authService.Config.TestMode = false
	a := NewAPI(service, true, authService, cfg, nil, emptyFile, nil)

	creator := models.NewUser()
	creator.Email, creator.Name, creator.Password, creator.EmailVerified = "creator@tyk.io", "Creator", "hash", true
	require.NoError(t, creator.Create(db))
	tool := &models.Tool{Name: "fetch"}
	require.NoError(t, db.Create(tool).Error)
	p := &models.Project{Name: "Fleet", BudgetCode: "FLT-API", Status: models.ProjectStatusActive}
	require.NoError(t, db.Create(p).Error)

	mk := func(app *models.App) *models.App {
		require.NoError(t, app.Create(db))
		require.NoError(t, app.ActivateCredential(db))
		require.NoError(t, db.Exec("INSERT INTO app_tools (app_id, tool_id) VALUES (?, ?)", app.ID, tool.ID).Error)
		return app
	}
	own := mk(&models.App{Name: "Mine", UserID: creator.ID})
	for _, member := range []bool{false, true} {
		agent := mk(&models.App{Name: fmt.Sprintf("Fleet: bot %v", member), UserID: creator.ID, Kind: models.AppKindAgent,
			OwnerType: models.AppOwnerProject, ProjectID: &p.ID, ManagedByProject: member})
		var stored models.Credential
		require.NoError(t, db.First(&stored, agent.CredentialID).Error)
		name := map[bool]string{false: "project-owned agent", true: "agent member"}[member]

		t.Run(name, func(t *testing.T) {
			path := fmt.Sprintf("/common/apps/%d", agent.ID)
			w := apitest.PerformAuthRequest(a.router, "GET", path, nil, creator.APIKey)
			assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			assert.NotContains(t, w.Body.String(), stored.Secret, "the key is not shown")

			for _, r := range []struct {
				method, path string
				body         interface{}
				want         int
			}{
				{"GET", path + "/guardrail-blocks", nil, http.StatusForbidden},
				{"POST", path + "/guardrail-blocks/1/report", map[string]string{"note": "x"}, http.StatusForbidden},
				{"GET", path + "/analytics/usage", nil, http.StatusForbidden},
				{"GET", path + "/analytics/interactions", nil, http.StatusForbidden},
				{"GET", path + "/analytics/mcp", nil, http.StatusForbidden},
				{"GET", path + "/mcp", nil, http.StatusNotFound}, // answered as an unknown App
				{"DELETE", path, nil, http.StatusForbidden},
			} {
				w = apitest.PerformAuthRequest(a.router, r.method, r.path, r.body, creator.APIKey)
				assert.Equal(t, r.want, w.Code, "%s %s: %s", r.method, r.path, w.Body.String())
			}
			var kept models.App
			require.NoError(t, db.First(&kept, agent.ID).Error, "the creator cannot delete the project's agent")

			// Budget usage (portal route), MCP credentials and plugin
			// resources: the App is not theirs.
			w = apitest.PerformAuthRequest(a.router, "GET", fmt.Sprintf("/analytics/budget-usage-for-app?app_id=%d", agent.ID), nil, creator.APIKey)
			assert.Equal(t, http.StatusForbidden, w.Code, "budget usage: %s", w.Body.String())
			w = apitest.PerformAuthRequest(a.router, "POST", path+"/mcp/credentials", map[string]int{"connection_id": 1}, creator.APIKey)
			assert.Equal(t, http.StatusNotFound, w.Code, "mcp credentials: %s", w.Body.String())
			w = apitest.PerformAuthRequest(a.router, "GET", path+"/plugin-resources", nil, creator.APIKey)
			assert.Equal(t, http.StatusForbidden, w.Code, "plugin resources: %s", w.Body.String())

			// My usage in the project: a membership naming the project's App
			// (not the caller's own) shows no App usage.
			service.Projects = myProjectAs{Service: service.ProjectsService(), mp: &projects.MyProject{
				Project: *p, Status: models.ProjectMemberActive, AppID: &agent.ID}}
			w = apitest.PerformAuthRequest(a.router, "GET", fmt.Sprintf("/common/projects/%d/usage", p.ID), nil, creator.APIKey)
			require.Equal(t, http.StatusOK, w.Code, "my usage: %s", w.Body.String())
			var usage struct {
				Data struct {
					Usage *json.RawMessage `json:"usage"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &usage), w.Body.String())
			assert.Nil(t, usage.Data.Usage, "my usage: %s", w.Body.String())

			// Their OAuth grant cannot name the project's App.
			status, oerr := a.checkOAuthGrantApp(&agent.ID, creator.ID, "client")
			assert.Equal(t, http.StatusBadRequest, status)
			require.NotNil(t, oerr)
			assert.Equal(t, "App ownership mismatch.", oerr.ErrorDescription)

			w = apitest.PerformAuthRequest(a.router, "GET", fmt.Sprintf("/common/tools/%d/user-apps", tool.ID), nil, creator.APIKey)
			if w.Code == http.StatusPaymentRequired {
				return // the tool catalogue is Enterprise: checked in the ENT run
			}
			assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.NotContains(t, w.Body.String(), stored.Secret, "the key is not listed")
			assert.NotContains(t, w.Body.String(), agent.Name)
			assert.Contains(t, w.Body.String(), own.Name)
		})
	}

	status, oerr := a.checkOAuthGrantApp(&own.ID, creator.ID, "client")
	assert.Zero(t, status, "%+v", oerr)

	// The same routes answer the creator's own App.
	w0 := apitest.PerformAuthRequest(a.router, "GET", fmt.Sprintf("/analytics/budget-usage-for-app?app_id=%d", own.ID), nil, creator.APIKey)
	assert.NotEqual(t, http.StatusForbidden, w0.Code, "budget usage of their own App: %s", w0.Body.String())
	w0 = apitest.PerformAuthRequest(a.router, "GET", fmt.Sprintf("/common/apps/%d/plugin-resources", own.ID), nil, creator.APIKey)
	assert.Equal(t, http.StatusOK, w0.Code, "plugin resources of their own App: %s", w0.Body.String())
	w0 = apitest.PerformAuthRequest(a.router, "POST", fmt.Sprintf("/common/apps/%d/mcp/credentials", own.ID), map[string]int{"connection_id": 1}, creator.APIKey)
	assert.NotEqual(t, http.StatusNotFound, w0.Code, "mcp credentials of their own App: %s", w0.Body.String())
	service.Projects = myProjectAs{Service: service.ProjectsService(), mp: &projects.MyProject{
		Project: *p, Status: models.ProjectMemberActive, AppID: &own.ID}}
	own.ProjectID = &p.ID
	require.NoError(t, db.Model(&models.App{}).Where("id = ?", own.ID).UpdateColumn("project_id", p.ID).Error)
	w0 = apitest.PerformAuthRequest(a.router, "GET", fmt.Sprintf("/common/projects/%d/usage", p.ID), nil, creator.APIKey)
	require.Equal(t, http.StatusOK, w0.Code, w0.Body.String())
	assert.Contains(t, w0.Body.String(), `"usage":{`, "my usage of their own member App")

	w := apitest.PerformAuthRequest(a.router, "GET", fmt.Sprintf("/common/apps/%d", own.ID), nil, creator.APIKey)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.True(t, strings.Contains(w.Body.String(), "Mine"))
}

// myProjectAs answers MyProject with mp, whoever asks.
type myProjectAs struct {
	projects.Service
	mp *projects.MyProject
}

func (m myProjectAs) MyProject(context.Context, *models.User, uint) (*projects.MyProject, error) {
	return m.mp, nil
}

// A user's own agent App says its status, so the portal does not take the
// key of a suspended one for a key that waits for approval.
func TestGetUserAppDetails_AgentStatus(t *testing.T) {
	db := apitest.SetupTestDB(t)
	service := apitest.SetupTestService(db)
	cfg := apitest.SetupTestAuthConfig(db, service)
	cfg.TestMode = false
	authService := apitest.SetupTestAuthService(db, service)
	authService.Config.TestMode = false
	a := NewAPI(service, true, authService, cfg, nil, emptyFile, nil)
	owner := models.NewUser()
	owner.Email, owner.Name, owner.Password, owner.EmailVerified = "bot-owner@tyk.io", "Owner", "hash", true
	require.NoError(t, owner.Create(db))
	get := func(id uint) map[string]interface{} {
		w := apitest.PerformAuthRequest(a.router, "GET", fmt.Sprintf("/common/apps/%d", id), nil, owner.APIKey)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var out struct {
			Attributes map[string]interface{} `json:"attributes"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return out.Attributes
	}
	app := &models.App{Name: "Plain", UserID: owner.ID}
	require.NoError(t, app.Create(db))
	assert.NotContains(t, get(app.ID), "agent_status")

	agent := &models.App{Name: "Bot", UserID: owner.ID, Kind: models.AppKindAgent, AgentStatus: models.AgentStatusActive}
	require.NoError(t, agent.Create(db))
	assert.Equal(t, models.AgentStatusActive, get(agent.ID)["agent_status"])
	require.NoError(t, db.Model(&models.App{}).Where("id = ?", agent.ID).UpdateColumn("agent_status", models.AgentStatusSuspended).Error)
	assert.Equal(t, models.AgentStatusSuspended, get(agent.ID)["agent_status"])
}
