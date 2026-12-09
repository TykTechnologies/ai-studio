//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"net/http"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A connection's internal-host switches let Studio's own calls reach an
// internal address, so, like every asset's switch, only an administrator
// sets or clears them, and a non-administrator cannot move a host the
// switch exempts (E-L3, 4m3m). The execute permission on connections is
// not enough.
func TestTykConnectionInternalHostNeedsAdmin(t *testing.T) {
	h := setupTykMCPEnterpriseAPI(t)
	dash := fakeTykDashboard(t, "user-key-abcd")
	r := h.api.router
	admin := h.admin.APIKey
	db := h.api.service.DB

	operator := models.NewUser()
	operator.Email, operator.Name, operator.Password, operator.EmailVerified = "conn-operator@tyk.io", "Operator", "hash", true
	require.NoError(t, operator.Create(db))
	w := apitest.PerformAuthRequest(r, "POST", "/api/v1/rbac/roles", map[string]interface{}{
		"name": "connection-operator", "permissions": []string{"tyk-connections:read", "tyk-connections:write", "tyk-connections:execute"},
	}, admin)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var role struct{ Data RoleResponse }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &role))
	w = apitest.PerformAuthRequest(r, "POST", "/api/v1/rbac/bindings", map[string]interface{}{
		"subject_type": "user", "subject_id": operator.ID, "role_id": uintFromString(t, role.Data.ID),
	}, admin)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	op := operator.APIKey

	input := func(name string, internal bool) map[string]interface{} {
		url := dash.URL // internal (loopback): needs the switch
		if !internal {
			url = "https://dash.example.com"
		}
		return map[string]interface{}{
			"name": name, "dashboard_url": url, "dashboard_access_token": "user-key-abcd",
			"declared_mode": "full", "allow_internal_host": internal, "gateway_base_url": "https://gw.example.com",
		}
	}

	// Create and probe-unsaved: the switch needs an administrator.
	w = apitest.PerformAuthRequest(r, "POST", "/api/v1/tyk-connections", input("op-internal", true), op)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "Only an administrator")
	w = apitest.PerformAuthRequest(r, "POST", "/api/v1/tyk-connections/probe", input("op-probe", true), op)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())

	create := func(key, name string, internal bool) models.TykConnectionResponse {
		w := apitest.PerformAuthRequest(r, "POST", "/api/v1/tyk-connections", input(name, internal), key)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		var conn models.TykConnectionResponse
		decodeWebhookJSON(t, w, &conn)
		return conn
	}
	patch := func(key string, conn models.TykConnectionResponse, body map[string]interface{}) int {
		body["lock_version"] = conn.LockVersion
		w := apitest.PerformAuthRequest(r, "PATCH", "/api/v1/tyk-connections/"+tykIDStr(conn.ID), body, key)
		return w.Code
	}

	internal := create(admin, "admin-internal", true)
	plain := create(op, "op-plain", false)

	// A non-administrator cannot set or clear the switch...
	assert.Equal(t, http.StatusForbidden, patch(op, plain, map[string]interface{}{"allow_internal_host": true}))
	assert.Equal(t, http.StatusForbidden, patch(op, internal, map[string]interface{}{"allow_internal_host": false}))
	assert.Equal(t, http.StatusForbidden, patch(op, plain, map[string]interface{}{"mdcb_allow_internal_host": true}))
	// ...nor move the host it exempts.
	assert.Equal(t, http.StatusForbidden, patch(op, internal, map[string]interface{}{"dashboard_url": "http://127.0.0.2:9"}))
	// Re-sending the stored values, or other fields, is fine.
	assert.Equal(t, http.StatusOK, patch(op, internal, map[string]interface{}{"dashboard_url": internal.DashboardURL, "allow_internal_host": true, "description": "ops"}))
	got := getTykConnection(t, r, admin, internal.ID)
	assert.Equal(t, "ops", got.Description)

	// Without the switch, a non-administrator may change the URL (to a
	// public host; the URL policy refuses internal ones).
	assert.Equal(t, http.StatusOK, patch(op, plain, map[string]interface{}{"dashboard_url": "https://dash2.example.com"}))

	// An administrator may set a switch.
	plain = getTykConnection(t, r, admin, plain.ID)
	assert.Equal(t, http.StatusOK, patch(admin, plain, map[string]interface{}{"mdcb_allow_internal_host": true}))

	// The MDCB switch exempts the MDCB URL: a non-administrator cannot move it.
	mdcb := &models.TykConnection{Name: "mdcb-internal", DashboardURL: "https://dash3.example.com",
		MDCBURL: "http://127.0.0.1:9100", MDCBAllowInternalHost: true}
	require.NoError(t, db.Create(mdcb).Error)
	mdcbView := getTykConnection(t, r, admin, mdcb.ID)
	assert.Equal(t, http.StatusForbidden, patch(op, mdcbView, map[string]interface{}{"mdcb_url": "http://127.0.0.2:9100"}))

	// allow_internal_host exempts a static Gateway connection's node URLs:
	// a non-administrator cannot change them, but may re-send the stored ones.
	gw := &models.TykConnection{Name: "gw-internal", Kind: models.TykConnectionKindGateway,
		DashboardURL: "http://127.0.0.1:9200", AllowInternalHost: true, GatewayDiscovery: models.TykGatewayDiscoveryStatic}
	gw.SetGatewayNodeURLs([]string{"http://127.0.0.1:9201"})
	require.NoError(t, db.Create(gw).Error)
	gwView := getTykConnection(t, r, admin, gw.ID)
	assert.Equal(t, http.StatusForbidden, patch(op, gwView, map[string]interface{}{"gateway_node_urls": []string{"http://127.0.0.2:9201"}}))
	assert.Equal(t, http.StatusOK, patch(op, gwView, map[string]interface{}{"gateway_node_urls": []string{"http://127.0.0.1:9201"}}))
}

func getTykConnection(t *testing.T, r http.Handler, key string, id uint) models.TykConnectionResponse {
	t.Helper()
	w := apitest.PerformAuthRequest(r, "GET", "/api/v1/tyk-connections/"+tykIDStr(id), nil, key)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var conn models.TykConnectionResponse
	decodeWebhookJSON(t, w, &conn)
	return conn
}
