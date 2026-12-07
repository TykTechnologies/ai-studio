package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	appconfig "github.com/TykTechnologies/midsommar/v2/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func withSpendAnomalies(t *testing.T, on bool) {
	t.Helper()
	prev := appconfig.Get("")
	conf := *prev
	conf.SpendAnomalies.Enabled = on
	appconfig.Set(&conf)
	t.Cleanup(func() { appconfig.Set(prev) })
}

// SPEND_ANOMALIES_ENABLED off: a route behind the middleware answers 404 and
// its handler never runs; on, the request goes through.
func TestRequireSpendAnomaliesEnabled(t *testing.T) {
	gin.SetMode(gin.TestMode)
	a := &API{}
	for _, on := range []bool{false, true} {
		withSpendAnomalies(t, on)
		r := gin.New()
		called := false
		r.GET("/api/v1/spend-anomalies", a.requireSpendAnomaliesEnabled(), func(c *gin.Context) {
			called = true
			c.Status(http.StatusOK)
		})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/spend-anomalies", nil))
		if on {
			assert.Equal(t, http.StatusOK, w.Code)
			assert.True(t, called)
		} else {
			assert.Equal(t, http.StatusNotFound, w.Code)
			assert.False(t, called)
		}
	}
}

// /common/system reports feature_spend_anomalies as SPEND_ANOMALIES_ENABLED.
func TestFeatureSpendAnomaliesFollowsFlag(t *testing.T) {
	db := apitest.SetupTestDB(t)
	service := apitest.SetupTestService(db)
	authConfig := apitest.SetupTestAuthConfig(db, service)
	authService := apitest.SetupTestAuthService(db, service)
	r := NewAPI(service, true, authService, authConfig, nil, emptyFile, nil).router

	for _, on := range []bool{false, true} {
		withSpendAnomalies(t, on)
		w := apitest.PerformRequest(r, "GET", "/common/system", nil)
		require.Equal(t, http.StatusOK, w.Code)
		var sys struct {
			Features map[string]interface{} `json:"features"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &sys))
		assert.Equal(t, on, sys.Features["feature_spend_anomalies"])
	}
}
