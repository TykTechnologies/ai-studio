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

// mcpOperatorAPI is an API with an active full-mode connection and two callers:
// an administrator and an operator who holds the execute permission on MCP
// servers. asURL is an authorization server.
type mcpOperatorAPI struct {
	r         http.Handler
	dash      *writableFakeDashboard
	conn      models.TykConnectionResponse
	asURL     string
	admin, op string
}

func setupMCPOperatorAPI(t *testing.T) mcpOperatorAPI {
	t.Helper()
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
	return mcpOperatorAPI{r: r, dash: dash, conn: conn, asURL: as.URL, admin: admin, op: operator.APIKey}
}

// jwt_policy_id gives every validated OAuth 2.1 token an existing Tyk
// policy's access rights, so only an administrator may set it on a
// registration (znqr.152): anyone else is answered 403, with or without
// dry_run. Leaving it unset stays open to them (Studio then creates and
// owns a policy for the proxy).
func TestTykMCPEnterprise_JWTPolicyIDNeedsAdmin(t *testing.T) {
	f := setupMCPOperatorAPI(t)
	r, dash, conn, admin, op := f.r, f.dash, f.conn, f.admin, f.op
	var w *httptest.ResponseRecorder

	reg := func(name, policy string) map[string]interface{} {
		in := map[string]interface{}{
			"connection_id": conn.ID, "kind": "remote", "name": name, "listen_path": "/" + name + "/",
			"upstream_url": "https://" + name + ".example.com/mcp", "consumer_auth": "oauth21",
			"authorization_servers": []string{f.asURL}, "scopes_supported": []string{"orders:read"},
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

// accepted_upstream_audiences is an administrator's choice, in a registration and
// in a push. Anyone else is answered 403, with or without dry_run, and may
// still push what leaves the choice alone, and learn from a dry run what has
// to be accepted.
func TestTykMCPEnterprise_AcceptedUpstreamAudiencesNeedAdmin(t *testing.T) {
	f := setupMCPOperatorAPI(t)
	const only = "Only an administrator may set accepted_upstream_audiences"
	call := func(path string, body map[string]interface{}, key string) *httptest.ResponseRecorder {
		return apitest.PerformAuthRequest(f.r, "POST", "/api/v1/mcp-servers/"+path, body, key)
	}
	exchange := func(audience string) map[string]interface{} {
		return map[string]interface{}{"enabled": true, "providers": []map[string]interface{}{{"name": "idp", "issuers": []string{f.asURL}, "tokenEndpoint": f.asURL + "/token",
			"clientAuth": map[string]interface{}{"method": "client_secret_basic", "clientId": "gw", "clientSecret": "env://GW"}, "defaultTarget": map[string]interface{}{"audience": audience}}}}
	}
	reg := map[string]interface{}{
		"connection_id": f.conn.ID, "kind": "remote", "name": "orders", "listen_path": "/orders/",
		"upstream_url": "https://orders.example.com/mcp", "consumer_auth": "oauth21",
		"authorization_servers": []string{f.asURL}, "scopes_supported": []string{"orders:read"},
		"token_audience": "https://gw.example.com/orders/", "privacy_score": 20,
		"upstream_identity": map[string]interface{}{"mode": "token_exchange", "token_exchange": map[string]interface{}{
			"token_endpoint": f.asURL + "/token", "client_id": "gw", "client_secret": "env://GW", "audience": "api://orders"}},
	}
	const listed = `"upstream_audiences":["api://orders"]`
	w := call("register?dry_run=1", reg, f.op)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), listed)
	reg["accepted_upstream_audiences"] = []string{"api://orders"}
	for _, path := range []string{"register?dry_run=1", "register"} {
		w = call(path, reg, f.op)
		assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), only)
	}
	w = call("register?dry_run=1", reg, f.admin)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = call("register", reg, f.admin)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var made struct{ Server models.MCPServerResponse }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &made))
	server := tykIDStr(made.Server.ID)

	// push sends the stored definition after edit.
	push := func(key, query string, edit func(doc map[string]interface{}), accept []string) *httptest.ResponseRecorder {
		w := apitest.PerformAuthRequest(f.r, "GET", "/api/v1/mcp-servers/"+server, nil, f.admin)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var detail models.MCPServerResponse
		decodeWebhookJSON(t, w, &detail)
		var doc map[string]interface{}
		require.NoError(t, json.Unmarshal([]byte(detail.Definition), &doc))
		edit(doc)
		body := map[string]interface{}{"definition": doc, "expected_hash": detail.DefinitionHash}
		if accept != nil {
			body["accepted_upstream_audiences"] = accept
		}
		return call(server+"/push"+query, body, key)
	}
	rename := func(title string) func(map[string]interface{}) {
		return func(doc map[string]interface{}) { doc["info"].(map[string]interface{})["title"] = title }
	}
	other := func(doc map[string]interface{}) {
		schemes := doc["x-tyk-api-gateway"].(map[string]interface{})["server"].(map[string]interface{})["authentication"].(map[string]interface{})["securitySchemes"].(map[string]interface{})
		for _, v := range schemes {
			if m := v.(map[string]interface{}); m["tokenExchange"] != nil {
				m["tokenExchange"] = exchange("api://orders-2")
			}
		}
	}
	for _, query := range []string{"?dry_run=1", ""} {
		w = push(f.op, query, other, []string{"api://orders-2"})
		assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), only)
		w = push(f.op, query, other, nil)
		if query == "" {
			assert.Equal(t, http.StatusBadRequest, w.Code, "another audience needs the choice: "+w.Body.String())
		} else {
			assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), `"upstream_audiences":["api://orders-2"]`)
		}
		w = push(f.op, query, rename("Orders 2"), nil)
		assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
		w = push(f.op, query, rename("Orders 3"), []string{})
		assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
		w = push(f.admin, query, other, []string{"api://orders-2"})
		assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}
}
