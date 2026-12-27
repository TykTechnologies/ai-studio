package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/services/team_budget"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// myProjectSpy answers the portal membership reads with a fixed project,
// standing in for the Enterprise projects service.
type myProjectSpy struct {
	projects.Service
	mp        projects.MyProject
	acceptErr error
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
	return &mp, s.acceptErr
}

// Someone whose team has no budget left learns whom to ask, but not the
// team's figures.
func TestAcceptMyProjectInvite_TeamBudget(t *testing.T) {
	api, db := setupTestAPI(t)
	user := models.NewUser()
	user.Email, user.Name, user.Password, user.EmailVerified = "late@example.test", "Late", "hash", true
	require.NoError(t, user.Create(db))
	api.service.Projects = &myProjectSpy{acceptErr: fmt.Errorf("%w: requested 60.00, 12.34 of the team budget is unallocated", team_budget.ErrAllocationExceedsPool)}
	w := apitest.PerformAuthRequest(api.router, "POST", "/common/project-invites/7/accept", nil, user.APIKey)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "Ask an administrator")
	assert.NotContains(t, w.Body.String(), "12.34")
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

// A member without a project role gets no budget figures for the project
// (no keys at all: a null monthly_budget would read as "no limit"); a Lead
// or Coordinator gets them, on every portal route that sends the project.
func TestMyProjectRoutes_BudgetOnlyWithRole(t *testing.T) {
	api, db := setupTestAPI(t)
	user := models.NewUser()
	user.Email, user.Name, user.Password, user.EmailVerified = "budget-view@example.test", "Member", "hash", true
	require.NoError(t, user.Create(db))

	ceiling, alloc := 100.0, 10.0
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	p := models.Project{
		Name: "Apollo", BudgetCode: "APL-1", Status: models.ProjectStatusActive, MonthlyBudget: &ceiling,
		BudgetPeriod: "monthly", BudgetStartDate: &start, Enforcement: models.ProjectEnforcementHardBlock,
		DefaultMemberAllocation: &alloc,
	}
	p.ID = 42
	spy := &myProjectSpy{mp: projects.MyProject{Project: p, Status: models.ProjectMemberActive, Assets: []projects.Asset{}}}
	api.service.Projects = spy
	budgetKeys := []string{"monthly_budget", "budget_period", "budget_start_date", "enforcement", "default_member_allocation"}

	projectAttrs := func(t *testing.T, method, path string) []map[string]any {
		t.Helper()
		w := apitest.PerformAuthRequest(api.router, method, path, nil, user.APIKey)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var one struct {
			Data map[string]any `json:"data"`
		}
		var many struct {
			Data []map[string]any `json:"data"`
		}
		var views []map[string]any
		if json.Unmarshal(w.Body.Bytes(), &one) == nil && one.Data != nil {
			views = []map[string]any{one.Data}
		} else {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &many))
			views = many.Data
		}
		require.NotEmpty(t, views)
		out := make([]map[string]any, 0, len(views))
		for _, v := range views {
			proj := v["project"].(map[string]any)
			out = append(out, proj["attributes"].(map[string]any))
		}
		return out
	}
	routes := []struct{ method, path string }{
		{"GET", "/common/projects/42"},
		{"GET", "/common/projects"},
		{"POST", "/common/project-invites/5/accept"},
	}

	for _, role := range []string{"", models.ProjectRoleLead, models.ProjectRoleCoordinator} {
		spy.mp.Role = role
		for _, r := range routes {
			t.Run(fmt.Sprintf("role %q %s %s", role, r.method, r.path), func(t *testing.T) {
				for _, attrs := range projectAttrs(t, r.method, r.path) {
					assert.Equal(t, "Apollo", attrs["name"])
					assert.Equal(t, "APL-1", attrs["budget_code"])
					for _, k := range budgetKeys {
						if role == "" {
							assert.NotContains(t, attrs, k, "a plain member gets no %s", k)
						} else {
							assert.Contains(t, attrs, k, "a %s gets %s", role, k)
						}
					}
					if role != "" {
						assert.EqualValues(t, 100, attrs["monthly_budget"])
						assert.EqualValues(t, 10, attrs["default_member_allocation"])
					}
				}
			})
		}
	}
}

// A suspended or removed membership voids the caller's role on the project
// (models.ProjectRoleInForce, y6b9): a Lead whose membership is not active
// gets no role and no budget figures on the portal list and detail; an
// active Lead gets both.
func TestMyProjectRoutes_InactiveMembershipVoidsRole(t *testing.T) {
	api, db := setupTestAPI(t)
	user := models.NewUser()
	user.Email, user.Name, user.Password, user.EmailVerified = "void-lead@example.test", "Lead", "hash", true
	require.NoError(t, user.Create(db))
	ceiling := 100.0
	p := models.Project{Name: "Apollo", BudgetCode: "APL-1", Status: models.ProjectStatusActive, MonthlyBudget: &ceiling, BudgetPeriod: "monthly"}
	p.ID = 42
	spy := &myProjectSpy{mp: projects.MyProject{Project: p, Role: models.ProjectRoleLead, Assets: []projects.Asset{}}}
	api.service.Projects = spy

	views := func(t *testing.T, path string) []map[string]any {
		t.Helper()
		w := apitest.PerformAuthRequest(api.router, "GET", path, nil, user.APIKey)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		if path == "/common/projects" {
			var many struct {
				Data []map[string]any `json:"data"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &many))
			return many.Data
		}
		var one struct {
			Data map[string]any `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &one))
		return []map[string]any{one.Data}
	}
	for _, c := range []struct {
		status string
		keeps  bool
	}{
		{models.ProjectMemberActive, true},
		{models.ProjectMemberSuspended, false},
		{models.ProjectMemberRemoved, false},
	} {
		spy.mp.Status = c.status
		for _, path := range []string{"/common/projects", "/common/projects/42"} {
			t.Run(c.status+" "+path, func(t *testing.T) {
				vs := views(t, path)
				require.Len(t, vs, 1)
				attrs := vs[0]["project"].(map[string]any)["attributes"].(map[string]any)
				if c.keeps {
					assert.Equal(t, models.ProjectRoleLead, vs[0]["role"])
					assert.EqualValues(t, 100, attrs["monthly_budget"])
				} else {
					assert.NotContains(t, vs[0], "role", "no role with a %s membership", c.status)
					assert.NotContains(t, attrs, "monthly_budget", "no budget figures with a %s membership", c.status)
					assert.NotContains(t, attrs, "budget_period")
				}
			})
		}
	}
}
