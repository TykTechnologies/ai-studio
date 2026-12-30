package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupAnalyticsTestDB(t *testing.T) *gorm.DB {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)

	err = db.AutoMigrate(&models.LLMChatRecord{}, &models.App{}, &models.LLM{}, &models.User{}, &models.UsageDaily{}, &models.UsageDailyState{})
	require.NoError(t, err)

	return db
}

func setupAnalyticsTestAPI(db *gorm.DB) (*API, *gin.Engine) {
	gin.SetMode(gin.TestMode)
	api := &API{service: services.NewService(db)}
	router := gin.Default()
	return api, router
}

func TestGetCostAnalysis(t *testing.T) {
	db := setupAnalyticsTestDB(t)
	api, router := setupAnalyticsTestAPI(db)
	router.GET("/analytics/cost-analysis", api.getCostAnalysis)

	// Insert test data
	now := time.Now()
	testData := []models.LLMChatRecord{
		{
			Vendor:          "openai",
			Cost:            100000.0, // 10.0 * 10000
			Currency:        "USD",
			TimeStamp:       now,
			InteractionType: models.ChatInteraction,
		},
		{
			Vendor:          "openai",
			Cost:            200000.0, // 20.0 * 10000
			Currency:        "USD",
			TimeStamp:       now,
			InteractionType: models.ProxyInteraction,
		},
	}
	for _, record := range testData {
		db.Create(&record)
	}

	tests := []struct {
		name            string
		interactionType string
		expectedCost    float64
	}{
		{
			name:            "Filter Chat Interactions",
			interactionType: string(models.ChatInteraction),
			expectedCost:    10.0,
		},
		{
			name:            "Filter Proxy Interactions",
			interactionType: string(models.ProxyInteraction),
			expectedCost:    20.0,
		},
		{
			name:            "No Filter",
			interactionType: "",
			expectedCost:    30.0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)

			// Set up request with query parameters
			req := httptest.NewRequest("GET", "/analytics/cost-analysis", nil)
			q := req.URL.Query()
			q.Add("start_date", now.AddDate(0, 0, -1).Format("2006-01-02"))
			q.Add("end_date", now.AddDate(0, 0, 1).Format("2006-01-02"))
			if tt.interactionType != "" {
				q.Add("interaction_type", tt.interactionType)
			}
			req.URL.RawQuery = q.Encode()
			c.Request = req

			router.ServeHTTP(w, req)

			assert.Equal(t, http.StatusOK, w.Code)

			var response map[string]*models.ChartData
			err := json.Unmarshal(w.Body.Bytes(), &response)
			require.NoError(t, err)

			// Verify the total cost matches expected
			totalCost := 0.0
			for _, chartData := range response {
				for _, cost := range chartData.Data {
					totalCost += cost
				}
			}
			assert.InDelta(t, tt.expectedCost, totalCost, 0.001)
		})
	}
}

func TestGetBudgetUsage(t *testing.T) {
	db := setupAnalyticsTestDB(t)
	api, router := setupAnalyticsTestAPI(db)
	router.GET("/analytics/budget-usage", api.getBudgetUsage)

	// Create test app with budget.
	//
	// Dates are computed in UTC. analytics.GetBudgetUsage used to build its
	// month window from time.Now().UTC() (it now counts each entity's budget
	// period, budget.PeriodStart). Using local time here made the
	// test depend on the machine's offset: in UTC+12 the local date rolls over
	// a day early, so on the 1st of a month the seeded records were written
	// with a +12 offset, sorted into the *next* month against SQLite's string
	// comparison, and fell outside the handler's window -- an empty response
	// and a failing test, reliably, but only on one day in thirty.
	budget := 100.0
	now := time.Now().UTC()
	startOfMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	app := &models.App{
		Name:            "Test App",
		MonthlyBudget:   &budget,
		BudgetStartDate: &startOfMonth,
	}
	db.Create(app)

	// Create test LLM with budget
	llmBudget := 200.0
	llm := &models.LLM{
		Name:            "Test LLM",
		MonthlyBudget:   &llmBudget,
		BudgetStartDate: &startOfMonth,
	}
	db.Create(llm)

	// Create test records.
	//
	// The timestamp must fall inside the window the handler queries, which is
	// [BudgetStartDate, time.Now()]. Dating this startOfMonth+24h put it in the
	// FUTURE whenever the test ran on the 1st of a month, so the spend was
	// excluded, the response came back empty and the test failed -- reliably,
	// but only on one day in thirty. Use now, which is always within the
	// window and never ahead of the handler's own clock.
	records := []models.LLMChatRecord{
		{
			AppID:     app.ID,
			LLMID:     llm.ID,
			Cost:      500000.0, // 50.0 * 10000
			TimeStamp: now,
		},
	}
	for _, record := range records {
		db.Create(&record)
	}

	// Call getBudgetUsage
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/analytics/budget-usage", nil)

	router.ServeHTTP(w, req)

	// Verify successful response
	assert.Equal(t, http.StatusOK, w.Code)

	var response []map[string]interface{}
	err := json.Unmarshal(w.Body.Bytes(), &response)
	require.NoError(t, err)

	// Should have 2 entries (1 app + 1 LLM)
	assert.Len(t, response, 2)

	// Find app and LLM entries
	var appEntry, llmEntry map[string]interface{}
	for _, entry := range response {
		if entry["entity_type"] == "App" {
			appEntry = entry
		} else if entry["entity_type"] == "LLM" {
			llmEntry = entry
		}
	}

	// Verify app budget usage
	assert.NotNil(t, appEntry)
	assert.Equal(t, "Test App", appEntry["name"])
	assert.Equal(t, 50.0, appEntry["spent"])
	assert.Equal(t, 50.0, appEntry["usage"]) // 50/100 * 100

	// Verify LLM budget usage
	assert.NotNil(t, llmEntry)
	assert.Equal(t, "Test LLM", llmEntry["name"])
	assert.Equal(t, 50.0, llmEntry["spent"])
	assert.Equal(t, 25.0, llmEntry["usage"]) // 50/200 * 100
}

