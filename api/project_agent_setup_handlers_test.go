package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type oneMembership struct {
	projects.Service
	mp *projects.MyProject
}

func (s oneMembership) MyProject(_ context.Context, _ *models.User, id uint) (*projects.MyProject, error) {
	if id != s.mp.Project.ID {
		return nil, projects.ErrNotFound
	}
	return s.mp, nil
}

// Only active members of an active project get the setup.
func TestProjectAgentSetupAccess(t *testing.T) {
	api, db := setupTestAPI(t)
	user := models.NewUser()
	user.Email, user.Name, user.Password, user.EmailVerified = "setup-access@example.test", "Access", "hash", true
	require.NoError(t, user.Create(db))
	mp := &projects.MyProject{Project: models.Project{BudgetCode: "SEVEN"}}
	mp.Project.ID = 7
	api.service.Projects = oneMembership{api.service.ProjectsService(), mp}
	for _, tt := range []struct {
		path, member, project string
		want                  int
	}{
		{"7", models.ProjectMemberActive, models.ProjectStatusActive, http.StatusOK},
		{"8", models.ProjectMemberActive, models.ProjectStatusActive, http.StatusNotFound},
		{"7", models.ProjectMemberSuspended, models.ProjectStatusActive, http.StatusForbidden},
		{"7", models.ProjectMemberActive, models.ProjectStatusArchived, http.StatusForbidden},
		{"7?provider_id=x", models.ProjectMemberActive, models.ProjectStatusActive, http.StatusBadRequest},
	} {
		mp.Status, mp.Project.Status = tt.member, tt.project
		path, query, _ := strings.Cut(tt.path, "?")
		w := apitest.PerformAuthRequest(api.router, "GET", "/common/projects/"+path+"/agent-setup?"+query, nil, user.APIKey)
		assert.Equal(t, tt.want, w.Code, "%+v: %s", tt, w.Body.String())
	}
	w := apitest.PerformRequest(api.router, "GET", "/common/projects/7/agent-setup", nil)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

// The providers are those that the project's members get.
func TestProjectAgentSetupProviders(t *testing.T) {
	api, db := setupTestAPI(t)
	user := models.NewUser()
	user.Email, user.Name, user.Password, user.EmailVerified = "setup-providers@example.test", "Providers", "hash", true
	require.NoError(t, user.Create(db))
	conf := config.Get("")
	before := conf.ProxyURL
	conf.ProxyURL = "https://gw.example.com"
	t.Cleanup(func() { conf.ProxyURL = before })
	mp := &projects.MyProject{Status: models.ProjectMemberActive, Project: models.Project{BudgetCode: "SEVEN", Status: models.ProjectStatusActive}}
	mp.Project.ID = 7
	for name, leftOut := range map[string]string{"Given": "", "Kept back": "a reason"} {
		llm := &models.LLM{Name: name, Vendor: models.ANTHROPIC, Active: true}
		require.NoError(t, db.Create(llm).Error)
		mp.Assets = append(mp.Assets, projects.Asset{Type: models.ProjectAssetLLM, ID: strconv.FormatUint(uint64(llm.ID), 10), LeftOut: leftOut})
	}
	api.service.Projects = oneMembership{api.service.ProjectsService(), mp}
	w := apitest.PerformAuthRequest(api.router, "GET", "/common/projects/7/agent-setup", nil, user.APIKey)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var body AgentSetupsBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Len(t, body.Data[0].Providers, 1)
	assert.Equal(t, "Given", body.Data[0].Providers[0].Name)
}

// tyk-ai setup gets the same setup by its sign-in, for that agent alone.
func TestSignedInAgentSetup(t *testing.T) {
	withDeviceGrant(t, true)
	api, db := setupTestAPI(t)
	require.NoError(t, models.EnsureAgentTypes(db))
	require.NoError(t, models.EnsureSignInClients(db))
	conf := config.Get("")
	studioURL, proxyURL := conf.AuthServerURL, conf.ProxyURL
	conf.AuthServerURL, conf.ProxyURL = "https://studio.example.com", "https://gw.example.com"
	t.Cleanup(func() { conf.AuthServerURL, conf.ProxyURL = studioURL, proxyURL })
	user := models.NewUser()
	user.Email, user.Name, user.Password, user.EmailVerified = "setup-signed-in@example.test", "Signed in", "hash", true
	require.NoError(t, user.Create(db))
	project := models.Project{Name: "Seven", BudgetCode: "SEVEN", Status: models.ProjectStatusActive}
	require.NoError(t, db.Create(&project).Error)
	member := models.ProjectMember{ProjectID: project.ID, UserID: user.ID, Status: models.ProjectMemberActive}
	require.NoError(t, db.Create(&member).Error)
	mp := &projects.MyProject{Status: models.ProjectMemberActive, Project: project}
	var ids []string
	for _, name := range []string{"One", "Two"} {
		llm := &models.LLM{Name: name, Vendor: models.ANTHROPIC, Active: true}
		require.NoError(t, db.Create(llm).Error)
		ids = append(ids, strconv.FormatUint(uint64(llm.ID), 10))
		mp.Assets = append(mp.Assets, projects.Asset{Type: models.ProjectAssetLLM, ID: ids[len(ids)-1]})
	}
	api.service.Projects = oneMembership{api.service.ProjectsService(), mp}

	signIn := func(agentType string, projectID *uint) string {
		t.Helper()
		_, token, err := services.NewAccessTokenService(db).CreateAccessToken(services.CreateAccessTokenArgs{
			ClientID: models.SignInClientID(agentType), UserID: user.ID, Scope: models.SignInScope, ExpiresIn: time.Hour,
			SignIn: models.SignInBinding{AgentType: agentType, ProjectID: projectID}})
		require.NoError(t, err)
		return token
	}
	get := func(path, token string) *httptest.ResponseRecorder {
		return performOAuthRequest(api.router, "GET", path, nil, map[string]string{"Authorization": "Bearer " + token})
	}
	const path = "/x/claude-code/setup"
	claude := signIn(models.AgentTypeClaudeCode, &project.ID)

	var s services.AgentSetup
	w := get(path, claude)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &s))
	assert.Equal(t, models.AgentTypeClaudeCode, s.AgentType)
	assert.Equal(t, "SEVEN", s.Project)
	assert.Len(t, s.Providers, 2)
	assert.Empty(t, s.Files, "none is chosen")
	assert.Contains(t, s.Notice, "claude -p")
	w = get(path+"?provider_id="+ids[1], claude)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &s))
	require.Len(t, s.Files, 1)
	assert.Equal(t, "~/.claude/settings.json", s.Files[0].Path)
	assert.Contains(t, s.Files[0].Content, "https://gw.example.com/llm/call/two")
	assert.Equal(t, http.StatusOK, get("/x/codex/setup", signIn(models.AgentTypeCodex, &project.ID)).Code)

	for name, tt := range map[string]struct {
		path, token string
		want        int
		says        string
	}{
		"no token":              {path, "", http.StatusUnauthorized, "invalid_token"},
		"another agent's token": {"/x/codex/setup", claude, http.StatusUnauthorized, "invalid_token"},
		"an API key":            {path, user.APIKey, http.StatusUnauthorized, "invalid_token"},
		"no project":            {path, signIn(models.AgentTypeClaudeCode, nil), http.StatusForbidden, "project_required"},
		"an agent without one":  {"/x/generic/setup", signIn(models.AgentTypeGeneric, &project.ID), http.StatusForbidden, "no setup"},
		"a bad provider":        {path + "?provider_id=x", claude, http.StatusBadRequest, "provider_id"},
	} {
		w := get(tt.path, tt.token)
		assert.Equal(t, tt.want, w.Code, name)
		assert.Contains(t, w.Body.String(), tt.says, name)
	}

	// The service's own check counts too.
	mp.Status = models.ProjectMemberSuspended
	assert.Equal(t, http.StatusForbidden, get(path, claude).Code)
	mp.Status = models.ProjectMemberActive
	mp.Project.ID++
	assert.Equal(t, http.StatusForbidden, get(path, claude).Code)
	mp.Project.ID--
	require.NoError(t, db.Model(&member).Update("status", models.ProjectMemberSuspended).Error)
	assert.Equal(t, http.StatusUnauthorized, get(path, claude).Code, "suspended")
	require.NoError(t, db.Model(&member).Update("status", models.ProjectMemberActive).Error)
	assert.Equal(t, http.StatusOK, get(path, claude).Code)

	require.NoError(t, db.Exec("DROP TABLE agent_policy_assignments").Error)
	w = get(path, claude)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	withDeviceGrant(t, false)
	assert.Equal(t, http.StatusPaymentRequired, get(path, claude).Code)
}
