package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

func signInAdminRouter(f *deviceFixture) *gin.Engine {
	r := gin.New()
	sic := f.api.requireSignInClients
	r.GET("/sign-in-clients", sic, f.api.listSignInClients)
	r.GET("/sign-in-clients/:agentType", sic, f.api.getSignInClient)
	r.PUT("/sign-in-clients/:agentType", sic, f.api.updateSignInClient)
	r.PUT("/sign-in-clients/:agentType/policies", sic, f.api.assignSignInPolicy)
	r.DELETE("/sign-in-clients/:agentType/policies", sic, f.api.removeSignInPolicy)
	return r
}

func TestSignInClientAdminAPI(t *testing.T) {
	withDeviceGrant(t, true)
	f := newDeviceFixture(t)
	r := signInAdminRouter(f)
	p := models.Project{Name: "alpha", BudgetCode: "ALPHA", Status: models.ProjectStatusActive}
	require.NoError(t, f.db.Create(&p).Error)

	w := performOAuthRequest(r, "GET", "/sign-in-clients", nil, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var list struct{ Data []SignInClientResponse }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	require.Len(t, list.Data, len(models.SignInAgentTypes))
	cc := list.Data[0]
	assert.Equal(t, models.AgentTypeClaudeCode, cc.AgentType)
	assert.Equal(t, "claude-code", cc.Slug)
	assert.Contains(t, cc.GatewayURL, "/x/claude-code")
	assert.Equal(t, models.DefaultSignInTokenTTLSeconds, cc.TokenTTLSeconds)
	assert.Empty(t, cc.Policies)

	get := func(path string) SignInClientResponse {
		w := performOAuthRequest(r, "GET", path, nil, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var out struct{ Data SignInClientResponse }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return out.Data
	}
	assert.Equal(t, cc.ClientID, get("/sign-in-clients/claude_code").ClientID, "the contract id")
	assert.Equal(t, cc.ClientID, get("/sign-in-clients/claude-code").ClientID, "or the slug")
	assert.Equal(t, http.StatusNotFound, performOAuthRequest(r, "GET", "/sign-in-clients/nope", nil, nil).Code)

	t.Run("update", func(t *testing.T) {
		w := performOAuthRequest(r, "PUT", "/sign-in-clients/codex", map[string]any{
			"client_name": "Codex CLI", "redirect_uris": []string{"http://127.0.0.1:1455/auth/callback"},
			"token_ttl_seconds": 7200, "default_project_id": p.ID,
		}, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		got := get("/sign-in-clients/codex")
		assert.Equal(t, "Codex CLI", got.ClientName)
		assert.Equal(t, 7200, got.TokenTTLSeconds)
		assert.Equal(t, p.ID, *got.DefaultProjectID)
		assert.Equal(t, "codex", got.ClientID, "fixed")

		for name, body := range map[string]map[string]any{
			"not loopback":    {"redirect_uris": []string{"https://evil.example/cb"}},
			"no URIs":         {"redirect_uris": []string{}},
			"ttl too short":   {"token_ttl_seconds": 60},
			"ttl too long":    {"token_ttl_seconds": 100000},
			"unknown project": {"default_project_id": 999},
			"empty name":      {"client_name": " "},
		} {
			w := performOAuthRequest(r, "PUT", "/sign-in-clients/codex", body, nil)
			assert.Equal(t, http.StatusBadRequest, w.Code, name)
		}
		w = performOAuthRequest(r, "PUT", "/sign-in-clients/codex", map[string]any{"default_project_id": 0}, nil)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Nil(t, get("/sign-in-clients/codex").DefaultProjectID, "0 clears it")
	})

	t.Run("policies", func(t *testing.T) {
		put := func(body map[string]any) int {
			return performOAuthRequest(r, "PUT", "/sign-in-clients/claude-code/policies", body, nil).Code
		}
		require.Equal(t, http.StatusOK, put(map[string]any{"pack_id": "acme", "pack_version": "1"}))
		require.Equal(t, http.StatusOK, put(map[string]any{"pack_id": "acme", "pack_version": "2"}), "replaces")
		require.Equal(t, http.StatusOK, put(map[string]any{"pack_id": "alpha", "pack_version": "1", "project_id": p.ID}))
		assert.Equal(t, http.StatusBadRequest, put(map[string]any{"pack_id": "x", "pack_version": "1", "project_id": 999}))
		assert.Equal(t, http.StatusBadRequest, put(map[string]any{"pack_id": "x"}))
		got := get("/sign-in-clients/claude-code")
		require.Len(t, got.Policies, 2)
		assert.Nil(t, got.Policies[0].ProjectID, "Studio-wide first")
		assert.Equal(t, "2", got.Policies[0].PackVersion)
		assert.Empty(t, got.Policies[0].Checksum)

		assert.Equal(t, http.StatusNoContent, performOAuthRequest(r, "DELETE", "/sign-in-clients/claude-code/policies?project_id="+jsonID(p.ID), nil, nil).Code)
		assert.Equal(t, http.StatusNotFound, performOAuthRequest(r, "DELETE", "/sign-in-clients/claude-code/policies?project_id="+jsonID(p.ID), nil, nil).Code)
		assert.Equal(t, http.StatusNoContent, performOAuthRequest(r, "DELETE", "/sign-in-clients/claude-code/policies", nil, nil).Code)
		assert.Empty(t, get("/sign-in-clients/claude-code").Policies)
	})

	withDeviceGrant(t, false)
	assert.Equal(t, http.StatusPaymentRequired, performOAuthRequest(r, "GET", "/sign-in-clients", nil, nil).Code, "Community Edition")
}

func jsonID(id uint) string {
	b, _ := json.Marshal(id)
	return string(b)
}
