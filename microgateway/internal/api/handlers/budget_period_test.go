package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The gateway's management API takes budget_period (TAS-46) on App and LLM
// create and update: monthly, weekly, daily or "", and refuses anything else.
func TestManagementAPI_BudgetPeriod(t *testing.T) {
	container, router := setupTestHandlers(t)
	router.POST("/apps", CreateApp(container))
	router.PUT("/apps/:id", UpdateApp(container))
	router.POST("/llms", CreateLLM(container))
	router.PUT("/llms/:id", UpdateLLM(container))
	do := func(method, path string, body map[string]interface{}) *httptest.ResponseRecorder {
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	w := do("POST", "/apps", map[string]interface{}{"name": "weekly", "owner_email": "o@example.com", "monthly_budget": 10, "budget_period": "weekly"})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var app database.App
	require.NoError(t, container.DB.Where("name = ?", "weekly").First(&app).Error)
	assert.Equal(t, "weekly", app.BudgetPeriod)

	w = do("PUT", fmt.Sprintf("/apps/%d", app.ID), map[string]interface{}{"description": "kept"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, container.DB.First(&app, app.ID).Error)
	assert.Equal(t, "weekly", app.BudgetPeriod, "an update without it keeps it")
	w = do("PUT", fmt.Sprintf("/apps/%d", app.ID), map[string]interface{}{"budget_period": "daily"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, container.DB.First(&app, app.ID).Error)
	assert.Equal(t, "daily", app.BudgetPeriod)

	w = do("POST", "/llms", map[string]interface{}{"name": "daily", "vendor": "openai", "api_key": "sk-test", "default_model": "gpt-4o", "budget_period": "daily"})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var llm database.LLM
	require.NoError(t, container.DB.Where("name = ?", "daily").First(&llm).Error)
	assert.Equal(t, "daily", llm.BudgetPeriod)
	w = do("PUT", fmt.Sprintf("/llms/%d", llm.ID), map[string]interface{}{"budget_period": ""})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, container.DB.First(&llm, llm.ID).Error)
	assert.Equal(t, "", llm.BudgetPeriod)

	for _, bad := range []string{"Weekly", "fortnightly"} {
		assert.Equal(t, http.StatusBadRequest, do("POST", "/apps", map[string]interface{}{"name": "bad", "owner_email": "o@example.com", "budget_period": bad}).Code, bad)
		assert.Equal(t, http.StatusBadRequest, do("PUT", fmt.Sprintf("/apps/%d", app.ID), map[string]interface{}{"budget_period": bad}).Code, bad)
		assert.Equal(t, http.StatusBadRequest, do("POST", "/llms", map[string]interface{}{"name": "bad", "vendor": "openai", "default_model": "m", "budget_period": bad}).Code, bad)
		assert.Equal(t, http.StatusBadRequest, do("PUT", fmt.Sprintf("/llms/%d", llm.ID), map[string]interface{}{"budget_period": bad}).Code, bad)
	}
}
