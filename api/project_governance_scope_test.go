package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/auth"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// scopeProjects is an enabled projects service that reads projects from the
// database and records the Range each governance read is given.
type scopeProjects struct {
	projects.Service
	db     *gorm.DB
	ranges []projects.Range
}

func (*scopeProjects) Enabled() bool { return true }

func (s *scopeProjects) Get(_ context.Context, _ *models.User, id uint) (*models.Project, error) {
	var p models.Project
	if err := s.db.First(&p, id).Error; err != nil {
		return nil, projects.ErrNotFound
	}
	return &p, nil
}

func (s *scopeProjects) Overview(_ context.Context, _ *models.User, r projects.Range) (*projects.OrgOverview, error) {
	s.ranges = append(s.ranges, r)
	return &projects.OrgOverview{}, nil
}

func (s *scopeProjects) ProjectOverview(_ context.Context, _ *models.User, _ uint, r projects.Range) (*projects.ProjectOverview, error) {
	s.ranges = append(s.ranges, r)
	return &projects.ProjectOverview{}, nil
}

func (s *scopeProjects) MemberUsage(_ context.Context, _ *models.User, _, _ uint, r projects.Range) (*projects.MemberUsage, error) {
	s.ranges = append(s.ranges, r)
	return &projects.MemberUsage{}, nil
}

func (s *scopeProjects) UserProjects(_ context.Context, _ *models.User, _ uint, r projects.Range) (*projects.UserProjects, error) {
	s.ranges = append(s.ranges, r)
	return &projects.UserProjects{}, nil
}

