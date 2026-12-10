package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/group_access"
)

// Workspaces .53: the admin nav counts Workspace roles, as the route gate
// does. A user whose only roles are scoped to one Workspace gets the admin
// surface and the entries for the Workspace resources they hold there;
// entries for global resources stay hidden.
func TestNavManifest_WorkspaceScopedUser(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := apitest.SetupTestDB(t)
	service := apitest.SetupTestService(db)
	service.GroupAccessService = group_access.NewService(db)
	cfg := apitest.SetupTestAuthConfig(db, service)
	authService := apitest.SetupTestAuthService(db, service)
	a := NewAPI(service, true, authService, cfg, nil, emptyFile, nil)

	u := models.NewUser()
	u.Email, u.Name, u.Password, u.EmailVerified = "scoped@nav.test", "Scoped", "hash", true
	require.NoError(t, u.Create(db))

	manifest := func(grants authz.Grants) NavManifest {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/common/nav", nil)
		c.Set("user", u)
		authz.WithContext(c, authz.NewGrantsContext(u.ID, false, func() (authz.Grants, error) { return grants, nil }))
		a.getNavManifest(c)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var m NavManifest
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &m))
		return m
	}

	scoped := manifest(authz.Grants{
		Global: authz.NewSet(),
		Workspaces: map[uint]authz.Set{2: authz.NewSet(
			authz.Read("llms"), authz.Write("llms"), authz.Read("tools"), authz.Read("datasources"),
			// A global permission in a Workspace set grants nothing (D2).
			authz.Read("users"),
		)},
	})
	assert.Contains(t, labels(scoped.Surfaces), "Admin", "a Workspace role shows the admin surface")
	for _, id := range []string{"llms", "tools", "datasources"} {
		assert.NotNil(t, find(scoped.Admin, id), "entry %s", id)
	}
	assert.Nil(t, find(scoped.Admin, "users"), "a global-only entry stays hidden")
	assert.Nil(t, find(scoped.Admin, "filters"), "an entry for a permission held nowhere stays hidden")

	none := manifest(authz.Grants{Global: authz.NewSet()})
	assert.NotContains(t, labels(none.Surfaces), "Admin")
	assert.Empty(t, none.Admin)

	global := manifest(authz.Grants{Global: authz.NewSet(authz.Read("users"))})
	assert.NotNil(t, find(global.Admin, "users"), "a global role still shows global entries")
}

// A Project Lead or Coordinator with no permission gets the admin surface
// and the Projects entry only (midsommar-clean-uise.13); without a project
// role and without projects read the entry stays hidden.
func TestNavManifest_ProjectRoleHolder(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := apitest.SetupTestDB(t)
	service := apitest.SetupTestService(db)
	service.GroupAccessService = group_access.NewService(db)
	cfg := apitest.SetupTestAuthConfig(db, service)
	authService := apitest.SetupTestAuthService(db, service)
	a := NewAPI(service, true, authService, cfg, nil, emptyFile, nil)

	u := models.NewUser()
	u.Email, u.Name, u.Password, u.EmailVerified = "coordinator@nav.test", "Coordinator", "hash", true
	require.NoError(t, u.Create(db))

	manifest := func(grants authz.Grants, roles map[uint]string) NavManifest {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/common/nav", nil)
		c.Set("user", u)
		x := authz.NewGrantsContext(u.ID, false, func() (authz.Grants, error) { return grants, nil })
		if roles != nil {
			x.WithProjectRoles(func() (map[uint]string, error) { return roles, nil })
		}
		authz.WithContext(c, x)
		a.getNavManifest(c)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var m NavManifest
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &m))
		return m
	}

	coordinator := manifest(authz.Grants{Global: authz.NewSet()}, map[uint]string{7: authz.ProjectCoordinator})
	assert.Contains(t, labels(coordinator.Surfaces), "Admin", "a project role shows the admin surface")
	assert.NotNil(t, find(coordinator.Admin, "projects"))
	assert.Nil(t, find(coordinator.Admin, "users"), "a project role opens nothing else")
	assert.Nil(t, find(coordinator.Admin, "dashboard"))

	none := manifest(authz.Grants{Global: authz.NewSet(authz.Read("users"))}, nil)
	assert.NotNil(t, find(none.Admin, "users"))
	assert.Nil(t, find(none.Admin, "projects"), "no projects read and no project role: no Projects entry")

	reader := manifest(authz.Grants{Global: authz.NewSet(), Workspaces: map[uint]authz.Set{2: authz.NewSet(authz.Read("projects"))}}, nil)
	assert.NotNil(t, find(reader.Admin, "projects"), "projects read in a Workspace shows the entry")

	// Settings > Projects is global configuration (midsommar-clean-uise.14):
	// neither a project role nor a Workspace grant shows it.
	assert.Nil(t, find(coordinator.Admin, "project-settings"), "a project role does not open Settings > Projects")
	assert.Nil(t, find(reader.Admin, "project-settings"), "projects read in a Workspace does not open Settings > Projects")
	global := manifest(authz.Grants{Global: authz.NewSet(authz.Read("projects"))}, nil)
	assert.Equal(t, config.IsEnterprise(), find(global.Admin, "project-settings") != nil,
		"global projects read shows Settings > Projects in the Enterprise Edition")
}
