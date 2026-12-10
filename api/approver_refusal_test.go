package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/services/tykmcp"
	"github.com/TykTechnologies/midsommar/v2/services/webhooks"
)

// The same-administrator refusals are 403s whose detail names the setting
// that allows a single administrator (TAS-95), so an operator who hits one
// on a one-admin install knows what to change.
func TestSameAdministratorRefusalsNameTheSetting(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name    string
		respond func(*gin.Context)
		envVar  string
	}{
		{"webhook approval", func(c *gin.Context) {
			webhookErrorResponse(c, fmt.Errorf("approve: %w", webhooks.ErrSameApprover), "x")
		}, "WEBHOOKS_REQUIRE_DIFFERENT_APPROVER=false"},
		{"Tyk connection activation", func(c *gin.Context) {
			tykMCPErrorResponse(c, fmt.Errorf("activate: %w", tykmcp.ErrSameActivator), "x")
		}, "TYK_MCP_REQUIRE_DIFFERENT_ACTIVATOR=false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			tc.respond(c)
			assert.Equal(t, http.StatusForbidden, w.Code)
			assert.Contains(t, w.Body.String(), tc.envVar)
		})
	}
}
