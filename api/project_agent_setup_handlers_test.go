package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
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
