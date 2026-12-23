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
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// withEnterpriseBudgets makes the budget feature available in a Community
// build of the tests.
func withEnterpriseBudgets(t *testing.T) {
	if budget.IsEnterpriseAvailable() {
		return
	}
	community := budget.NewService(nil, nil)
	budget.RegisterEnterpriseFactory(func(*gorm.DB, budget.NotificationService) budget.Service { return community })
	t.Cleanup(func() { budget.RegisterEnterpriseFactory(nil) })
}

func TestIdentityBudgets_API(t *testing.T) {
	withEnterpriseBudgets(t)
	api, admin, member := setupAuthzAPI(t)
	db := api.service.DB
	do := func(user *models.User, method, path string, body any) (int, map[string]any) {
		w := apitest.PerformAuthRequest(api.router, method, "/api/v1/identity-budgets"+path, body, user.APIKey)
		var out map[string]any
		if w.Body.Len() > 0 {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), w.Body.String())
		}
		return w.Code, out
	}
	userPath := fmt.Sprintf("/user/%d", member.ID)

	// Reading needs users:read, writing users:write.
	for _, r := range [][2]string{{"GET", ""}, {"PUT", userPath}, {"DELETE", userPath}} {
		code, _ := do(member, r[0], r[1], map[string]any{"amount": 1})
		assert.Equal(t, http.StatusForbidden, code, r)
	}

	code, out := do(admin, "PUT", userPath, map[string]any{"amount": 12.5, "budget_period": "daily"})
	require.Equal(t, http.StatusOK, code, out)
	assert.Equal(t, "Member", out["name"])
	assert.Equal(t, 12.5, out["amount"])
	assert.Equal(t, "daily", out["budget_period"])
	// An agent type is free text and may hold a slash.
	code, out = do(admin, "PUT", "/agent_type/team%2Freviewer", map[string]any{"amount": 0})
	require.Equal(t, http.StatusOK, code, out)
	assert.Equal(t, "team/reviewer", out["key"])
	assert.Equal(t, true, out["blocked"])

	for _, tc := range []struct {
		path string
		body map[string]any
		want int
	}{
		{userPath, map[string]any{}, 400}, // no amount
		{userPath, map[string]any{"amount": -1}, 400},
		{userPath, map[string]any{"amount": 1, "budget_period": "yearly"}, 400},
		{"/app/1", map[string]any{"amount": 1}, 400},
		{"/agent_type/", map[string]any{"amount": 1}, 400},
		{"/user/99999", map[string]any{"amount": 1}, 404},
	} {
		code, out = do(admin, "PUT", tc.path, tc.body)
		assert.Equal(t, tc.want, code, "%s %v: %v", tc.path, tc.body, out)
	}

	code, out = do(admin, "GET", "", nil)
	require.Equal(t, http.StatusOK, code, out)
	assert.Len(t, out["data"], 2)
	assert.Equal(t, false, out["some_edges_without_identity_budgets"])

	// A Microgateway that does not report the capability is named.
	edge := &models.EdgeInstance{EdgeID: "old", Namespace: "default", Status: models.EdgeStatusConnected}
	require.NoError(t, db.Create(edge).Error)
	_, out = do(admin, "GET", "", nil)
	assert.Equal(t, true, out["some_edges_without_identity_budgets"])
	assert.Len(t, out["edges_without_identity_budgets"], 1)
	require.NoError(t, db.Migrator().DropTable(&models.EdgeInstance{}))
	code, out = do(admin, "GET", "", nil)
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, out, "some_edges_without_identity_budgets")
	assert.Nil(t, out["some_edges_without_identity_budgets"], "unknown")

	code, _ = do(admin, "DELETE", "/agent_type/team%2Freviewer", nil)
	assert.Equal(t, http.StatusNoContent, code)
	code, _ = do(admin, "DELETE", "/agent_type/team%2Freviewer", nil)
	assert.Equal(t, http.StatusNotFound, code)
}

// Which Microgateways do not enforce the budgets is for callers who may read
// the Microgateways everywhere, as GET /edges; that there are some is for
// everyone who sees the budgets.
func TestIdentityBudgets_OlderEdgesNamedToEdgeReaders(t *testing.T) {
	withEnterpriseBudgets(t)
	f := newWorkspaceFixture(t)
	require.NoError(t, f.db.Create(&models.EdgeInstance{EdgeID: "edge-secret-name", Status: models.EdgeStatusConnected}).Error)
	for name, tc := range map[string]struct {
		grants authz.Grants
		named  bool
	}{
		"users:read only": {authz.GlobalGrants(authz.NewSet(authz.Read("users"))), false},
		"and edges:read":  {authz.GlobalGrants(authz.NewSet(authz.Read("users"), authz.Read("edges"))), true},
		"edges:read in a Workspace only": {authz.Grants{Global: authz.NewSet(authz.Read("users")),
			Workspaces: map[uint]authz.Set{f.w1: authz.NewSet(authz.Read("edges"))}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			engine := gin.New()
			g := engine.Group("/api/v1", func(c *gin.Context) {
				c.Set("user", &models.User{ID: 7})
				authz.WithContext(c, authz.NewGrantsContext(7, false, func() (authz.Grants, error) { return tc.grants, nil }))
			}, f.api.requireRoutePermission())
			g.GET("/identity-budgets", f.api.listIdentityBudgets)
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/identity-budgets", nil))
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), `"some_edges_without_identity_budgets":true`)
			assert.Equal(t, tc.named, strings.Contains(w.Body.String(), "edge-secret-name"), w.Body.String())
		})
	}
}

func TestIdentityBudgets_CommunityAnswers402(t *testing.T) {
	if budget.IsEnterpriseAvailable() {
		t.Skip("Enterprise build")
	}
	api, admin, _ := setupAuthzAPI(t)
	for _, r := range [][2]string{{"GET", ""}, {"PUT", "/user/1"}, {"DELETE", "/user/1"}} {
		w := apitest.PerformAuthRequest(api.router, r[0], "/api/v1/identity-budgets"+r[1], map[string]any{"amount": 1}, admin.APIKey)
		assert.Equal(t, http.StatusPaymentRequired, w.Code, "%v: %s", r, w.Body.String())
	}
}
