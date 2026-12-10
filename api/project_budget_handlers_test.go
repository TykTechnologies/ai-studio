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

// Community Edition: the project budget routes answer 402.
func TestProjectBudgetRoutes_Community(t *testing.T) {
	api, db := setupTestAPI(t)
	admin := models.NewUser()
	admin.Email, admin.Name, admin.Password, admin.EmailVerified, admin.IsAdmin = "budget-ce@example.test", "CE", "hash", true, true
	require.NoError(t, admin.Create(db))
	for _, r := range []struct{ method, path string }{
		{"GET", "/api/v1/projects/1/budget"},
		{"POST", "/api/v1/projects/1/budget/reset"},
	} {
		w := apitest.PerformAuthRequest(api.router, r.method, r.path, nil, admin.APIKey)
		assert.Equal(t, http.StatusPaymentRequired, w.Code, "%s %s: %s", r.method, r.path, w.Body.String())
		assert.Contains(t, w.Body.String(), "enterprise_required", r.path)
	}
}
