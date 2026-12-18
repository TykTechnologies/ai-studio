package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/model_router"
	"github.com/TykTechnologies/midsommar/v2/services/performance"
)

// perfFixture is the workspace fixture with an LLM in W1 and one in W2,
// both with rollups for model "gpt-4o" in the last hours, a model router in
// W2, and the performance routes behind the real route gate, as api.go
// registers them (under /api/v1/zz: the API already holds the real
// routes).
type perfFixture struct {
	*workspaceFixture
	llm1, llm2 models.LLM
	router     models.ModelRouter
	engine     *gin.Engine
	grants     authz.Grants
}

func newPerfFixture(t *testing.T) *perfFixture {
	t.Helper()
	f := &perfFixture{workspaceFixture: newWorkspaceFixture(t)}
	require.NoError(t, f.db.AutoMigrate(models.AnalyticsModels()...))
	f.llm1 = models.LLM{Name: "OpenAI prod", Vendor: models.OPENAI, WorkspaceID: f.w1}
	f.llm2 = models.LLM{Name: "Azure", Vendor: models.OPENAI, WorkspaceID: f.w2}
	require.NoError(t, f.db.Create(&f.llm1).Error)
	require.NoError(t, f.db.Create(&f.llm2).Error)
	f.router = models.ModelRouter{Name: "fast", Slug: "fast", WorkspaceID: f.w2}
	require.NoError(t, f.db.Create(&f.router).Error)
	f.api.service.ModelRouterService = model_router.NewService(f.db)

	hour := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	for _, l := range []models.LLM{f.llm1, f.llm2} {
		var e2e, ttft models.PerformanceHistogram
		for i := 0; i < 30; i++ {
			e2e.Observe(float64(900 + i))
			ttft.Observe(float64(300 + i))
		}
		require.NoError(t, f.db.Create(&[]models.PerformanceRollupHour{
			{LLMID: l.ID, Model: "gpt-4o", Hour: hour, Streaming: true, BucketVersion: models.PerformanceBucketVersion,
				Requests: 30, Metrics: models.PerformanceMetrics{EndToEnd: &e2e, TTFT: &ttft, ProviderTTFT: &ttft}},
			{LLMID: l.ID, Model: "gpt-4o", Hour: hour, BucketVersion: models.PerformanceBucketVersion, Attempts: 40, ProviderErrors: 10, RateLimited: 4},
		}).Error)
	}

	gin.SetMode(gin.TestMode)
	f.engine = gin.New()
	user := &models.User{ID: 7, Email: "probe@tyk.io"}
	group := f.engine.Group("/api/v1/zz", func(c *gin.Context) {
		c.Set("user", user)
		g := f.grants
		authz.WithContext(c, authz.NewGrantsContext(user.ID, false, func() (authz.Grants, error) { return g, nil }))
	}, f.api.requireRoutePermission())
	pr := f.api.permGroup(group)
	pr.InWorkspace().GET("/llms/:id/performance", authz.Read("llms"), f.api.getLLMPerformance)
	pr.InWorkspace().GET("/llms/:id/performance/series", authz.Read("llms"), f.api.getLLMPerformanceSeries)
	pr.InWorkspace().GET("/llms/:id/performance/breakdown", authz.Read("llms"), f.api.getLLMPerformanceBreakdown)
	pr.InWorkspace().GET("/llms/:id/performance/models", authz.Read("llms"), f.api.getLLMPerformanceModels)
	pr.InWorkspace().GET("/performance/llms", authz.Read("llms"), f.api.listLLMPerformance)
	pr.InWorkspace().GET("/performance/model-comparison", authz.Read("llms"), f.api.compareModelPerformance)
	pr.InWorkspace().GET("/model-routers/:id/performance", authz.Read("model-routers"),
		f.api.onVisibleObject("model-routers", &models.ModelRouter{}, authz.Read("model-routers"), modelRouterNotFound), f.api.getModelRouterPerformance)
	return f
}

func (f *perfFixture) get(t *testing.T, g authz.Grants, path string) (int, map[string]any) {
	t.Helper()
	f.grants = g
	w := httptest.NewRecorder()
	f.engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return w.Code, body
}

func (f *perfFixture) scoped(ws uint, perms ...authz.Permission) authz.Grants {
	return authz.Grants{Global: authz.NewSet(), Workspaces: map[uint]authz.Set{ws: authz.NewSet(perms...)}}
}

func dates() string {
	today := time.Now().UTC()
	return "start_date=" + today.AddDate(0, 0, -2).Format("2006-01-02") + "&end_date=" + today.Format("2006-01-02")
}

