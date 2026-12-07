package api

import (
	"net/http"

	appconfig "github.com/TykTechnologies/midsommar/v2/config"
	"github.com/gin-gonic/gin"
)

// spendAnomaliesEnabled reports SPEND_ANOMALIES_ENABLED, the hard switch of
// spend anomaly detection (TAS-64).
func spendAnomaliesEnabled() bool {
	cfg := appconfig.Get("")
	return cfg != nil && cfg.SpendAnomalies.Enabled
}

// requireSpendAnomaliesEnabled answers 404 on every spend anomaly route
// while SPEND_ANOMALIES_ENABLED is off, as if the routes did not exist.
func (a *API) requireSpendAnomaliesEnabled() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !spendAnomaliesEnabled() {
			c.AbortWithStatusJSON(http.StatusNotFound, errorResponse("Not Found", "Spend anomaly detection is not enabled"))
			return
		}
		c.Next()
	}
}
