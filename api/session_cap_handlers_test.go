package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

func TestSessionCaps_CommunityAnswers402(t *testing.T) {
	if budget.IsEnterpriseAvailable() {
		t.Skip("Enterprise build")
	}
	api, admin, _ := setupAuthzAPI(t)
	for _, method := range []string{"GET", "PUT"} {
		for _, path := range []string{"/projects/1", "/agent-types/codex"} {
			w := apitest.PerformAuthRequest(api.router, method, "/api/v1"+path+"/session-caps", json.RawMessage(`{"caps":[{"amount":1}]}`), admin.APIKey)
			assert.Equal(t, http.StatusPaymentRequired, w.Code, "%s %s: %s", method, path, w.Body.String())
		}
	}
}

func TestSessionCaps_API(t *testing.T) {
	withEnterpriseBudgets(t)
	api, admin, member := setupAuthzAPI(t)
	db := api.service.DB
	api.service.Projects = &roleSpy{db: db}
	require.NoError(t, models.EnsureAgentTypes(db))
	p := &models.Project{Name: "P", BudgetCode: "P-1"}
	require.NoError(t, db.Create(p).Error)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		return apitest.PerformAuthRequest(api.router, method, "/api/v1"+path+"/session-caps", json.RawMessage(body), admin.APIKey)
	}
	view := func(w *httptest.ResponseRecorder) SessionCapsView {
		t.Helper()
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var out SessionCapsResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return out.Data
	}
	project := fmt.Sprintf("/projects/%d", p.ID)
	for _, path := range []string{project, "/agent-types/codex"} {
		got := view(do("GET", path, `{}`))
		assert.Equal(t, []SessionCap{}, got.Caps, "none, not null")
		require.NotNil(t, got.SomeEdgesWithoutSessionCaps)
		assert.False(t, *got.SomeEdgesWithoutSessionCaps)

		set := []SessionCap{{Amount: 1.5}}
		assert.Equal(t, set, view(do("PUT", path, `{"caps":[{"amount":1.5}]}`)).Caps)
		for body, want := range map[string]string{
			`{"caps":[{"amount":0}]}`:                               "above 0",
			`{"caps":[{"amount":-1}]}`:                              "above 0",
			`{"caps":[{"amount":1e999}]}`:                           "malformed",
			`{"caps":[{"amount":"NaN"}]}`:                           "malformed",
			`{"caps":[{}]}`:                                         "above 0",
			`{"caps":[{"amount":1},{"amount":2}]}`:                  "only one",
			`{"caps":[{"amount":1,"autonomy_class":"bold"}]}`:       "every session, or for the autonomous ones",
			`{"caps":[{"amount":0,"autonomy_class":"autonomous"}]}`: "above 0",
			`{"caps":[{"amount":1,"action":"downgrade"}]}`:          "malformed",
			`{}`: "caps is required",
		} {
			w := do("PUT", path, body)
			assert.Equal(t, http.StatusBadRequest, w.Code, body)
			assert.Contains(t, w.Body.String(), want, body)
		}
		assert.Equal(t, set, view(do("GET", path, `{}`)).Caps, "a refused change changes nothing")
	}

	// A Lead or Coordinator reads the caps, and sets none.
	for role, reads := range map[string]int{authz.ProjectLead: http.StatusOK, authz.ProjectCoordinator: http.StatusOK, "": http.StatusForbidden} {
		api.service.Projects = &roleSpy{db: db, roles: map[uint]map[uint]string{member.ID: {p.ID: role}}}
		for method, want := range map[string]int{"GET": reads, "PUT": http.StatusForbidden} {
			w := apitest.PerformAuthRequest(api.router, method, "/api/v1"+project+"/session-caps", json.RawMessage(`{"caps":[{"amount":1}]}`), member.APIKey)
			assert.Equal(t, want, w.Code, "%s %q", method, role)
		}
	}

	require.NoError(t, db.Create(&models.EdgeInstance{EdgeID: "old", Status: models.EdgeStatusConnected}).Error)
	got := view(do("GET", project, `{}`))
	assert.True(t, *got.SomeEdgesWithoutSessionCaps)
	require.Len(t, got.EdgesWithoutSessionCaps, 1)
	assert.Equal(t, "old", got.EdgesWithoutSessionCaps[0].EdgeID)

	// A Microgateway that only has the cap for every session is named once there is
	// one for autonomous sessions.
	require.NoError(t, db.Model(&models.EdgeInstance{}).Where("edge_id = ?", "old").
		Updates(&models.EdgeInstance{Metadata: map[string]any{models.EdgeMetadataCapabilities: models.EdgeCapabilitySessionCaps}}).Error)
	assert.False(t, *view(do("GET", project, `{}`)).SomeEdgesWithoutSessionCaps)
	both := []SessionCap{{Amount: 2}, {Amount: 1, AutonomyClass: "autonomous"}}
	got = view(do("PUT", project, `{"caps":[{"amount":1,"autonomy_class":"autonomous"},{"amount":2}]}`))
	assert.Equal(t, both, got.Caps)
	assert.True(t, *got.SomeEdgesWithoutSessionCaps)

	assert.Empty(t, view(do("PUT", project, `{"caps":[]}`)).Caps)
	for _, path := range []string{"/projects/9999", "/agent-types/nope"} {
		assert.Equal(t, http.StatusNotFound, do("GET", path, `{}`).Code, path)
		assert.Equal(t, http.StatusNotFound, do("PUT", path, `{"caps":[{"amount":1}]}`).Code, path)
	}
}