func TestGetVendorUsage(t *testing.T) {
	db := setupAnalyticsTestDB(t)
	api, router := setupAnalyticsTestAPI(db)
	router.GET("/analytics/vendor-usage", api.getVendorUsage)

	// Create test LLMs
	llm1 := &models.LLM{ID: 1, Name: "LLM 1", Vendor: "anthropic"}
	llm2 := &models.LLM{ID: 2, Name: "LLM 2", Vendor: "anthropic"}
	db.Create(llm1)
	db.Create(llm2)

	// Insert test data
	now := time.Now()
	testData := []models.LLMChatRecord{
		{
			Vendor:      "anthropic",
			LLMID:       llm1.ID,
			TimeStamp:   now,
			Cost:        100000.0, // 10.0 * 10000
			TotalTokens: 100,
		},
		{
			Vendor:      "anthropic",
			LLMID:       llm2.ID,
			TimeStamp:   now,
			Cost:        200000.0, // 20.0 * 10000
			TotalTokens: 200,
		},
	}
	for _, record := range testData {
		db.Create(&record)
	}

	tests := []struct {
		name          string
		llmID         string
		expectedCost  float64
		expectedCode  int
		expectedError string
	}{
		{
			name:         "Filter by LLM ID",
			llmID:        "1",
			expectedCost: 10.0,
			expectedCode: http.StatusOK,
		},
		{
			name:         "No LLM Filter",
			expectedCost: 30.0,
			expectedCode: http.StatusOK,
		},
		{
			name:          "Invalid LLM ID",
			llmID:         "invalid",
			expectedCode:  http.StatusBadRequest,
			expectedError: "Invalid llm_id",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/analytics/vendor-usage", nil)
			q := req.URL.Query()
			q.Add("start_date", now.AddDate(0, 0, -1).Format("2006-01-02"))
			q.Add("end_date", now.AddDate(0, 0, 1).Format("2006-01-02"))
			q.Add("vendor", "anthropic")
			if tt.llmID != "" {
				q.Add("llm_id", tt.llmID)
			}
			req.URL.RawQuery = q.Encode()

			router.ServeHTTP(w, req)

			assert.Equal(t, tt.expectedCode, w.Code)

			if tt.expectedError != "" {
				var errorResponse models.ErrorResponse
				err := json.Unmarshal(w.Body.Bytes(), &errorResponse)
				require.NoError(t, err)
				assert.Contains(t, errorResponse.Errors[0].Detail, tt.expectedError)
			} else {
				var response analytics.ChartData
				err := json.Unmarshal(w.Body.Bytes(), &response)
				require.NoError(t, err)

				var totalCost float64
				if len(response.Cost) > 0 {
					totalCost = response.Cost[0]
				}
				assert.InDelta(t, tt.expectedCost, totalCost, 0.001)
			}
		})
	}
}

