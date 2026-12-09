package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// budget_period (TAS-46): the values the API accepts, and the ones it refuses
// with 400.
var (
	validBudgetPeriods   = []string{"", "monthly", "weekly", "daily"}
	invalidBudgetPeriods = []interface{}{"Weekly", "fortnightly", " daily", 7}
)

func appBody(attrs map[string]interface{}) map[string]interface{} {
	return map[string]interface{}{"data": map[string]interface{}{"type": "apps", "attributes": attrs}}
}

// App POST and PATCH accept the four values and refuse others; GET returns
// the stored value; a PATCH without budget_period keeps it.
func TestAppBudgetPeriodAttribute(t *testing.T) {
	api, db := setupTestAPI(t)
	user := &models.User{Email: "budget-period-app@example.com", Name: "Owner", IsAdmin: true, EmailVerified: true}
	require.NoError(t, user.Create(db))

	for _, p := range validBudgetPeriods {
		w := performRequest(api.router, http.MethodPost, "/api/v1/apps", appBody(map[string]interface{}{
			"name": "app " + p, "user_id": user.ID, "budget_period": p,
		}))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		assert.Equal(t, p, decodeApp(t, w).Attributes.BudgetPeriod)
	}
	for _, p := range invalidBudgetPeriods {
		w := performRequest(api.router, http.MethodPost, "/api/v1/apps", appBody(map[string]interface{}{
			"name": fmt.Sprintf("bad %v", p), "user_id": user.ID, "budget_period": p,
		}))
		assert.Equal(t, http.StatusBadRequest, w.Code, "POST %v: %s", p, w.Body.String())
	}
	var n int64
	require.NoError(t, db.Model(&models.App{}).Where("name LIKE ?", "bad %").Count(&n).Error)
	assert.Zero(t, n, "a refused period writes nothing")

	w := performRequest(api.router, http.MethodPost, "/api/v1/apps", appBody(map[string]interface{}{"name": "patched", "user_id": user.ID, "budget_period": "weekly"}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	path := "/api/v1/apps/" + decodeApp(t, w).ID
	patch := func(attrs map[string]interface{}) (int, AppResponse) {
		w := performRequest(api.router, http.MethodPatch, path, appBody(attrs))
		if w.Code != http.StatusOK {
			return w.Code, AppResponse{}
		}
		return w.Code, decodeApp(t, w)
	}
	code, got := patch(map[string]interface{}{"description": "edited"})
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "weekly", got.Attributes.BudgetPeriod, "a PATCH without budget_period keeps it")
	for _, p := range invalidBudgetPeriods {
		code, _ = patch(map[string]interface{}{"budget_period": p})
		assert.Equal(t, http.StatusBadRequest, code, "PATCH %v", p)
	}
	for _, p := range []string{"daily", "monthly", ""} {
		code, got = patch(map[string]interface{}{"budget_period": p})
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, p, got.Attributes.BudgetPeriod)
	}
	code, _ = patch(map[string]interface{}{"budget_period": "weekly"})
	require.Equal(t, http.StatusOK, code)
	w = performRequest(api.router, http.MethodGet, path, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "weekly", decodeApp(t, w).Attributes.BudgetPeriod)
}