// The routes are registered Workspace-checked with the llms and
// model-routers read permissions.
func TestPerformanceRoutes_Registered(t *testing.T) {
	api, _ := setupTestAPI(t)
	for route, perm := range map[string]authz.Permission{
		"GET /api/v1/llms/:id/performance":           authz.Read("llms"),
		"GET /api/v1/llms/:id/performance/series":    authz.Read("llms"),
		"GET /api/v1/llms/:id/performance/breakdown": authz.Read("llms"),
		"GET /api/v1/llms/:id/performance/models":    authz.Read("llms"),
		"GET /api/v1/performance/llms":               authz.Read("llms"),
		"GET /api/v1/performance/model-comparison":   authz.Read("llms"),
		"GET /api/v1/model-routers/:id/performance":  authz.Read("model-routers"),
	} {
		e, ok := api.routePerms[route]
		require.True(t, ok, route)
		assert.True(t, e.inWorkspace, route)
		assert.Equal(t, []authz.Permission{perm}, e.permissions(nil), route)
	}
}

// LLM performance follows LLM read, which is read-global (Workspaces D4):
// llms:read in W1 reads W2's LLM; no llms read is 403; an unknown LLM 404.
func TestPerformanceLLMAccess(t *testing.T) {
	f := newPerfFixture(t)
	readW1 := f.scoped(f.w1, authz.Read("llms"))

	code, body := f.get(t, readW1, fmt.Sprintf("/api/v1/zz/llms/%d/performance?%s", f.llm2.ID, dates()))
	require.Equal(t, http.StatusOK, code)
	cur := body["data"].(map[string]any)["current"].(map[string]any)
	assert.Equal(t, 30.0, cur["requests"])
	assert.Equal(t, 0.25, cur["error_rate"])
	ttft := cur["metrics"].(map[string]any)["ttft"].(map[string]any)
	assert.Equal(t, 30.0, ttft["n"])
	assert.Nil(t, ttft["value"], "p95 needs 200 samples")
	code, body = f.get(t, readW1, fmt.Sprintf("/api/v1/zz/llms/%d/performance?%s&percentile=50", f.llm2.ID, dates()))
	require.Equal(t, http.StatusOK, code)
	ttft = body["data"].(map[string]any)["current"].(map[string]any)["metrics"].(map[string]any)["ttft"].(map[string]any)
	assert.NotNil(t, ttft["value"], "p50 needs 20")
	// An empty model is no filter; another model has no requests.
	for q, want := range map[string]float64{"model=&": 30, "model=other&": 0} {
		code, body = f.get(t, readW1, fmt.Sprintf("/api/v1/zz/llms/%d/performance?%s%s", f.llm2.ID, q, dates()))
		require.Equal(t, http.StatusOK, code, q)
		assert.Equal(t, want, body["data"].(map[string]any)["current"].(map[string]any)["requests"], q)
	}

	noLLMs := f.scoped(f.w1, authz.Read("apps"))
	for _, p := range []string{"", "/series?metric=ttft&", "/breakdown?", "/models?"} {
		path := fmt.Sprintf("/api/v1/zz/llms/%d/performance", f.llm1.ID)
		if p == "" {
			path += "?" + dates()
		} else {
			path += p + dates()
		}
		code, body := f.get(t, noLLMs, path)
		assert.Equal(t, http.StatusForbidden, code, path)
		assert.Nil(t, body["data"], "no data")
		code, _ = f.get(t, readW1, path)
		assert.Equal(t, http.StatusOK, code, path)
	}
	code, _ = f.get(t, readW1, "/api/v1/zz/llms/9999/performance?"+dates())
	assert.Equal(t, http.StatusNotFound, code)

	// Bad parameters.
	for _, q := range []string{"percentile=75&" + dates(), "start_date=x&end_date=y", ""} {
		code, _ := f.get(t, readW1, fmt.Sprintf("/api/v1/zz/llms/%d/performance?%s", f.llm1.ID, q))
		assert.Equal(t, http.StatusBadRequest, code, q)
	}
	code, _ = f.get(t, readW1, fmt.Sprintf("/api/v1/zz/llms/%d/performance/series?metric=latency&%s", f.llm1.ID, dates()))
	assert.Equal(t, http.StatusBadRequest, code)

	// The series, breakdown and models views answer data.
	code, body = f.get(t, readW1, fmt.Sprintf("/api/v1/zz/llms/%d/performance/series?metric=error_rate&%s", f.llm1.ID, dates()))
	require.Equal(t, http.StatusOK, code)
	pts := body["data"].(map[string]any)["points"].([]any)
	require.Len(t, pts, 1)
	assert.Equal(t, 0.25, pts[0].(map[string]any)["value"])
	code, body = f.get(t, readW1, fmt.Sprintf("/api/v1/zz/llms/%d/performance/models?%s", f.llm1.ID, dates()))
	require.Equal(t, http.StatusOK, code)
	ms := body["data"].(map[string]any)["models"].([]any)
	require.Len(t, ms, 1)
	assert.Equal(t, "gpt-4o", ms[0].(map[string]any)["model"])
}

