//go:build !enterprise
// +build !enterprise

package api

import (
	"net/http"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Community Edition: the governance reads answer 402.
func TestProjectGovernanceRoutes_Community(t *testing.T) {
	api, db := setupTestAPI(t)
	admin := models.NewUser()
	admin.Email, admin.Name, admin.Password, admin.EmailVerified, admin.IsAdmin = "governance-ce@example.test", "CE", "hash", true, true
	require.NoError(t, admin.Create(db))
	for _, path := range []string{
		"/api/v1/analytics/projects/overview",
		"/api/v1/analytics/projects/1/overview",
		"/api/v1/analytics/projects/1/members/1",
		"/api/v1/analytics/users/1/projects",
	} {
		w := apitest.PerformAuthRequest(api.router, "GET", path, nil, admin.APIKey)
		assert.Equal(t, http.StatusPaymentRequired, w.Code, "%s: %s", path, w.Body.String())
		assert.Contains(t, w.Body.String(), "enterprise_required", path)
	}
}
