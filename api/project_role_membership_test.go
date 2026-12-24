package api

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// storedRoleSpy reads project roles from the database as the Enterprise
// service does (models.ProjectRolesOfUser), so the role rule in force
// (models.ProjectRoleInForce) is what the request's project roles hold.
type storedRoleSpy struct {
	roleSpy
	listed [][]uint // IncludeIDs of each List call
}

func (s *storedRoleSpy) RolesOf(ctx context.Context, userID uint) (map[uint]string, error) {
	rows, err := models.ProjectRolesOfUser(s.db.WithContext(ctx), userID)
	if err != nil {
		return nil, err
	}
	out := make(map[uint]string, len(rows))
	for _, r := range rows {
		out[r.ProjectID] = r.Role
	}
	return out, nil
}

func (s *storedRoleSpy) List(_ context.Context, _ *models.User, o projects.ListOptions) ([]models.Project, int64, error) {
	s.listed = append(s.listed, o.IncludeIDs)
	var ps []models.Project
	if len(o.IncludeIDs) > 0 {
		if err := s.db.Where("id IN ?", o.IncludeIDs).Find(&ps).Error; err != nil {
			return nil, 0, err
		}
	}
	return ps, int64(len(ps)), nil
}

// A Lead whose membership of the project is suspended or removed no longer
// holds the role (y6b9): the admin project routes refuse them, reading the
// project (loadProjectFor), acting as its Lead, and listing it
// (projectRoleListIDs). An active Lead, and a Lead with no membership row,
// still pass.
func TestProjectRoles_MembershipVoidsRole(t *testing.T) {
	api, _, _ := setupAuthzAPI(t)
	db := api.service.DB
	mk := func(email string) *models.User {
		u := models.NewUser()
		u.Email, u.Name, u.Password, u.EmailVerified = email, email, "hash", true
		require.NoError(t, u.Create(db))
		return u
	}
	active, suspended, removed, noRow := mk("active@example.test"), mk("suspended@example.test"), mk("removed@example.test"), mk("norow@example.test")
	p := &models.Project{Name: "Own", BudgetCode: "OWN-1"}
	require.NoError(t, db.Create(p).Error)
	for _, u := range []*models.User{active, suspended, removed, noRow} {
		require.NoError(t, db.Create(&models.ProjectRole{ProjectID: p.ID, UserID: u.ID, Role: models.ProjectRoleLead}).Error)
	}
	now := time.Now()
	for _, m := range []models.ProjectMember{
		{ProjectID: p.ID, Kind: models.ProjectMemberKindUser, UserID: active.ID, Status: models.ProjectMemberActive},
		{ProjectID: p.ID, Kind: models.ProjectMemberKindUser, UserID: suspended.ID, Status: models.ProjectMemberSuspended},
		{ProjectID: p.ID, Kind: models.ProjectMemberKindUser, UserID: removed.ID, Status: models.ProjectMemberRemoved, RemovedAt: &now},
	} {
		m := m
		require.NoError(t, db.Create(&m).Error)
	}
	// split leads Q as an active member and P as a suspended one.
	split := mk("split@example.test")
	q := &models.Project{Name: "Other", BudgetCode: "OTH-1"}
	require.NoError(t, db.Create(q).Error)
	for _, pid := range []uint{p.ID, q.ID} {
		require.NoError(t, db.Create(&models.ProjectRole{ProjectID: pid, UserID: split.ID, Role: models.ProjectRoleLead}).Error)
	}
	for _, m := range []models.ProjectMember{
		{ProjectID: p.ID, Kind: models.ProjectMemberKindUser, UserID: split.ID, Status: models.ProjectMemberSuspended},
		{ProjectID: q.ID, Kind: models.ProjectMemberKindUser, UserID: split.ID, Status: models.ProjectMemberActive},
	} {
		m := m
		require.NoError(t, db.Create(&m).Error)
	}
	spy := &storedRoleSpy{roleSpy: roleSpy{db: db}}
	api.service.Projects = spy

	path := "/api/v1/projects/" + strconv.FormatUint(uint64(p.ID), 10)
	patch := map[string]interface{}{"data": map[string]interface{}{"type": "projects", "attributes": map[string]interface{}{"default_member_allocation": 5}}}
	do := func(method, path string, body interface{}, as *models.User) (int, string) {
		w := apitest.PerformAuthRequest(api.router, method, path, body, as.APIKey)
		return w.Code, w.Body.String()
	}

	for _, lead := range []*models.User{active, noRow} {
		t.Run(lead.Email+" passes", func(t *testing.T) {
			got, body := do("GET", path, nil, lead)
			assert.Equal(t, http.StatusOK, got, body)
			spy.updated = nil
			got, body = do("PATCH", path, patch, lead)
			assert.Equal(t, http.StatusOK, got, body)
			assert.Equal(t, []uint{p.ID}, spy.updated)
			spy.listed = nil
			got, body = do("GET", "/api/v1/projects", nil, lead)
			assert.Equal(t, http.StatusOK, got, body)
			require.Len(t, spy.listed, 1)
			assert.Equal(t, []uint{p.ID}, spy.listed[0], "listed through the role")
		})
	}

	// The project exports read the caller's role projects too
	// (readableProjects): a Lead still in force elsewhere passes the route
	// gate, and finds the project where they are suspended missing.
	export := func(pid uint) string {
		return "/api/v1/analytics/projects/export/chargeback?project_id=" + strconv.FormatUint(uint64(pid), 10)
	}
	t.Run("exports: only the projects whose role is in force", func(t *testing.T) {
		got, body := do("GET", export(p.ID), nil, active)
		assert.Equal(t, http.StatusOK, got, body)
		got, body = do("GET", export(q.ID), nil, split)
		assert.Equal(t, http.StatusOK, got, body)
		got, body = do("GET", export(p.ID), nil, split)
		assert.Equal(t, http.StatusNotFound, got, body)
		got, body = do("GET", path, nil, split)
		assert.Equal(t, http.StatusNotFound, got, "suspended on this project, Lead elsewhere: %s", body)
	})

	for _, lead := range []*models.User{suspended, removed} {
		t.Run(lead.Email+" is refused", func(t *testing.T) {
			got, body := do("GET", path, nil, lead)
			assert.Equal(t, http.StatusForbidden, got, body)
			spy.updated = nil
			got, body = do("PATCH", path, patch, lead)
			assert.Equal(t, http.StatusForbidden, got, body)
			assert.Empty(t, spy.updated, "nothing changed")
			spy.listed = nil
			got, body = do("GET", "/api/v1/projects", nil, lead)
			if got == http.StatusOK {
				for _, ids := range spy.listed {
					assert.NotContains(t, ids, p.ID, "not listed through a void role")
				}
				assert.NotContains(t, body, `"OWN-1"`)
			} else {
				assert.Equal(t, http.StatusForbidden, got, body)
			}
		})
	}
}
