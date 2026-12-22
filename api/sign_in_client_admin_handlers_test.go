package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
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
		packs := services.NewPolicyPackService(f.db)
		for _, id := range []string{"acme", "alpha"} {
			_, err := packs.Create(id, id, "")
			require.NoError(t, err)
			_, err = packs.Publish(id, []byte(`{"schema_version":1}`), 1)
			require.NoError(t, err)
		}
		require.Equal(t, http.StatusOK, put(map[string]any{"pack_id": "acme", "pack_version": "1"}))
		assert.Equal(t, http.StatusBadRequest, put(map[string]any{"pack_id": "acme", "pack_version": "2"}), "not published")
		v2, err := packs.Publish("acme", []byte(`{"schema_version":1,"headers":{"hints":true}}`), 1)
		require.NoError(t, err)
		assert.Equal(t, http.StatusBadRequest, put(map[string]any{"pack_id": "acme", "pack_version": "1"}), "no longer current")
		require.Equal(t, http.StatusOK, put(map[string]any{"pack_id": "acme", "pack_version": "2"}), "replaces")
		require.Equal(t, http.StatusOK, put(map[string]any{"pack_id": "alpha", "pack_version": "1", "project_id": p.ID}))
		assert.Equal(t, http.StatusBadRequest, put(map[string]any{"pack_id": "x", "pack_version": "1", "project_id": 999}))
		assert.Equal(t, http.StatusBadRequest, put(map[string]any{"pack_id": "alpha", "pack_version": "1", "project_id": 999}))
		assert.Equal(t, http.StatusBadRequest, put(map[string]any{"pack_id": "x", "pack_version": "1"}), "unknown pack")
		assert.Equal(t, http.StatusBadRequest, put(map[string]any{"pack_id": "x"}))
		got := get("/sign-in-clients/claude-code")
		require.Len(t, got.Policies, 2)
		assert.Nil(t, got.Policies[0].ProjectID, "Studio-wide first")
		assert.Equal(t, "2", got.Policies[0].PackVersion)
		assert.Equal(t, v2.Checksum, got.Policies[0].Checksum)

		// A project's pack for every agent type beats the Studio-wide one
		// there: the page has to show it, on both routes.
		beta := models.Project{Name: "beta", BudgetCode: "BETA", Status: models.ProjectStatusActive}
		require.NoError(t, f.db.Create(&beta).Error)
		for _, id := range []uint{p.ID, beta.ID} {
			_, err = packs.Assign("", &id, "acme")
			require.NoError(t, err)
		}
		w := performOAuthRequest(r, "GET", "/sign-in-clients", nil, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
		for _, cl := range []SignInClientResponse{get("/sign-in-clients/claude-code"), list.Data[0]} {
			assert.Len(t, cl.Policies, 2, "its own only")
			require.Len(t, cl.EffectivePolicies, 3)
			assert.Nil(t, cl.EffectivePolicies[0].ProjectID)
			assert.Equal(t, "alpha", cl.EffectivePolicies[1].Assignment.PackID, "the agent type's own wins")
			assert.Equal(t, beta.ID, *cl.EffectivePolicies[2].ProjectID)
			assert.Equal(t, "acme", cl.EffectivePolicies[2].Assignment.PackID)
			assert.Empty(t, cl.EffectivePolicies[2].Assignment.AgentType, "from the project")
		}
		assert.Len(t, get("/sign-in-clients/codex").EffectivePolicies, 2, "the projects' only")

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

// Every sign-in client route is for full administrators: a user with no
// permissions and one with broad, but not full, global permissions both get
// 403, through the real router (authz.FullAdmin runs before the Edition
// check, so this holds in both Editions).
func TestSignInClientAdminAPI_FullAdminsOnly(t *testing.T) {
	f := setupLifecycleAPI(t)
	db := f.api.service.DB

	// "broad" holds many permissions, but not "*": it passes authz.AnyAdmin.
	// Custom roles grant only in Enterprise, so the ENT run is the one that
	// tells FullAdmin from AnyAdmin on these routes.
	role := &models.Role{Name: "Broad", Slug: "broad-admin", Permissions: []string{
		"llms:read", "llms:write", "apps:read", "apps:write", "users:read", "users:write", "projects:read", "projects:write",
		"edges:read", "edges:execute", "secrets:read", "secrets:write",
	}}
	require.NoError(t, db.Create(role).Error)
	broad := models.NewUser()
	broad.Email, broad.Name, broad.Password, broad.EmailVerified = "broad@tyk.io", "Broad", "hash", true
	require.NoError(t, broad.Create(db))
	require.NoError(t, db.Create(&models.RoleBinding{SubjectType: models.RoleBindingSubjectUser, SubjectID: broad.ID, RoleID: role.ID, ScopeType: rbac.ScopeTypeGlobal}).Error)

	routes := []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/v1/sign-in-clients", nil},
		{"GET", "/api/v1/sign-in-clients/claude-code", nil},
		{"PUT", "/api/v1/sign-in-clients/claude-code", map[string]any{"token_ttl_seconds": 600}},
		{"PUT", "/api/v1/sign-in-clients/claude-code/policies", map[string]any{"pack_id": "acme", "pack_version": "1"}},
		{"DELETE", "/api/v1/sign-in-clients/claude-code/policies", nil},
	}
	for _, r := range routes {
		for _, u := range []*models.User{f.member, broad} {
			w := apitest.PerformAuthRequest(f.router, r.method, r.path, r.body, u.APIKey)
			assert.Equal(t, http.StatusForbidden, w.Code, "%s %s as %s: %s", r.method, r.path, u.Email, w.Body.String())
		}
		w := apitest.PerformAuthRequest(f.router, r.method, r.path, r.body, f.admin.APIKey)
		assert.NotEqual(t, http.StatusForbidden, w.Code, "%s %s as the full administrator", r.method, r.path)
	}
	var n int64
	require.NoError(t, db.Model(&models.AgentPolicyAssignment{}).Count(&n).Error)
	assert.Zero(t, n, "nothing was assigned by a refused request")
}