// The lists hold every LLM the caller can read (all of them, LLMs being
// read-global), and nothing without llms read.
func TestPerformanceLists(t *testing.T) {
	f := newPerfFixture(t)
	readW1 := f.scoped(f.w1, authz.Read("llms"))

	code, body := f.get(t, readW1, "/api/v1/zz/performance/llms?"+dates())
	require.Equal(t, http.StatusOK, code)
	llms := body["data"].(map[string]any)["llms"].([]any)
	require.Len(t, llms, 2)
	ids := map[float64]bool{}
	for _, l := range llms {
		ids[l.(map[string]any)["llm"].(map[string]any)["id"].(float64)] = true
	}
	assert.True(t, ids[float64(f.llm1.ID)] && ids[float64(f.llm2.ID)])

	code, body = f.get(t, readW1, "/api/v1/zz/performance/model-comparison?model=gpt-4o&"+dates())
	require.Equal(t, http.StatusOK, code)
	rows := body["data"].(map[string]any)["llms"].([]any)
	assert.Len(t, rows, 2)
	// Each row carries its response filter hold average for the UI's note
	// (yve1.79): a key, null without phase timings.
	for _, r := range rows {
		m := r.(map[string]any)["metrics"].(map[string]any)
		require.Contains(t, m, "response_filter_hold_average")
		assert.Nil(t, m["response_filter_hold_average"], "the fixture has no phase timings")
	}
	code, body = f.get(t, readW1, "/api/v1/zz/performance/model-comparison?model=other&"+dates())
	require.Equal(t, http.StatusOK, code)
	assert.Empty(t, body["data"].(map[string]any)["llms"].([]any))
	code, _ = f.get(t, readW1, "/api/v1/zz/performance/model-comparison?"+dates())
	assert.Equal(t, http.StatusBadRequest, code)

	for _, p := range []string{"/api/v1/zz/performance/llms?", "/api/v1/zz/performance/model-comparison?model=gpt-4o&"} {
		code, _ := f.get(t, f.scoped(f.w1, authz.Read("apps")), p+dates())
		assert.Equal(t, http.StatusForbidden, code, p)
	}
}

// Router performance follows model-router read, Workspace-scoped: a W1
// reader gets 404 for W2's router, a W2 reader gets past the check (the
// router service then answers: 402 in the Community Edition). Targets that
// name LLMs also need llms:read (requireRouterLLMRead, as getModelRouter).
func TestPerformanceRouterAccess(t *testing.T) {
	f := newPerfFixture(t)
	path := fmt.Sprintf("/api/v1/zz/model-routers/%d/performance?%s", f.router.ID, dates())
	code, body := f.get(t, f.scoped(f.w1, authz.Read("model-routers")), path)
	assert.Equal(t, http.StatusNotFound, code)
	assert.Nil(t, body["data"])
	code, _ = f.get(t, f.scoped(f.w2, authz.Read("llms")), path)
	assert.Equal(t, http.StatusForbidden, code)
	code, _ = f.get(t, f.scoped(f.w2, authz.Read("model-routers")), path)
	assert.Equal(t, http.StatusPaymentRequired, code)
}

