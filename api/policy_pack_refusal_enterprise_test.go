//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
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

// What an agent type does not enforce is a 409 that says what, on every route
// that would put the policy in force, until the admin confirms the type.
func TestPolicyPackAPI_ConfirmsWhatAnAgentDoesNotEnforce(t *testing.T) {
	f := setupLifecycleAPI(t)
	db := f.api.service.DB
	require.NoError(t, models.EnsureAgentTypes(db))
	require.NoError(t, models.EnsureSignInClients(db))
	call := func(method, path string, body map[string]any, ok int) {
		t.Helper()
		w := apitest.PerformAuthRequest(f.router, method, "/api/v1"+path, body, f.admin.APIKey)
		require.Equal(t, http.StatusConflict, w.Code, "%s %s: %s", method, path, w.Body.String())
		var out PolicyConfirmationResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		require.Len(t, out.Errors, 1)
		assert.Contains(t, out.Errors[0].Detail, "opencode")
		require.Len(t, out.NeedsConfirmation, 1)
		assert.Equal(t, "opencode", out.NeedsConfirmation[0].AgentType)
		require.NotEmpty(t, out.NeedsConfirmation[0].NotEnforced)
		assert.EqualValues(t, "sandbox.mode", out.NeedsConfirmation[0].NotEnforced[0].Field)
		body["confirmed_agent_types"] = []string{"opencode"}
		w = apitest.PerformAuthRequest(f.router, method, "/api/v1"+path, body, f.admin.APIKey)
		require.Equal(t, ok, w.Code, "%s %s: %s", method, path, w.Body.String())
	}
	sandbox := policyDoc(`{"schema_version":1,"sandbox":{"mode":"workspace_write","enforcement":"lock"}}`)
	for _, step := range []struct {
		path string
		body any
	}{{"/policy-packs", map[string]any{"id": "eng", "name": "Engineering"}}, {"/policy-packs/eng/versions", sandbox}} {
		w := apitest.PerformAuthRequest(f.router, "POST", "/api/v1"+step.path, step.body, f.admin.APIKey)
		require.Equal(t, http.StatusCreated, w.Code, "assigned nowhere: %s", w.Body.String())
	}
	call("PUT", "/policy-assignments", map[string]any{"agent_type": "opencode", "pack_id": "eng"}, http.StatusOK)
	call("PUT", "/sign-in-clients/opencode/policies", map[string]any{"pack_id": "eng", "pack_version": "1"}, http.StatusOK)
	call("POST", "/policy-packs/eng/versions", sandbox, http.StatusCreated)
	call("POST", "/policy-packs/eng/rollback", map[string]any{"version": "1"}, http.StatusOK)
}
