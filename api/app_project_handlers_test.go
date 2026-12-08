package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/auth"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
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

// A Workspace move keeps a pin only inside the App's Workspace: moving a
// pinned App is refused unless the same request unpins it or pins it to a
// project in the destination.
func TestAppProjectPinnedMove(t *testing.T) {
	api, db := setupTestAPI(t)
	api.service.Projects = &pinProjects{}
	def, err := api.service.DefaultWorkspaceID()
	require.NoError(t, err)
	other := &models.Workspace{Name: "Other"}
	require.NoError(t, db.Create(other).Error)

	user := &models.User{Email: "pinmove@example.com", Name: "Mover", IsAdmin: true, EmailVerified: true}
	require.NoError(t, user.Create(db))
	here := &models.Project{Name: "Here", BudgetCode: "MOVE-A", WorkspaceID: def}
	there := &models.Project{Name: "There", BudgetCode: "MOVE-B", WorkspaceID: other.ID}
	require.NoError(t, db.Create(here).Error)
	require.NoError(t, db.Create(there).Error)
	body := func(attrs map[string]any) map[string]any {
		return map[string]any{"data": map[string]any{"type": "app", "attributes": attrs}}
	}
	create := func(name string) string {
		w := performRequest(api.router, "POST", "/api/v1/apps", body(map[string]any{"name": name, "user_id": user.ID, "project_id": here.ID}))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		return "/api/v1/apps/" + decodePinApp(t, w).Data.ID
	}
	workspaceOf := func(path string) uint {
		var app models.App
		id, err := strconv.ParseUint(path[len("/api/v1/apps/"):], 10, 32)
		require.NoError(t, err)
		require.NoError(t, db.First(&app, uint(id)).Error)
		return app.WorkspaceID
	}

	path := create("moved")
	w := performRequest(api.router, "PATCH", path, body(map[string]any{"workspace_id": other.ID}))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "unpin it")
	assert.NotEqual(t, other.ID, workspaceOf(path), "the App stays where it was")

	w = performRequest(api.router, "PATCH", path, body(map[string]any{"workspace_id": other.ID, "project_id": there.ID}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "MOVE-B", decodePinApp(t, w).Data.Attributes.BudgetCode)
	assert.Equal(t, other.ID, workspaceOf(path))

	path = create("unpinned on move")
	w = performRequest(api.router, "PATCH", path, body(map[string]any{"workspace_id": other.ID, "project_id": nil}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Nil(t, decodePinApp(t, w).Data.Attributes.ProjectID)
}

// PUT /apps/by-external-id compares project_id as it compares team_id: sent,
// a change is applied (alone too) and the same again is a no-op; null
// unpins; omitted keeps. Under require_project the Operator creates Apps
// by sending a pin.
func TestAppProjectByExternalID(t *testing.T) {
	db := apitest.SetupTestDB(t)
	f := newAppExtFixture(t, db)
	fp := &pinProjects{}
	f.api.service.Projects = fp
	def, err := f.api.service.DefaultWorkspaceID()
	require.NoError(t, err)
	p1 := &models.Project{Name: "P1", BudgetCode: "EXT-1", WorkspaceID: def}
	p2 := &models.Project{Name: "P2", BudgetCode: "EXT-2", WorkspaceID: def}
	require.NoError(t, db.Create(p1).Error)
	require.NoError(t, db.Create(p2).Error)
	path := appByExt + "apps/pinned-by-operator"

	w := f.do(http.MethodPut, path, f.body("Op app", map[string]interface{}{"project_id": p1.ID}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Equal(t, "EXT-1", decodeApp(t, w).Attributes.BudgetCode)

	updates := f.count(services.TopicAppUpdated)
	w = f.do(http.MethodPut, path, f.body("Op app", map[string]interface{}{"project_id": p1.ID}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, updates, f.count(services.TopicAppUpdated), "the same pin is a no-op")

	w = f.do(http.MethodPut, path, f.body("Op app", map[string]interface{}{"project_id": p2.ID}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "EXT-2", decodeApp(t, w).Attributes.BudgetCode, "a pin change alone is applied")

	w = f.do(http.MethodPut, path, f.body("Op app", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "EXT-2", decodeApp(t, w).Attributes.BudgetCode, "omitted keeps the pin")

	w = f.do(http.MethodPut, path, f.body("Op app", map[string]interface{}{"project_id": nil}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Nil(t, decodeApp(t, w).Attributes.ProjectID, "null unpins")

	fp.require = true
	w = f.do(http.MethodPut, appByExt+"apps/unpinned-op", f.body("Unpinned", nil))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "project_required")
	w = f.do(http.MethodPut, appByExt+"apps/pinned-op", f.body("Pinned", map[string]interface{}{"project_id": p1.ID}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
}