// A router whose targets name LLMs needs llms:read too (as getModelRouter);
// an empty router does not.
func TestPerformanceRouterLLMRead(t *testing.T) {
	f := newPerfFixture(t)
	withVendors := f.router
	withVendors.Pools = []*models.ModelPool{{Name: "main", Vendors: []*models.PoolVendor{{LLMID: f.llm2.ID, Weight: 1, Active: true}}}}
	empty := f.router
	router := &withVendors
	f.api.service.ModelRouterService = &mockModelRouterService{getRouterFunc: func(id uint) (*models.ModelRouter, error) {
		r := *router
		return &r, nil
	}}
	path := fmt.Sprintf("/api/v1/zz/model-routers/%d/performance?%s", f.router.ID, dates())

	code, body := f.get(t, f.scoped(f.w2, authz.Read("model-routers")), path)
	assert.Equal(t, http.StatusForbidden, code, "vendors without llms:read")
	assert.Nil(t, body["data"])

	code, body = f.get(t, f.scoped(f.w2, authz.Read("model-routers"), authz.Read("llms")), path)
	require.Equal(t, http.StatusOK, code)
	targets := body["data"].(map[string]any)["targets"].([]any)
	require.Len(t, targets, 1)
	assert.Equal(t, "Azure", targets[0].(map[string]any)["llm"].(map[string]any)["name"])

	router = &empty
	code, body = f.get(t, f.scoped(f.w2, authz.Read("model-routers")), path)
	require.Equal(t, http.StatusOK, code, "an empty router names no LLMs")
	assert.Empty(t, body["data"].(map[string]any)["targets"])
}

// A router's targets: its traffic per target (by router id) with share and
// error rate, the pool weight, the target's latency, and configured targets
// without traffic.
func TestPerformanceRouterTargets(t *testing.T) {
	f := newPerfFixture(t)
	llm3 := models.LLM{Name: "Idle", Vendor: models.OPENAI}
	require.NoError(t, f.db.Create(&llm3).Error)
	router := &models.ModelRouter{ID: f.router.ID, Pools: []*models.ModelPool{{Name: "main", Vendors: []*models.PoolVendor{
		{LLMID: f.llm1.ID, Weight: 3, Active: true}, {LLMID: f.llm2.ID, Weight: 1, Active: true}, {LLMID: llm3.ID, Weight: 1},
	}}}}
	hour := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	require.NoError(t, f.db.Create(&[]models.PerformanceRouterHour{
		{RouterKind: "model_router", RouterID: f.router.ID, LLMID: f.llm1.ID, Model: "gpt-4o", Hour: hour, Attempts: 30, ProviderErrors: 3},
		{RouterKind: "model_router", RouterID: f.router.ID, LLMID: f.llm2.ID, Model: "gpt-4o", Hour: hour, Attempts: 10},
		// Another router's traffic is not this one's.
		{RouterKind: "model_router", RouterID: f.router.ID + 1, LLMID: f.llm2.ID, Model: "gpt-4o", Hour: hour, Attempts: 99},
	}).Error)

	c, _ := f.ctx(nil, dates())
	w, err := f.api.performanceReader().Window(c.Request.Context(), time.Now().Add(-48*time.Hour), time.Now(), 50)
	require.NoError(t, err)
	targets, err := f.api.routerTargets(c, router, w)
	require.NoError(t, err)
	require.Len(t, targets, 3)

	first := targets[0]
	assert.Equal(t, f.llm1.ID, first.LLM.ID)
	assert.Equal(t, "OpenAI prod", first.LLM.Name)
	assert.Equal(t, "gpt-4o", first.Model)
	assert.Equal(t, "main", first.Pool)
	assert.Equal(t, 3, first.Weight)
	assert.Equal(t, int64(30), first.Attempts)
	assert.Equal(t, 0.75, *first.Share)
	assert.Equal(t, 0.1, *first.ErrorRate)
	assert.Equal(t, int64(30), first.Requests)
	assert.NotNil(t, first.ProviderTTFT.Value)
	assert.Equal(t, int64(30), first.EndToEnd.N)

	assert.Equal(t, 0.25, *targets[1].Share)
	idle := targets[2]
	assert.Equal(t, llm3.ID, idle.LLM.ID)
	assert.Zero(t, idle.Attempts)
	assert.Nil(t, idle.Share)
	assert.False(t, idle.Active)
	assert.Equal(t, performance.Value{}, idle.EndToEnd)

	// A router with no pools and no traffic has no targets (and reads no
	// LLM's rollups); traffic to an LLM it no longer lists is still shown.
	targets, err = f.api.routerTargets(c, &models.ModelRouter{ID: f.router.ID + 2}, w)
	require.NoError(t, err)
	assert.Empty(t, targets)
	targets, err = f.api.routerTargets(c, &models.ModelRouter{ID: f.router.ID + 1}, w)
	require.NoError(t, err)
	require.Len(t, targets, 1)
	assert.Equal(t, f.llm2.ID, targets[0].LLM.ID)
	assert.Empty(t, targets[0].Pool)
	assert.Equal(t, int64(99), targets[0].Attempts)
	assert.Equal(t, 1.0, *targets[0].Share)
	assert.NotNil(t, targets[0].EndToEnd.Value)
}
