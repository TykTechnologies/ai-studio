//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A static upstream header is a credential whatever its name
// (midsommar-clean-znqr.140). When the Dashboard rejects a push with a
// message that echoes X-Upstream-Auth's value, neither the API's error nor
// the audit record of the request (which keeps that error) holds it.
func TestTykMCPEnterprise_StaticHeaderValueNeverReachesTheAuditLog(t *testing.T) {
	const token = "tok-audit-7c1e5d"
	h := setupTykMCPEnterpriseAPI(t)
	dash := newWritableFakeDashboard(t, "user-key-abcd")
	r := h.api.router
	key := h.admin.APIKey

	w := apitest.PerformAuthRequest(r, "POST", "/api/v1/tyk-connections", map[string]interface{}{
		"name": "Prod", "dashboard_url": dash.srv.URL, "dashboard_access_token": "user-key-abcd",
		"declared_mode": "full", "allow_internal_host": true, "gateway_base_url": "https://gw.example.com",
	}, key)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var conn models.TykConnectionResponse
	decodeWebhookJSON(t, w, &conn)
	w = apitest.PerformAuthRequest(r, "POST", "/api/v1/tyk-connections/"+tykIDStr(conn.ID)+"/activate", nil, key)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	w = apitest.PerformAuthRequest(r, "POST", "/api/v1/mcp-servers/register", map[string]interface{}{
		"connection_id": conn.ID, "kind": "remote", "name": "Weather MCP", "listen_path": "/weather-mcp/",
		"upstream_url": "https://weather.example.com/mcp", "consumer_auth": "auth_token",
		"upstream_identity":         map[string]interface{}{"mode": models.MCPUpstreamStaticHeader},
		"upstream_auth_header_name": "X-Upstream-Auth", "upstream_auth_token": token,
	}, key)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var created struct {
		Server models.MCPServerResponse `json:"server"`
	}
	decodeWebhookJSON(t, w, &created)
	id := tykIDStr(created.Server.ID)

	w = apitest.PerformAuthRequest(r, "GET", "/api/v1/mcp-servers/"+id, nil, key)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.NotContains(t, w.Body.String(), token, "the API never shows the value")
	var srv models.MCPServerResponse
	decodeWebhookJSON(t, w, &srv)

	dash.mu.Lock()
	dash.rejectPut = "transformRequestHeaders: header X-Upstream-Auth value " + token + " is not allowed"
	dash.mu.Unlock()
	w = apitest.PerformAuthRequest(r, "POST", "/api/v1/mcp-servers/"+id+"/push", map[string]interface{}{
		"definition": json.RawMessage(srv.Definition), "expected_hash": srv.DefinitionHash,
	}, key)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "is not allowed", "the Dashboard's reason is shown")
	assert.NotContains(t, w.Body.String(), token)

	// The audit trail is flushed in batches.
	var recs []models.AuditRecord
	require.Eventually(t, func() bool {
		recs = nil
		h.api.service.DB.Where("status = ?", http.StatusBadRequest).Find(&recs)
		for _, rec := range recs {
			if rec.Error != "" {
				return true
			}
		}
		return false
	}, 5*time.Second, 50*time.Millisecond, "the rejected push is audited")
	var all []models.AuditRecord
	require.NoError(t, h.api.service.DB.Find(&all).Error)
	dump, err := json.Marshal(all)
	require.NoError(t, err)
	assert.Contains(t, string(dump), "is not allowed", "the audit record keeps the Dashboard's reason")
	assert.NotContains(t, string(dump), token, "no audit record holds the value")
}