// Caps need what the project or agent type itself needs.
func TestSessionCaps_Permissions(t *testing.T) {
	withEnterpriseBudgets(t)
	f := newWorkspaceFixture(t)
	require.NoError(t, models.EnsureAgentTypes(f.db))
	p := &models.Project{Name: "P", BudgetCode: "P-1", WorkspaceID: f.def}
	require.NoError(t, f.db.Create(p).Error)
	f.api.service.Projects = &roleSpy{db: f.db}
	run := func(grants authz.Grants, method, path string) (int, string) {
		engine := gin.New()
		g := engine.Group("/api/v1", func(c *gin.Context) {
			c.Set("user", &models.User{ID: 7})
			authz.WithContext(c, authz.NewGrantsContext(7, false, func() (authz.Grants, error) { return grants, nil }))
		}, f.api.requireRoutePermission())
		f.api.routePerms = nil
		f.api.registerSessionCapRoutes(f.api.permGroup(g))
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, httptest.NewRequest(method, "/api/v1"+path+"/session-caps", strings.NewReader(`{"caps":[{"amount":1}]}`)))
		return w.Code, w.Body.String()
	}
	require.NoError(t, f.db.Create(&models.EdgeInstance{EdgeID: "old", Status: models.EdgeStatusConnected}).Error)
	project := fmt.Sprintf("/projects/%d", p.ID)
	for path, resource := range map[string]string{project: "projects", "/agent-types/codex": "agent-types"} {
		reader, writer := authz.GlobalGrants(authz.NewSet(authz.Read(resource))), authz.GlobalGrants(authz.NewSet(authz.Read(resource), authz.Write(resource)))
		for want, c := range map[int][]struct {
			grants authz.Grants
			method string
		}{
			http.StatusOK:        {{reader, "GET"}, {writer, "PUT"}},
			http.StatusForbidden: {{authz.GlobalGrants(authz.NewSet()), "GET"}, {reader, "PUT"}, {authz.GlobalGrants(authz.NewSet(authz.Write("users"))), "PUT"}},
		} {
			for _, c := range c {
				code, body := run(c.grants, c.method, path)
				assert.Equal(t, want, code, "%s %s: %s", c.method, path, body)
				assert.NotContains(t, body, `"old"`, "Microgateways are named with edges:read only")
			}
		}
	}
	other := authz.Grants{Global: authz.NewSet(), Workspaces: map[uint]authz.Set{f.w1: authz.NewSet(authz.Read("projects"), authz.Write("projects"))}}
	for _, method := range []string{"GET", "PUT"} {
		code, _ := run(other, method, project)
		assert.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, code, "%s from another Workspace", method)
	}
}
