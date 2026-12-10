package api

import (
	"net/http"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Community Edition: every personal key route answers 402.
func TestPersonalKeyRoutes_Community(t *testing.T) {
	api, db := setupTestAPI(t)
	user := models.NewUser()
	user.Email, user.Name, user.Password, user.EmailVerified = "personal-ce@example.test", "CE", "hash", true
	require.NoError(t, user.Create(db))
	body := map[string]any{"data": map[string]any{"default_project_id": 1}}
	for _, r := range []struct{ method, path string }{
		{"GET", "/common/personal-key"},
		{"POST", "/common/personal-key"},
		{"DELETE", "/common/personal-key"},
		{"POST", "/common/personal-key/rotate"},
		{"PUT", "/common/personal-key/default-project"},
	} {
		w := apitest.PerformAuthRequest(api.router, r.method, r.path, body, user.APIKey)
		assert.Equal(t, http.StatusPaymentRequired, w.Code, "%s %s: %s", r.method, r.path, w.Body.String())
		assert.Contains(t, w.Body.String(), "enterprise_required", r.path)
	}
}