// LLM POST and PATCH accept the four values and refuse others; GET returns
// the stored value; a PATCH without budget_period keeps it.
func TestLLMBudgetPeriodAttribute(t *testing.T) {
	api, _ := setupTestAPI(t)
	llmBody := func(attrs map[string]interface{}) map[string]interface{} {
		return map[string]interface{}{"data": map[string]interface{}{"type": "llms", "attributes": attrs}}
	}
	for _, p := range validBudgetPeriods {
		w := performRequest(api.router, http.MethodPost, "/api/v1/llms", llmBody(map[string]interface{}{
			"name": "llm " + p, "vendor": "openai", "api_endpoint": "https://api.openai.com/v1", "privacy_score": 5, "budget_period": p,
		}))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		assert.Equal(t, p, decodeLLM(t, w).Attributes.BudgetPeriod)
	}
	for _, p := range invalidBudgetPeriods {
		w := performRequest(api.router, http.MethodPost, "/api/v1/llms", llmBody(map[string]interface{}{
			"name": fmt.Sprintf("bad %v", p), "vendor": "openai", "api_endpoint": "https://api.openai.com/v1", "privacy_score": 5, "budget_period": p,
		}))
		assert.Equal(t, http.StatusBadRequest, w.Code, "POST %v: %s", p, w.Body.String())
	}

	w := performRequest(api.router, http.MethodPost, "/api/v1/llms", llmBody(map[string]interface{}{
		"name": "patched", "vendor": "openai", "api_endpoint": "https://api.openai.com/v1", "privacy_score": 5, "budget_period": "weekly",
	}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	path := "/api/v1/llms/" + decodeLLM(t, w).ID
	patch := func(attrs map[string]interface{}) (int, LLMResponse) {
		w := performRequest(api.router, http.MethodPatch, path, llmBody(attrs))
		if w.Code != http.StatusOK {
			return w.Code, LLMResponse{}
		}
		return w.Code, decodeLLM(t, w)
	}
	code, got := patch(map[string]interface{}{"short_description": "edited"})
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "weekly", got.Attributes.BudgetPeriod, "a PATCH without budget_period keeps it")
	for _, p := range invalidBudgetPeriods {
		code, _ = patch(map[string]interface{}{"budget_period": p})
		assert.Equal(t, http.StatusBadRequest, code, "PATCH %v", p)
	}
	for _, p := range []string{"daily", "monthly", "", "weekly"} {
		code, got = patch(map[string]interface{}{"budget_period": p})
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, p, got.Attributes.BudgetPeriod)
	}
	w = performRequest(api.router, http.MethodGet, path, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "weekly", decodeLLM(t, w).Attributes.BudgetPeriod)
}

// PUT by external_id carries budget_period for Apps and LLMs: set, a no-op
// when unchanged, refused when unknown. An LLM PUT is a full replace, so
// an omitted period resets to ""; an App PUT keeps the stored one.
func TestBudgetPeriodByExternalID_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		f := newAppExtFixture(t, db)
		extID := fmt.Sprintf("apps/period-%d", appExtSeq.Add(1))
		w := f.do(http.MethodPut, appByExt+extID, f.body("Weekly", map[string]interface{}{"budget_period": "weekly"}))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		created := decodeApp(t, w)
		assert.Equal(t, "weekly", created.Attributes.BudgetPeriod)
		w = f.do(http.MethodPut, appByExt+extID, f.body("Weekly", map[string]interface{}{"budget_period": "weekly"}))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, created.Attributes.ResourceVersion, decodeApp(t, w).Attributes.ResourceVersion, "unchanged: a no-op")
		w = f.do(http.MethodPut, appByExt+extID, f.body("Weekly", map[string]interface{}{"budget_period": "daily"}))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, "daily", decodeApp(t, w).Attributes.BudgetPeriod)
		w = f.do(http.MethodPut, appByExt+extID, f.body("Weekly", nil))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, "daily", decodeApp(t, w).Attributes.BudgetPeriod, "an App PUT without budget_period keeps it")
		w = f.do(http.MethodPut, appByExt+extID, f.body("Weekly", map[string]interface{}{"budget_period": "yearly"}))
		assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

		llmExt := fmt.Sprintf("llms/period-%d", appExtSeq.Add(1))
		w = f.do(http.MethodPut, llmByExt+llmExt, llmApplyBody("Weekly LLM "+llmExt, map[string]interface{}{"budget_period": "weekly"}))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		llm := decodeLLM(t, w)
		assert.Equal(t, "weekly", llm.Attributes.BudgetPeriod)
		w = f.do(http.MethodPut, llmByExt+llmExt, llmApplyBody("Weekly LLM "+llmExt, map[string]interface{}{"budget_period": "weekly"}))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, llm.Attributes.ResourceVersion, decodeLLM(t, w).Attributes.ResourceVersion, "unchanged: a no-op")
		w = f.do(http.MethodPut, llmByExt+llmExt, llmApplyBody("Weekly LLM "+llmExt, map[string]interface{}{"budget_period": "hourly"}))
		assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		w = f.do(http.MethodPut, llmByExt+llmExt, llmApplyBody("Weekly LLM "+llmExt, nil))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, "", decodeLLM(t, w).Attributes.BudgetPeriod, "an LLM PUT is a full replace")
	})
}

