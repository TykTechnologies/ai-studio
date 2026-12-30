package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
)

func TestAgentTypeAPI(t *testing.T) {
	f := setupLifecycleAPI(t)
	db := f.api.service.DB
	require.NoError(t, models.EnsureAgentTypes(db))
	call := func(method, path string, body any, want int, out any) {
		t.Helper()
		w := apitest.PerformAuthRequest(f.router, method, "/api/v1/agent-types"+path, body, f.admin.APIKey)
		require.Equal(t, want, w.Code, "%s %s: %s", method, path, w.Body.String())
		if out != nil {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), out))
		}
	}
	var one struct{ Data models.CatalogAgentType }
	pattern := map[string]any{"user_agent_pattern": "Acme-*"}
	call("POST", "", map[string]any{"id": "acme", "name": "Acme", "detection": pattern, "min_version": "1.2"}, http.StatusCreated, &one)
	assert.Equal(t, models.AgentTypeStatusCustom, one.Data.Status)
	assert.Equal(t, "acme-*", one.Data.Detection.UserAgentPattern)
	call("POST", "", map[string]any{"id": "acme", "name": "Acme"}, http.StatusConflict, nil)
	call("POST", "", map[string]any{"id": "acme2", "name": "Acme", "detection": pattern}, http.StatusBadRequest, nil)
	call("POST", "", map[string]any{"id": "acme2"}, http.StatusBadRequest, nil)

	// What GET returns can be sent back.
	var raw struct{ Data map[string]any }
	call("GET", "/acme", nil, http.StatusOK, &raw)
	raw.Data["name"] = "Acme 2"
	call("PUT", "/acme", raw.Data, http.StatusOK, &one)
	assert.Equal(t, []string{"Acme 2", "acme-*", "1.2"}, []string{one.Data.Name, one.Data.Detection.UserAgentPattern, one.Data.MinVersion})

	call("PUT", "/claude_code", map[string]any{"blocked_versions": []string{"2.1.0"}}, http.StatusOK, nil)
	call("PUT", "/claude_code", map[string]any{"name": "Mine"}, http.StatusBadRequest, nil)
	call("PUT", "/claude_code", map[string]any{"detection": pattern}, http.StatusBadRequest, nil)
	call("GET", "/claude_code", nil, http.StatusOK, &one)
	assert.True(t, one.Data.DetectionFixed)

	// A built-in type the gateway does not recognise itself: one that was a
	// custom type before keeps its pattern, which can be cleared and set again.
	require.NoError(t, db.Model(&models.CatalogAgentType{ID: models.AgentTypeGrokBuild}).Select("detection").
		Updates(&models.CatalogAgentType{Detection: models.AgentTypeDetection{UserAgentPattern: "ours"}}).Error)
	for _, p := range []string{"", "ours"} {
		call("PUT", "/grok_build", map[string]any{"detection": map[string]any{"user_agent_pattern": p}}, http.StatusOK, nil)
		one.Data = models.CatalogAgentType{}
		call("GET", "/grok_build", nil, http.StatusOK, &one)
		assert.Equal(t, []any{p, false, models.AgentTypeStatusBuiltin}, []any{one.Data.Detection.UserAgentPattern, one.Data.DetectionFixed, one.Data.Status})
	}
	call("DELETE", "/claude_code", nil, http.StatusConflict, nil)
	call("GET", "/nope", nil, http.StatusNotFound, nil)

	rows := make([]models.CatalogAgentType, models.MaxDiscoveredAgentTypes)
	for i := range rows {
		id := models.DiscoveredAgentTypeID("found-" + string(rune('a'+i/26)) + string(rune('a'+i%26)))
		rows[i] = models.CatalogAgentType{ID: id, Kind: models.AgentTypeKindCodingAgent, Name: id, Status: models.AgentTypeStatusDiscovered}
	}
	require.NoError(t, db.Create(&rows).Error)
	var list AgentTypeListResponse
	call("GET", "", nil, http.StatusOK, &list)
	assert.Equal(t, AgentTypeListMeta{Discovered: models.MaxDiscoveredAgentTypes, DiscoveredLimit: models.MaxDiscoveredAgentTypes, DiscoveredFull: true}, list.Meta)
	call("DELETE", "/"+rows[0].ID, nil, http.StatusNoContent, nil)
	call("DELETE", "/acme", nil, http.StatusNoContent, nil)
	call("GET", "", nil, http.StatusOK, &list)
	assert.Equal(t, AgentTypeListMeta{Discovered: models.MaxDiscoveredAgentTypes - 1, DiscoveredLimit: models.MaxDiscoveredAgentTypes}, list.Meta)

	require.NoError(t, db.Create(&models.AgentPolicyAssignment{PackID: "pack", PackVersion: "1", AgentType: rows[1].ID}).Error)
	call("DELETE", "/"+rows[1].ID, nil, http.StatusConflict, nil)
	call("GET", "/"+rows[1].ID, nil, http.StatusOK, nil)

	custom := make([]models.CatalogAgentType, models.MaxCustomAgentTypes)
	for i := range custom {
		id := fmt.Sprintf("custom_%d", i)
		custom[i] = models.CatalogAgentType{ID: id, Kind: models.AgentTypeKindCodingAgent, Name: id, Status: models.AgentTypeStatusCustom}
	}
	require.NoError(t, db.Create(&custom).Error)
	call("POST", "", map[string]any{"id": "one_more", "name": "One more"}, http.StatusConflict, nil)
	call("GET", "/one_more", nil, http.StatusNotFound, nil)
}

func TestAgentTypeAPI_Permissions(t *testing.T) {
	f := setupLifecycleAPI(t)
	db := f.api.service.DB
	user := func(name string, perms ...string) *models.User {
		role := &models.Role{Name: name, Slug: name, Permissions: perms}
		require.NoError(t, db.Create(role).Error)
		u := models.NewUser()
		u.Email, u.Name, u.Password, u.EmailVerified = name+"@tyk.io", name, "hash", true
		require.NoError(t, u.Create(db))
		require.NoError(t, db.Create(&models.RoleBinding{SubjectType: models.RoleBindingSubjectUser, SubjectID: u.ID, RoleID: role.ID, ScopeType: rbac.ScopeTypeGlobal}).Error)
		return u
	}
	users := map[string]*models.User{
		"read":   user("reader", "agent-types:read"),
		"write":  user("writer", "agent-types:read", "agent-types:write"),
		"delete": user("deleter", "agent-types:read", "agent-types:delete"),
		"":       user("other", "policy-packs:read", "policy-packs:write"),
	}
	for _, r := range []struct{ method, path, needs string }{
		{"GET", "", "read"}, {"POST", "", "write"}, {"GET", "/x", "read"}, {"PUT", "/x", "write"}, {"DELETE", "/x", "delete"},
	} {
		for has, u := range users {
			w := apitest.PerformAuthRequest(f.router, r.method, "/api/v1/agent-types"+r.path, map[string]any{}, u.APIKey)
			// Custom roles grant only in Enterprise.
			may := config.IsEnterprise() && (has == r.needs || r.needs == "read" && has != "")
			assert.Equal(t, !may, w.Code == http.StatusForbidden, "%s %s with %q: %d", r.method, r.path, has, w.Code)
		}
	}
}
