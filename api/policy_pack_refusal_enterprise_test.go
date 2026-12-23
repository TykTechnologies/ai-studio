//go:build enterprise
// +build enterprise

package api

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
)

// A policy that Claude Code cannot use is a 400 with the reason on every
// route that would put it in force, and nothing changes.
func TestPolicyPackAPI_RefusesWhatAnAgentCannotUse(t *testing.T) {
	f := setupLifecycleAPI(t)
	db := f.api.service.DB
	require.NoError(t, models.EnsureAgentTypes(db))
	require.NoError(t, models.EnsureSignInClients(db))
	call := func(method, path string, body any, want int) string {
		t.Helper()
		w := apitest.PerformAuthRequest(f.router, method, "/api/v1"+path, body, f.admin.APIKey)
		require.Equal(t, want, w.Code, "%s %s: %s", method, path, w.Body.String())
		return w.Body.String()
	}
	good := policyDoc(`{"schema_version":1}`)
	bad := policyDoc(`{"schema_version":1,"models":{"allow":["best"],"enforcement":"lock"},"permissions":{"deny":["shell:a:b"],"enforcement":"lock"}}`)
	claude := map[string]any{"agent_type": models.AgentTypeClaudeCode, "pack_id": "eng"}
	const signIn = "/sign-in-clients/claude-code/policies"

	call("POST", "/policy-packs", map[string]any{"id": "eng", "name": "Engineering"}, http.StatusCreated)
	call("POST", "/policy-packs/validate", bad, http.StatusOK) // the document alone
	call("POST", "/policy-packs/eng/versions", bad, http.StatusCreated)
	var bodies []string
	bodies = append(bodies,
		call("PUT", "/policy-assignments", claude, http.StatusBadRequest),
		call("PUT", signIn, map[string]any{"pack_id": "eng", "pack_version": "1"}, http.StatusBadRequest))

	call("POST", "/policy-packs/eng/versions", good, http.StatusCreated)
	call("PUT", "/policy-assignments", claude, http.StatusOK)
	bodies = append(bodies,
		call("POST", "/policy-packs/eng/versions", bad, http.StatusBadRequest),
		call("POST", "/policy-packs/eng/rollback", map[string]any{"version": "1"}, http.StatusBadRequest))
	for _, body := range bodies {
		assert.Contains(t, body, "claude_code (Studio-wide): the policy locks entries that claude_code cannot enforce. models.allow: ")
		assert.Contains(t, body, "permissions.deny: shell:a:b: left out", "every entry")
		assert.NotContains(t, body, "emitter")
	}

	var pack models.PolicyPack
	require.NoError(t, db.Take(&pack, "id = ?", "eng").Error)
	assert.Equal(t, "2", pack.CurrentVersion)
	var versions int64
	require.NoError(t, db.Model(&models.PolicyPackVersion{}).Where("pack_id = ?", "eng").Count(&versions).Error)
	assert.EqualValues(t, 2, versions)
}
