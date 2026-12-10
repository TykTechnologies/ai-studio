package api

import (
	"bytes"
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/auth"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// offProjects is a projects service without the Enterprise feature, as the
// Community Edition stub answers.
type offProjects struct{ projects.Service }

func (offProjects) Enabled() bool { return false }

// The export routes answer CSV, refuse bad parameters and ranges over 366
// days, and answer 402 without the Enterprise projects feature.
func TestProjectExportRoutes(t *testing.T) {
	api, db := setupTestAPI(t)
	user := &models.User{Email: "export@example.com", Name: "Exporter", IsAdmin: true, EmailVerified: true}
	require.NoError(t, user.Create(db))
	p := &models.Project{Name: "Export", BudgetCode: "EXP-1"}
	require.NoError(t, db.Create(p).Error)
	require.NoError(t, db.Create(&models.LLMChatRecord{
		TimeStamp: time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), UserID: user.ID, ProjectID: &p.ID,
		BudgetCode: "EXP-1", Cost: 25000, PromptTokens: 3, TotalTokens: 3,
	}).Error)

	// The Community Edition answer, in either build: an Enterprise build
	// registers the real service.
	api.service.Projects = offProjects{}
	w := performRequest(api.router, "GET", "/api/v1/analytics/projects/export/chargeback?start_date=2026-01-01&end_date=2026-01-31", nil)
	assert.Equal(t, http.StatusPaymentRequired, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "enterprise")

	api.service.Projects = &pinProjects{}
	w = performRequest(api.router, "GET", "/api/v1/analytics/projects/export/chargeback?start_date=2026-01-01&end_date=2026-01-31", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "text/csv; charset=utf-8", w.Header().Get("Content-Type"))
	assert.Contains(t, w.Header().Get("Content-Disposition"), "chargeback_20260101_20260131.csv")
	rows, err := csv.NewReader(bytes.NewReader(w.Body.Bytes())).ReadAll()
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, []string{"2026-01-01", "2026-01-31", "EXP-1"}, rows[1][:3])
	assert.Equal(t, "2.50000000", rows[1][len(rows[1])-1])

	// end_date alone: the 30 days up to it (it used to start 30 days before
	// today and fail as reversed).
	w = performRequest(api.router, "GET", "/api/v1/analytics/projects/export/chargeback?end_date=2026-01-10", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Header().Get("Content-Disposition"), "chargeback_20251212_20260110.csv")
	assert.Contains(t, w.Body.String(), "EXP-1")

	w = performRequest(api.router, "GET", "/api/v1/analytics/projects/export/records?start_date=2026-01-01&end_date=2026-01-31", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "EXP-1")
	assert.Contains(t, w.Header().Get("Content-Disposition"), "project_spend_records_")

	for _, q := range []string{
		"start_date=2025-01-01&end_date=2026-01-02", // 367 days
		"start_date=2026-01-02&end_date=2026-01-01", // reversed
		"start_date=01/01/2026",                     // format
		"start_date=2026-01-01&period=year",         // period
		"start_date=2026-01-01&by=app",              // split
		"start_date=2026-01-01&project_id=abc",      // id
		"start_date=2026-01-01&project_id=0",        // id
		"start_date=2026-01-01&project_id=-1",       // id
	} {
		w = performRequest(api.router, "GET", "/api/v1/analytics/projects/export/chargeback?"+q, nil)
		assert.Equal(t, http.StatusBadRequest, w.Code, q)
	}
	w = performRequest(api.router, "GET", "/api/v1/analytics/projects/export/chargeback?start_date=2024-01-01&end_date=2024-12-31", nil)
	assert.Equal(t, http.StatusOK, w.Code, "a leap year is 366 days")
}

// The caller exports the projects in Workspaces where they hold
// projects:read (stored 0 counts as the Default) and the projects they are
// a Lead or Coordinator of; nothing readable is 403 and a project_id outside
// the set is 404.
func TestReadableProjects(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := apitest.SetupTestDB(t)
	svc := apitest.SetupTestService(db)
	svc.Projects = &pinProjects{}
	a := &API{service: svc, config: &auth.Config{}}
	def, err := svc.DefaultWorkspaceID()
	require.NoError(t, err)
	other := &models.Workspace{Name: "Other"}
	require.NoError(t, db.Create(other).Error)

	inDefault := &models.Project{Name: "D", BudgetCode: "RD-1"} // stored 0
	inDefault2 := &models.Project{Name: "D2", BudgetCode: "RD-2", WorkspaceID: def}
	inOther := &models.Project{Name: "O", BudgetCode: "RO-1", WorkspaceID: other.ID}
	led := &models.Project{Name: "L", BudgetCode: "RL-1", WorkspaceID: other.ID}
	gone := &models.Project{Name: "G", BudgetCode: "RG-1", WorkspaceID: other.ID}
	for _, p := range []*models.Project{inDefault, inDefault2, inOther, led, gone} {
		require.NoError(t, db.Create(p).Error)
	}
	lead := &models.User{Email: "lead@example.com", Name: "Lead"}
	require.NoError(t, lead.Create(db))
	require.NoError(t, db.Create(&models.ProjectRole{ProjectID: led.ID, UserID: lead.ID, Role: "lead"}).Error)
	require.NoError(t, db.Create(&models.ProjectRole{ProjectID: gone.ID, UserID: lead.ID, Role: "lead"}).Error)
	require.NoError(t, db.Delete(gone).Error)

	run := func(user *models.User, g authz.Grants, query string) (bool, []uint, int) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/api/v1/analytics/projects/export/chargeback?"+query, nil)
		if user != nil {
			c.Set("user", user)
		}
		authz.WithContext(c, authz.NewGrantsContext(99, false, func() (authz.Grants, error) { return g, nil }))
		f, ok := a.projectExportFilter(c)
		return ok, f.ProjectIDs, w.Code
	}
	readIn := func(ws ...uint) authz.Grants {
		g := authz.Grants{Global: authz.NewSet(), Workspaces: map[uint]authz.Set{}}
		for _, id := range ws {
			g.Workspaces[id] = authz.NewSet(authz.Read("projects"))
		}
		return g
	}

	ok, ids, _ := run(nil, authz.GlobalGrants(authz.NewSet(authz.Read("projects"))), "")
	assert.True(t, ok)
	assert.Nil(t, ids, "a global grant reads every project")

	ok, ids, _ = run(nil, readIn(def), "")
	assert.True(t, ok)
	assert.ElementsMatch(t, []uint{inDefault.ID, inDefault2.ID}, ids)

	ok, ids, _ = run(lead, readIn(def), "")
	assert.True(t, ok)
	assert.ElementsMatch(t, []uint{inDefault.ID, inDefault2.ID, led.ID}, ids, "plus the led project, not the deleted one")

	ok, ids, _ = run(lead, readIn(), "")
	assert.True(t, ok)
	assert.Equal(t, []uint{led.ID}, ids, "a Lead without projects:read")

	ok, _, code := run(&models.User{ID: 0}, readIn(), "")
	assert.False(t, ok)
	assert.Equal(t, http.StatusForbidden, code)

	ok, ids, _ = run(lead, readIn(other.ID), "project_id="+exportUintStr(led.ID))
	assert.True(t, ok)
	assert.Equal(t, []uint{led.ID}, ids)

	ok, _, code = run(lead, readIn(), "project_id="+exportUintStr(inOther.ID))
	assert.False(t, ok)
	assert.Equal(t, http.StatusNotFound, code)
}

func exportUintStr(v uint) string { return strconv.FormatUint(uint64(v), 10) }
