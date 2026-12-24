//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// jwt_policy_id gives every validated OAuth 2.1 token an existing Tyk
// policy's access rights, so only an administrator may set it on a
// registration (znqr.152): anyone else is answered 403, with or without
// dry_run. Leaving it unset stays open to them (Studio then creates and
// owns a policy for the proxy).
func TestTykMCPEnterprise_JWTPolicyIDNeedsAdmin(t *testing.T) {
	as := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"issuer": "http://" + r.Host, "jwks_uri": "http://" + r.Host + "/jwks"})
		case "/jwks":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"keys": []map[string]interface{}{{"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "k1", "n": "AQAB", "e": "AQAB"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(as.Close)

	h := setupTykMCPEnterpriseAPI(t, func(cfg *config.TykMCPConfig) { cfg.AllowedHosts = []string{"127.0.0.1", ".example.com"} })
	dash := newWritableFakeDashboard(t, "user-key-abcd")
	dash.policies = append(dash.policies, map[string]interface{}{"_id": "pol-admin", "name": "Admin's policy", "access_rights": map[string]interface{}{}})
	r := h.api.router
	admin := h.admin.APIKey
	db := h.api.service.DB

	w := apitest.PerformAuthRequest(r, "POST", "/api/v1/tyk-connections", map[string]interface{}{
		"name": "Prod", "dashboard_url": dash.srv.URL, "dashboard_access_token": "user-key-abcd",
		"declared_mode": "full", "allow_internal_host": true, "gateway_base_url": "https://gw.example.com",
	}, admin)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var conn models.TykConnectionResponse
	decodeWebhookJSON(t, w, &conn)
	w = apitest.PerformAuthRequest(r, "POST", "/api/v1/tyk-connections/"+tykIDStr(conn.ID)+"/activate", nil, admin)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	operator := models.NewUser()
	operator.Email, operator.Name, operator.Password, operator.EmailVerified = "mcp-operator@tyk.io", "Operator", "hash", true
	require.NoError(t, operator.Create(db))
	w = apitest.PerformAuthRequest(r, "POST", "/api/v1/rbac/roles", map[string]interface{}{
		"name": "mcp-operator", "permissions": []string{"mcp-servers:read", "mcp-servers:write", "mcp-servers:execute", "tyk-connections:read"},
	}, admin)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var role struct{ Data RoleResponse }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &role))
	w = apitest.PerformAuthRequest(r, "POST", "/api/v1/rbac/bindings", map[string]interface{}{
		"subject_type": "user", "subject_id": operator.ID, "role_id": uintFromString(t, role.Data.ID),
	}, admin)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	op := operator.APIKey

	reg := func(name, policy string) map[string]interface{} {
		in := map[string]interface{}{
			"connection_id": conn.ID, "kind": "remote", "name": name, "listen_path": "/" + name + "/",
			"upstream_url": "https://" + name + ".example.com/mcp", "consumer_auth": "oauth21",
			"authorization_servers": []string{as.URL}, "scopes_supported": []string{"orders:read"},
			"token_audience": "https://gw.example.com/" + name + "/", "privacy_score": 20,
		}
		if policy != "" {
			in["jwt_policy_id"] = policy
		}
		return in
	}

	// A non-administrator who picks the policy is refused, dry run or not,
	// and nothing reaches the Dashboard.
	for _, path := range []string{"/api/v1/mcp-servers/register?dry_run=1", "/api/v1/mcp-servers/register"} {
		w = apitest.PerformAuthRequest(r, "POST", path, reg("op-picked", "pol-admin"), op)
		assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), "Only an administrator may set jwt_policy_id")
	}
	// Unset (or blank), the same operator registers, and Studio owns the
	// policy.
	for _, name := range []string{"op-owned", "op-blank"} {
		policy := ""
		if name == "op-blank" {
			policy = "  "
		}
		w = apitest.PerformAuthRequest(r, "POST", "/api/v1/mcp-servers/register", reg(name, policy), op)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	}

	// An administrator may pick it.
	w = apitest.PerformAuthRequest(r, "POST", "/api/v1/mcp-servers/register", reg("admin-picked", "pol-admin"), admin)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	dash.mu.Lock()
	defer dash.mu.Unlock()
	require.Len(t, dash.mcps, 3, "the refused requests created nothing")
	defaults := map[string]interface{}{}
	for _, m := range dash.mcps {
		x := m["x-tyk-api-gateway"].(map[string]interface{})
		ss := x["server"].(map[string]interface{})["authentication"].(map[string]interface{})["securitySchemes"].(map[string]interface{})
		defaults[x["info"].(map[string]interface{})["name"].(string)] = ss["jwtAuth"].(map[string]interface{})["defaultPolicies"]
	}
	assert.Equal(t, []interface{}{"pol-admin"}, defaults["admin-picked"], "the administrator's pick is bound")
	for _, name := range []string{"op-owned", "op-blank"} {
		require.Len(t, defaults[name], 1, name)
		assert.NotEqual(t, "pol-admin", defaults[name].([]interface{})[0], "%s gets a Studio-owned policy", name)
	}
}
