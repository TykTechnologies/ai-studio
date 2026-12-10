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

// Community Edition: every invite route, admin and portal, answers 402.
func TestProjectInviteRoutes_Community(t *testing.T) {
	api, db := setupTestAPI(t)
	user := models.NewUser()
	user.Email, user.Name, user.Password, user.EmailVerified = "invites-ce@example.test", "CE", "hash", true
	require.NoError(t, user.Create(db))
	for _, r := range []struct{ method, path string }{
		{"GET", "/api/v1/projects/1/invites"},
		{"POST", "/api/v1/projects/1/invites"},
		{"POST", "/api/v1/project-invites/1/resend"},
		{"DELETE", "/api/v1/project-invites/1"},
		{"GET", "/common/project-invites"},
		{"POST", "/common/project-invites/1/decline"},
	} {
		w := apitest.PerformAuthRequest(api.router, r.method, r.path, map[string]any{"data": map[string]any{"email": "a@example.test"}}, user.APIKey)
		assert.Equal(t, http.StatusPaymentRequired, w.Code, "%s %s: %s", r.method, r.path, w.Body.String())
		assert.Contains(t, w.Body.String(), "enterprise_required", r.path)
	}
}
