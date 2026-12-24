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

// Community Edition: every membership route, admin and portal, answers 402.
func TestProjectMemberRoutes_Community(t *testing.T) {
	api, db := setupTestAPI(t)
	user := models.NewUser()
	user.Email, user.Name, user.Password, user.EmailVerified = "members-ce@example.test", "CE", "hash", true
	require.NoError(t, user.Create(db))
	for _, r := range []struct{ method, path string }{
		{"GET", "/api/v1/projects/1/members"},
		{"PATCH", "/api/v1/projects/1/members/2"},
		{"DELETE", "/api/v1/projects/1/members/2"},
		{"GET", "/api/v1/projects/1/members/agents"},
		{"POST", "/api/v1/projects/1/members/agents"},
		{"PATCH", "/api/v1/projects/1/members/agents/2"},
		{"DELETE", "/api/v1/projects/1/members/agents/2"},
		{"POST", "/common/project-invites/1/accept"},
		{"GET", "/common/projects"},
		{"GET", "/common/projects/1"},
		{"POST", "/common/projects/1/leave"},
		{"GET", "/common/projects/1/key"},
		{"POST", "/common/projects/1/key/rotate"},
		{"GET", "/common/projects/1/usage"},
	} {
		w := apitest.PerformAuthRequest(api.router, r.method, r.path, map[string]any{"data": map[string]any{"status": "active"}}, user.APIKey)
		assert.Equal(t, http.StatusPaymentRequired, w.Code, "%s %s: %s", r.method, r.path, w.Body.String())
		assert.Contains(t, w.Body.String(), "enterprise_required", r.path)
	}
}