// The App budget views cover the App's own period: a weekly App's window is
// the ISO week, a daily App's the UTC day.
func TestBudgetViews_FollowTheAppPeriod(t *testing.T) {
	api, _, service := setupTestAPIForCommonTests(t)
	user := createTestUser(t, service)
	limit := 100.0
	views := map[budget.PeriodKind]uint{}
	for _, kind := range []budget.PeriodKind{budget.PeriodWeekly, budget.PeriodDaily} {
		app, err := service.CreateApp(string(kind), "", user.ID, nil, nil, nil, &limit, nil, nil, services.WithAppBudgetPeriod(kind))
		require.NoError(t, err)
		views[kind] = app.ID
	}

	w := portalGet(t, api.getUserAppsUsageSummary, user)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var summary AppUsageSummaryResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &summary))

	for kind, id := range views {
		start, next := budget.Period(kind, nil, time.Now())
		if kind == budget.PeriodWeekly {
			assert.Equal(t, time.Monday, start.Weekday())
			assert.Equal(t, 7*24*time.Hour, next.Sub(start), "a seven-day window")
		}
		s := summary.Data[idOf(id)]
		assert.Equal(t, string(kind), s.BudgetPeriod)
		assert.True(t, start.Equal(s.BudgetStartDate), "%s portal start %v, want %v", kind, s.BudgetStartDate, start)

		rec := portalGetQuery(t, api.getBudgetUsageForApp, user, fmt.Sprintf("app_id=%d", id))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var view map[string]interface{}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &view))
		assert.Equal(t, string(kind), view["budget_period"])
		assert.Equal(t, start.Format(time.RFC3339), view["start_date"])
		assert.Equal(t, next.Format(time.RFC3339), view["period_end"])
	}
}

// PUT /groups/:id/budget refuses an unknown budget_period with 400 before
// the (Enterprise) team budget service sees it.
func TestSetTeamBudget_RefusesUnknownPeriod(t *testing.T) {
	api, db := setupTestAPI(t)
	group := &models.Group{Name: "period team"}
	require.NoError(t, db.Create(group).Error)
	for _, p := range invalidBudgetPeriods {
		w := performRequest(api.router, http.MethodPut, fmt.Sprintf("/api/v1/groups/%d/budget", group.ID), map[string]interface{}{
			"monthly_budget": 10, "budget_period": p,
		})
		assert.Equal(t, http.StatusBadRequest, w.Code, "%v: %s", p, w.Body.String())
	}
	tb, err := models.GetTeamBudget(db, group.ID)
	require.NoError(t, err)
	assert.Nil(t, tb, "nothing stored")
}

// C-M9: a self-service (portal) App create ignores monthly_budget,
// budget_start_date and budget_period: the App gets its owner's team
// default, else DEFAULT_APP_BUDGET, else no limit, on the default period.
// Only an administrator sets an App's budget.
func TestPortalCreateApp_IgnoresBudgetFields(t *testing.T) {
	api, db, service := setupTestAPIForCommonTests(t)
	user := createTestUser(t, service)
	create := func(name string, budget map[string]any) models.App {
		t.Helper()
		body := map[string]any{"name": name, "description": "d", "data_source_ids": []uint{}, "llm_ids": []uint{}, "tool_ids": []uint{}}
		for k, v := range budget {
			body[k] = v
		}
		payload, _ := json.Marshal(body)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request, _ = http.NewRequest(http.MethodPost, "/common/apps", bytes.NewBuffer(payload))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set("user", user)
		api.createUserApp(c)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		var app models.App
		require.NoError(t, db.Where("name = ?", name).First(&app).Error)
		return app
	}
	requests := map[string]map[string]any{
		"null":   {"monthly_budget": nil},
		"zero":   {"monthly_budget": 0},
		"huge":   {"monthly_budget": 1e12, "budget_start_date": "2020-01-01T00:00:00Z"},
		"daily":  {"monthly_budget": 5, "budget_period": "daily"},
		"bogus":  {"budget_period": "Fortnightly"},
		"absent": nil,
	}

	for name, budget := range requests {
		app := create("no default "+name, budget)
		assert.Nil(t, app.MonthlyBudget, name)
		assert.Nil(t, app.BudgetStartDate, name)
		assert.Equal(t, "", app.BudgetPeriod, name)
	}

	conf := config.Get("")
	saved := conf.DefaultAppBudget
	defer func() { conf.DefaultAppBudget = saved }()
	def := 25.0
	conf.DefaultAppBudget = &def
	for name, budget := range requests {
		app := create("default "+name, budget)
		require.NotNil(t, app.MonthlyBudget, name)
		assert.Equal(t, 25.0, *app.MonthlyBudget, name)
		require.NotNil(t, app.BudgetStartDate, name)
		assert.True(t, app.BudgetStartDate.After(time.Now().Add(-time.Hour)), "%s: starts now, not the requested date", name)
		assert.Equal(t, "", app.BudgetPeriod, name)
	}
}