func TestGetMostUsedLLMModels(t *testing.T) {
	db := setupAnalyticsTestDB(t)
	api, router := setupAnalyticsTestAPI(db)
	router.GET("/analytics/most-used-llm-models", api.getMostUsedLLMModels)

	// Insert test data
	now := time.Now()
	testData := []models.LLMChatRecord{
		{
			Name:            "gpt-4",
			InteractionType: models.ChatInteraction,
			TimeStamp:       now,
		},
		{
			Name:            "gpt-4",
			InteractionType: models.ProxyInteraction,
			TimeStamp:       now,
		},
		{
			Name:            "gpt-4",
			InteractionType: models.ProxyInteraction,
			TimeStamp:       now,
		},
	}
	for _, record := range testData {
		db.Create(&record)
	}

	tests := []struct {
		name            string
		interactionType string
		expectedCount   float64
	}{
		{
			name:            "Filter Chat Interactions",
			interactionType: string(models.ChatInteraction),
			expectedCount:   1,
		},
		{
			name:            "Filter Proxy Interactions",
			interactionType: string(models.ProxyInteraction),
			expectedCount:   2,
		},
		{
			name:            "No Filter",
			interactionType: "",
			expectedCount:   3,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)

			req := httptest.NewRequest("GET", "/analytics/most-used-llm-models", nil)
			q := req.URL.Query()
			q.Add("start_date", now.AddDate(0, 0, -1).Format("2006-01-02"))
			q.Add("end_date", now.AddDate(0, 0, 1).Format("2006-01-02"))
			if tt.interactionType != "" {
				q.Add("interaction_type", tt.interactionType)
			}
			req.URL.RawQuery = q.Encode()
			c.Request = req

			router.ServeHTTP(w, req)

			assert.Equal(t, http.StatusOK, w.Code)

			var response models.ChartData
			err := json.Unmarshal(w.Body.Bytes(), &response)
			require.NoError(t, err)

			assert.Len(t, response.Data, 1)
			assert.Equal(t, tt.expectedCount, response.Data[0])
		})
	}
}

func TestGetAppsForModel(t *testing.T) {
	db := setupAnalyticsTestDB(t)
	api, router := setupAnalyticsTestAPI(db)
	router.GET("/analytics/apps-for-model", api.getAppsForModel)

	llm := &models.LLM{Name: "Test LLM", Vendor: models.OPENAI}
	require.NoError(t, db.Create(llm).Error)
	owner := &models.User{Email: "owner@example.com"}
	require.NoError(t, db.Create(owner).Error)
	app := &models.App{Name: "Summariser", UserID: owner.ID}
	require.NoError(t, db.Create(app).Error)

	now := time.Now().Truncate(time.Second)
	require.NoError(t, db.Create(&models.LLMChatRecord{
		LLMID: llm.ID, AppID: app.ID, Name: "gpt-3.5-turbo", Vendor: string(models.OPENAI),
		TotalTokens: 42, Cost: 5000, TimeStamp: now, InteractionType: models.ProxyInteraction,
	}).Error)

	get := func(params map[string]string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/analytics/apps-for-model", nil)
		q := req.URL.Query()
		for k, v := range params {
			q.Add(k, v)
		}
		req.URL.RawQuery = q.Encode()
		router.ServeHTTP(w, req)
		return w
	}

	dates := map[string]string{
		"start_date": now.AddDate(0, 0, -1).Format("2006-01-02"),
		"end_date":   now.AddDate(0, 0, 1).Format("2006-01-02"),
	}
	withDates := func(extra map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range dates {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}

	t.Run("missing llm_id is a 400", func(t *testing.T) {
		w := get(withDates(map[string]string{"model_name": "gpt-3.5-turbo"}))
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("invalid llm_id is a 400", func(t *testing.T) {
		w := get(withDates(map[string]string{"llm_id": "abc", "model_name": "gpt-3.5-turbo"}))
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("missing model_name is a 400", func(t *testing.T) {
		w := get(withDates(map[string]string{"llm_id": "1"}))
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("returns the apps using the model", func(t *testing.T) {
		w := get(withDates(map[string]string{"llm_id": "1", "model_name": "gpt-3.5-turbo"}))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())

		var response []analytics.ModelAppUsage
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
		require.Len(t, response, 1)
		assert.Equal(t, app.ID, response[0].AppID)
		assert.Equal(t, "Summariser", response[0].AppName)
		assert.Equal(t, "owner@example.com", response[0].OwnerEmail)
		assert.Equal(t, int64(1), response[0].RequestCount)
		assert.Equal(t, int64(42), response[0].TotalTokens)
		assert.InDelta(t, 0.5, response[0].TotalCost, 0.0001)
		assert.WithinDuration(t, now, response[0].LastUsed.Time, time.Second)
	})

	t.Run("unknown model returns an empty list not null", func(t *testing.T) {
		w := get(withDates(map[string]string{"llm_id": "1", "model_name": "nope"}))
		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "[]", w.Body.String())
	})
}
