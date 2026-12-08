package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/auth"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pinProjects is the projects service with the switches the App API reads.
type pinProjects struct {
	projects.Service
	require bool
}

func (*pinProjects) Enabled() bool          { return true }
func (p *pinProjects) RequireProject() bool { return p.require }

type pinAppResponse struct {
	Data struct {
		ID         string `json:"id"`
		Attributes struct {
			ProjectID        *uint  `json:"project_id"`
			BudgetCode       string `json:"budget_code"`
			ManagedByProject bool   `json:"managed_by_project"`
		} `json:"attributes"`
	} `json:"data"`
	Errors []struct {
		Code   string `json:"code"`
		Detail string `json:"detail"`
	} `json:"errors"`
}

func decodePinApp(t *testing.T, w *httptest.ResponseRecorder) pinAppResponse {
	t.Helper()
	var r pinAppResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &r), w.Body.String())
	return r
}

// POST and PATCH /apps take project_id (pin, re-pin, null unpins, omitted
// keeps), App responses carry project_id, budget_code and
// managed_by_project, and require_project refuses an unpinned create with
// 400 project_required.
func TestAppProjectPinAPI(t *testing.T) {
	api, db := setupTestAPI(t)
	fp := &pinProjects{}
	api.service.Projects = fp
	def, err := api.service.DefaultWorkspaceID()
	require.NoError(t, err)

	user := &models.User{Email: "pinapi@example.com", Name: "Pin", IsAdmin: true, EmailVerified: true}
	require.NoError(t, user.Create(db))
	p1 := &models.Project{Name: "P1", BudgetCode: "API-1", WorkspaceID: def}
	p2 := &models.Project{Name: "P2", BudgetCode: "API-2", WorkspaceID: def}
	require.NoError(t, db.Create(p1).Error)
	require.NoError(t, db.Create(p2).Error)

	body := func(attrs map[string]any) map[string]any {
		return map[string]any{"data": map[string]any{"type": "app", "attributes": attrs}}
	}

	w := performRequest(api.router, "POST", "/api/v1/apps", body(map[string]any{"name": "pinned", "user_id": user.ID, "project_id": p1.ID}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	created := decodePinApp(t, w)
	require.NotNil(t, created.Data.Attributes.ProjectID)
	assert.Equal(t, p1.ID, *created.Data.Attributes.ProjectID)
	assert.Equal(t, "API-1", created.Data.Attributes.BudgetCode)
	assert.False(t, created.Data.Attributes.ManagedByProject)
	path := "/api/v1/apps/" + created.Data.ID

	w = performRequest(api.router, "PATCH", path, body(map[string]any{"description": "kept"}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "API-1", decodePinApp(t, w).Data.Attributes.BudgetCode, "omitted keeps the pin")

	w = performRequest(api.router, "PATCH", path, body(map[string]any{"project_id": p2.ID}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "API-2", decodePinApp(t, w).Data.Attributes.BudgetCode)

	w = performRequest(api.router, "PATCH", path, body(map[string]any{"project_id": nil}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	unpinned := decodePinApp(t, w)
	assert.Nil(t, unpinned.Data.Attributes.ProjectID)
	assert.Empty(t, unpinned.Data.Attributes.BudgetCode)

	// A member App's project cannot change.
	member := &models.App{Name: "member", UserID: user.ID, ProjectID: &p1.ID, ManagedByProject: true}
	require.NoError(t, db.Create(member).Error)
	w = performRequest(api.router, "PATCH", fmt.Sprintf("/api/v1/apps/%d", member.ID), body(map[string]any{"project_id": p2.ID}))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, "managed_by_project", decodePinApp(t, w).Errors[0].Code)
	w = performRequest(api.router, "GET", fmt.Sprintf("/api/v1/apps/%d", member.ID), nil)
	got := decodePinApp(t, w)
	assert.True(t, got.Data.Attributes.ManagedByProject)
	assert.Equal(t, "API-1", got.Data.Attributes.BudgetCode)

	// require_project: an unpinned create is refused, a pinned one is not.
	fp.require = true
	w = performRequest(api.router, "POST", "/api/v1/apps", body(map[string]any{"name": "unpinned", "user_id": user.ID}))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Equal(t, "project_required", decodePinApp(t, w).Errors[0].Code)
	w = performRequest(api.router, "POST", "/api/v1/apps", body(map[string]any{"name": "pinned2", "user_id": user.ID, "project_id": p2.ID}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	// Approving an unpinned App is refused the same way.
	w = performRequest(api.router, "POST", path+"/activate-credential", nil)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Equal(t, "project_required", decodePinApp(t, w).Errors[0].Code)
}

// Pinning is an administrator's decision: apps:publish and projects:read.
func TestAuthorizeAppProject(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := apitest.SetupTestDB(t)
	svc := apitest.SetupTestService(db)
	a := &API{service: svc, config: &auth.Config{}}

	run := func(perms authz.Set) (bool, int) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		authz.WithContext(c, authz.NewContext(99, false, func() (authz.Set, error) { return perms, nil }))
		ok := a.authorizeAppProject(c, 0)
		return ok, w.Code
	}
	ok, code := run(authz.NewSet(authz.Write("apps"), authz.Read("projects")))
	assert.False(t, ok, "an App editor without publish")
	assert.Equal(t, http.StatusForbidden, code)
	ok, _ = run(authz.NewSet(authz.Publish("apps")))
	assert.False(t, ok, "publish without projects:read")
	ok, _ = run(authz.NewSet(authz.Publish("apps"), authz.Read("projects")))
	assert.True(t, ok)
}
