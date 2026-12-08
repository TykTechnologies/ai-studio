package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// myProjectSpy answers the portal membership reads with a fixed project,
// standing in for the Enterprise projects service.
type myProjectSpy struct {
	projects.Service
	mp projects.MyProject
}

func (s *myProjectSpy) Enabled() bool { return true }

// RolesOf: no project roles; the authz middleware asks on every request.
func (s *myProjectSpy) RolesOf(context.Context, uint) (map[uint]string, error) { return nil, nil }

func (s *myProjectSpy) MyProjects(context.Context, *models.User) ([]projects.MyProject, error) {
	return []projects.MyProject{s.mp}, nil
}

func (s *myProjectSpy) MyProject(context.Context, *models.User, uint) (*projects.MyProject, error) {
	mp := s.mp
	return &mp, nil
}

func (s *myProjectSpy) AcceptInvite(context.Context, *models.User, uint) (*projects.MyProject, error) {
	mp := s.mp
	return &mp, nil
}

// The portal membership routes send the project as the admin API does
// ({type, id, attributes} in snake_case), never the raw model with its
// ID, CreatedAt and DeletedAt.
func TestMyProjectRoutes_ProjectShape(t *testing.T) {
	api, db := setupTestAPI(t)
	user := models.NewUser()
	user.Email, user.Name, user.Password, user.EmailVerified = "member@example.test", "Member", "hash", true
	require.NoError(t, user.Create(db))

	p := models.Project{Name: "Apollo", BudgetCode: "APL-1", Status: models.ProjectStatusActive}
	p.ID = 42
	p.CreatedAt = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	appID := uint(9)
	api.service.Projects = &myProjectSpy{mp: projects.MyProject{
		Project: p, Status: models.ProjectMemberActive, AppID: &appID,
		Assets: []projects.Asset{{Type: models.ProjectAssetLLM, ID: "7"}}, JoinedAt: p.CreatedAt,
	}}

	check := func(t *testing.T, data map[string]any) {
		t.Helper()
		proj, ok := data["project"].(map[string]any)
		require.True(t, ok, "project: %v", data["project"])
		assert.Equal(t, "projects", proj["type"])
		assert.Equal(t, "42", proj["id"])
		for _, k := range []string{"ID", "CreatedAt", "UpdatedAt", "DeletedAt", "name", "budget_code"} {
			assert.NotContains(t, proj, k, "no raw model key %q at the top of project", k)
		}
		attrs, ok := proj["attributes"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "Apollo", attrs["name"])
		assert.Equal(t, "APL-1", attrs["budget_code"])
		assert.Contains(t, attrs, "created_at")
		assert.NotContains(t, attrs, "deleted_at")
		assert.Equal(t, models.ProjectMemberActive, data["status"])
		assert.EqualValues(t, 9, data["app_id"])
		assert.Len(t, data["assets"], 1)
	}

	for _, r := range []struct{ method, path string }{
		{"GET", "/common/projects/42"},
		{"POST", "/common/project-invites/5/accept"},
	} {
		t.Run(r.method+" "+r.path, func(t *testing.T) {
			w := apitest.PerformAuthRequest(api.router, r.method, r.path, nil, user.APIKey)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var body struct {
				Data map[string]any `json:"data"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			check(t, body.Data)
		})
	}
	t.Run("GET /common/projects", func(t *testing.T) {
		w := apitest.PerformAuthRequest(api.router, "GET", "/common/projects", nil, user.APIKey)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var body struct {
			Data []map[string]any `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		require.Len(t, body.Data, 1)
		check(t, body.Data[0])
	})
}
