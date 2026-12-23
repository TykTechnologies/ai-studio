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

// Community Edition answers 402 enterprise_required on every project route.
func TestProjectsCommunity_PaymentRequired(t *testing.T) {
	db := apitest.SetupTestDB(t)
	service := apitest.SetupTestService(db)
	authCfg := apitest.SetupTestAuthConfig(db, service)
	authService := apitest.SetupTestAuthService(db, service)
	api := NewAPI(service, true, authService, authCfg, nil, emptyFile, nil)

	admin := models.NewUser()
	admin.Email, admin.Name, admin.Password = "admin@tyk.io", "admin", "hash"
	admin.IsAdmin, admin.EmailVerified = true, true
	require.NoError(t, admin.Create(db))

	project := map[string]interface{}{"data": map[string]interface{}{"type": "projects",
		"attributes": map[string]interface{}{"name": "P", "budget_code": "P-1"}}}
	for _, r := range []struct {
		method, path string
		body         interface{}
	}{
		{"GET", "/api/v1/projects", nil},
		{"POST", "/api/v1/projects", project},
		{"GET", "/api/v1/projects/1", nil},
		{"PATCH", "/api/v1/projects/1", project},
		{"DELETE", "/api/v1/projects/1", nil},
		{"POST", "/api/v1/projects/1/archive", nil},
		{"POST", "/api/v1/projects/1/unarchive", nil},
		{"GET", "/api/v1/projects/1/assets", nil},
		{"PUT", "/api/v1/projects/1/assets", map[string]interface{}{"data": []interface{}{}}},
		{"POST", "/api/v1/projects/1/assets/impact", map[string]interface{}{"data": []interface{}{}}},
		{"GET", "/api/v1/projects/1/pending-push", nil},
		{"GET", "/api/v1/projects/1/roles", nil},
		{"PUT", "/api/v1/projects/1/roles", map[string]interface{}{"data": []interface{}{}}},
		{"PUT", "/api/v1/projects/by-external-id/team-a/p", project},
		{"GET", "/api/v1/projects/by-external-id/team-a/p", nil},
		{"GET", "/api/v1/project-settings", nil},
		{"PUT", "/api/v1/project-settings", map[string]interface{}{"require_project": true}},
		{"GET", "/common/projects/1/agent-setup", nil},
	} {
		w := apitest.PerformAuthRequest(api.router, r.method, r.path, r.body, admin.APIKey)
		assert.Equal(t, http.StatusPaymentRequired, w.Code, "%s %s: %s", r.method, r.path, w.Body.String())
		assert.Contains(t, w.Body.String(), "enterprise_required", "%s %s", r.method, r.path)
	}
}
