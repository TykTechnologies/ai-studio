package api

import (
	"encoding/json"
	"net/http"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The webhooks status says whether a target's submitter may approve it
// (vhgj.220), from the configuration the service was built with, so the UI
// offers Approve only where the server accepts it.
func TestWebhooksStatus_RequireDifferentApprover(t *testing.T) {
	for _, required := range []bool{true, false} {
		db := apitest.SetupTestDB(t)
		service := apitest.SetupTestService(db)
		cfg := apitest.SetupTestAuthConfig(db, service)
		authService := apitest.SetupTestAuthService(db, service)
		service.InitWebhooks(config.WebhooksConfig{RequireDifferentApprover: required}, "test")
		t.Cleanup(service.Webhooks.Stop)
		api := NewAPI(service, true, authService, cfg, nil, emptyFile, nil)

		admin := models.NewUser()
		admin.Email, admin.Name, admin.Password, admin.IsAdmin, admin.EmailVerified = "admin@tyk.io", "Admin", "hash", true, true
		require.NoError(t, admin.Create(db))

		w := apitest.PerformAuthRequest(api.router, "GET", "/api/v1/webhooks/status", nil, admin.APIKey)
		require.Equal(t, http.StatusOK, w.Code)
		var got map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
		assert.Equal(t, required, got["require_different_approver"])
	}
}