// The governance reads' scope (readableScope, projectRange): projects:read in
// the caller's Workspaces (the Default's projects may store 0) plus the
// projects they are a Lead or Coordinator of; ?workspace_id= narrows that
// set and never widens it; a caller with nothing readable gets an empty
// scope, never every project; a one-project read outside the scope is 404
// and never reaches the service.
func TestProjectGovernanceScope(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := apitest.SetupTestDB(t)
	svc := apitest.SetupTestService(db)
	stub := &scopeProjects{db: db}
	svc.Projects = stub
	a := &API{service: svc, config: &auth.Config{}}
	def, err := svc.DefaultWorkspaceID()
	require.NoError(t, err)
	other := &models.Workspace{Name: "Other"}
	require.NoError(t, db.Create(other).Error)

	inDefault := &models.Project{Name: "D", BudgetCode: "GS-D0"} // stored 0
	inDefault2 := &models.Project{Name: "D2", BudgetCode: "GS-D", WorkspaceID: def}
	inOther := &models.Project{Name: "O", BudgetCode: "GS-O", WorkspaceID: other.ID}
	led := &models.Project{Name: "L", BudgetCode: "GS-L", WorkspaceID: other.ID}
	coordinated := &models.Project{Name: "C", BudgetCode: "GS-C"} // stored 0
	gone := &models.Project{Name: "G", BudgetCode: "GS-G", WorkspaceID: other.ID}
	for _, p := range []*models.Project{inDefault, inDefault2, inOther, led, coordinated, gone} {
		require.NoError(t, db.Create(p).Error)
	}
	lead := &models.User{Email: "gov-lead@example.com", Name: "Lead"}
	coordinator := &models.User{Email: "gov-coordinator@example.com", Name: "Coordinator"}
	reader := &models.User{Email: "gov-reader@example.com", Name: "Reader"}
	for _, u := range []*models.User{lead, coordinator, reader} {
		require.NoError(t, u.Create(db))
	}
	roles := map[uint]map[uint]string{
		lead.ID:        {led.ID: authz.ProjectLead, gone.ID: authz.ProjectLead},
		coordinator.ID: {coordinated.ID: authz.ProjectCoordinator},
	}
	for uid, held := range roles {
		for pid, role := range held {
			require.NoError(t, db.Create(&models.ProjectRole{ProjectID: pid, UserID: uid, Role: role}).Error)
		}
	}
	require.NoError(t, db.Delete(gone).Error)

	global := authz.GlobalGrants(authz.NewSet(authz.Read("projects")))
	readIn := func(ws ...uint) authz.Grants {
		g := authz.Grants{Global: authz.NewSet(), Workspaces: map[uint]authz.Set{}}
		for _, id := range ws {
			g.Workspaces[id] = authz.NewSet(authz.Read("projects"))
		}
		return g
	}
	ctx := func(user *models.User, g *authz.Grants, path string, params gin.Params) (*gin.Context, *httptest.ResponseRecorder) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", path, nil)
		c.Params = params
		if user != nil {
			c.Set("user", user)
		}
		if g != nil {
			x := authz.NewGrantsContext(user.ID, false, func() (authz.Grants, error) { return *g, nil })
			x.WithProjectRoles(func() (map[uint]string, error) { return roles[user.ID], nil })
			authz.WithContext(c, x)
		}
		return c, w
	}
	ws := func(id uint) string { return "?workspace_id=" + strconv.FormatUint(uint64(id), 10) }
	scope := func(user *models.User, g authz.Grants, query string) (projects.Range, bool, int) {
		c, w := ctx(user, &g, "/api/v1/analytics/projects/overview"+query, nil)
		r, ok := a.readableScope(c)
		return r, ok, w.Code
	}
	assertScope := func(r projects.Range, ok bool, want []uint, msg string) {
		t.Helper()
		require.True(t, ok, msg)
		assert.False(t, r.AllProjects, msg)
		require.NotNil(t, r.ProjectIDs, "%s: an empty scope is empty, not every project", msg)
		assert.ElementsMatch(t, want, r.ProjectIDs, msg)
	}

	t.Run("global read", func(t *testing.T) {
		r, ok, _ := scope(reader, global, "")
		require.True(t, ok)
		assert.True(t, r.AllProjects)
		r, ok, _ = scope(reader, global, ws(def))
		assertScope(r, ok, []uint{inDefault.ID, inDefault2.ID, coordinated.ID}, "the Default Workspace includes projects stored as 0")
		r, ok, _ = scope(reader, global, ws(other.ID))
		assertScope(r, ok, []uint{inOther.ID, led.ID}, "another Workspace, not the deleted project")
	})

	t.Run("workspace grants", func(t *testing.T) {
		r, ok, _ := scope(reader, readIn(def), "")
		assertScope(r, ok, []uint{inDefault.ID, inDefault2.ID, coordinated.ID}, "projects:read in the Default")
		r, ok, _ = scope(reader, readIn(def), ws(def))
		assertScope(r, ok, []uint{inDefault.ID, inDefault2.ID, coordinated.ID}, "narrowed to the Default")
		r, ok, _ = scope(reader, readIn(def), ws(other.ID))
		assertScope(r, ok, []uint{}, "a Workspace outside the caller's grants")
		r, ok, _ = scope(reader, readIn(other.ID), ws(def))
		assertScope(r, ok, []uint{}, "the Default outside the caller's grants")
		r, ok, _ = scope(reader, readIn(def), ws(999999))
		assertScope(r, ok, []uint{}, "an unknown Workspace")
	})

	t.Run("project roles", func(t *testing.T) {
		r, ok, _ := scope(lead, readIn(), "")
		assertScope(r, ok, []uint{led.ID}, "a Lead: their live project only")
		r, ok, _ = scope(lead, readIn(), ws(other.ID))
		assertScope(r, ok, []uint{led.ID}, "a Lead narrowed to its Workspace: not the other project there")
		r, ok, _ = scope(lead, readIn(), ws(def))
		assertScope(r, ok, []uint{}, "a Lead narrowed to a Workspace without their project")
		r, ok, _ = scope(coordinator, readIn(), "")
		assertScope(r, ok, []uint{coordinated.ID}, "a Coordinator: their project only")
		r, ok, _ = scope(coordinator, readIn(), ws(def))
		assertScope(r, ok, []uint{coordinated.ID}, "a Coordinator's project stored as 0 is in the Default")
		r, ok, _ = scope(lead, readIn(def), ws(other.ID))
		assertScope(r, ok, []uint{led.ID}, "grants in the Default and a role in Other, narrowed to Other")
	})

	t.Run("nothing readable", func(t *testing.T) {
		r, ok, _ := scope(reader, readIn(), "")
		assertScope(r, ok, []uint{}, "no grants, no roles")
		r, ok, _ = scope(reader, readIn(), ws(def))
		assertScope(r, ok, []uint{}, "no grants, no roles, a Workspace")
		// No authorization context on an /api/v1 route: denied, not open.
		c, _ := ctx(reader, nil, "/api/v1/analytics/projects/overview", nil)
		r, ok = a.readableScope(c)
		assertScope(r, ok, []uint{}, "no authorization context")
	})

	t.Run("bad workspace_id", func(t *testing.T) {
		for _, q := range []string{"?workspace_id=x", "?workspace_id=0", "?workspace_id=-1", "?workspace_id=99999999999"} {
			_, ok, code := scope(reader, global, q)
			assert.False(t, ok, q)
			assert.Equal(t, http.StatusBadRequest, code, q)
		}
	})

	t.Run("handlers", func(t *testing.T) {
		id := func(v uint) string { return strconv.FormatUint(uint64(v), 10) }
		g := readIn()
		stub.ranges = nil
		c, w := ctx(lead, &g, "/api/v1/analytics/projects/overview", nil)
		a.getProjectsOverview(c)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		c, w = ctx(lead, &g, "/api/v1/analytics/users/1/projects", gin.Params{{Key: "id", Value: id(reader.ID)}})
		a.getUserProjects(c)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Len(t, stub.ranges, 2)
		for _, r := range stub.ranges {
			assert.False(t, r.AllProjects)
			assert.Equal(t, []uint{led.ID}, r.ProjectIDs)
		}

		for _, as := range []*models.User{lead, coordinator} {
			for _, pid := range []uint{inOther.ID, inDefault.ID, gone.ID, 999999} {
				stub.ranges = nil
				c, w = ctx(as, &g, "/api/v1/analytics/projects/x/overview", gin.Params{{Key: "id", Value: id(pid)}})
				a.getProjectOverview(c)
				assert.Equal(t, http.StatusNotFound, w.Code, "%s overview of %d: %s", as.Email, pid, w.Body.String())
				c, w = ctx(as, &g, "/api/v1/analytics/projects/x/members/1",
					gin.Params{{Key: "id", Value: id(pid)}, {Key: "user_id", Value: id(reader.ID)}})
				a.getProjectMemberUsage(c)
				assert.Equal(t, http.StatusNotFound, w.Code, "%s member of %d: %s", as.Email, pid, w.Body.String())
				assert.Empty(t, stub.ranges, "%s %d: refused before the service", as.Email, pid)
			}
		}
		rg := readIn(other.ID)
		for _, pid := range []uint{inDefault.ID, coordinated.ID} {
			c, w = ctx(reader, &rg, "/api/v1/analytics/projects/x/overview", gin.Params{{Key: "id", Value: id(pid)}})
			a.getProjectOverview(c)
			assert.Equal(t, http.StatusNotFound, w.Code, "a reader of Other, Default project %d", pid)
		}

		stub.ranges = nil
		for _, tc := range []struct {
			as  *models.User
			pid uint
		}{{lead, led.ID}, {coordinator, coordinated.ID}, {reader, inOther.ID}} {
			grants := g
			if tc.as == reader {
				grants = rg
			}
			c, w = ctx(tc.as, &grants, "/api/v1/analytics/projects/x/overview", gin.Params{{Key: "id", Value: id(tc.pid)}})
			a.getProjectOverview(c)
			require.Equal(t, http.StatusOK, w.Code, "%s overview: %s", tc.as.Email, w.Body.String())
			c, w = ctx(tc.as, &grants, "/api/v1/analytics/projects/x/members/1",
				gin.Params{{Key: "id", Value: id(tc.pid)}, {Key: "user_id", Value: id(reader.ID)}})
			a.getProjectMemberUsage(c)
			require.Equal(t, http.StatusOK, w.Code, "%s member: %s", tc.as.Email, w.Body.String())
		}
		require.Len(t, stub.ranges, 6)
		for i, want := range []uint{led.ID, led.ID, coordinated.ID, coordinated.ID, inOther.ID, inOther.ID} {
			assert.False(t, stub.ranges[i].AllProjects)
			assert.Equal(t, []uint{want}, stub.ranges[i].ProjectIDs, "one-project reads are scoped to the project in the path")
		}
	})
}
