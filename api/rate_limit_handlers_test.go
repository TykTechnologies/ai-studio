package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func decodeRateLimitRules(t *testing.T, body []byte) RateLimitRulesResponse {
	t.Helper()
	var resp struct {
		Data RateLimitRulesResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &resp), string(body))
	return resp.Data
}

func TestLLMRateLimitRuleHandlers(t *testing.T) {
	api, db := setupTestAPI(t)
	llm := &models.LLM{Name: "Rate Limited", Vendor: models.OPENAI, Active: true}
	require.NoError(t, llm.Create(db))
	path := fmt.Sprintf("/api/v1/llms/%d/rate-limit-rules", llm.ID)

	w := performRequest(api.router, http.MethodGet, path, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	got := decodeRateLimitRules(t, w.Body.Bytes())
	assert.Equal(t, int64(0), got.Version)
	assert.Empty(t, got.Rules)

	rule := func(name string) map[string]any {
		return map[string]any{"name": name, "enabled": true, "limit_type": "requests", "limit_value": 5,
			"dimensions": []string{"app_id"}, "models": []string{"gpt-4o"}}
	}
	w = performRequest(api.router, http.MethodPut, path, map[string]any{"version": 0, "rules": []any{rule("first"), rule("second")}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	got = decodeRateLimitRules(t, w.Body.Bytes())
	require.Len(t, got.Rules, 2)
	assert.Equal(t, int64(1), got.Version)
	assert.Equal(t, 60, got.Rules[0].WindowSeconds)
	assert.Equal(t, []string{"gpt-4o"}, got.Rules[0].Models)
	assert.Equal(t, map[string]string{}, got.Rules[0].Match)

	// Reorder by sending the rules back (ids and counter groups round-trip).
	first, second := got.Rules[0], got.Rules[1]
	w = performRequest(api.router, http.MethodPut, path, map[string]any{"version": 1, "rules": []any{second, first}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	got = decodeRateLimitRules(t, w.Body.Bytes())
	assert.Equal(t, []uint{second.ID, first.ID}, []uint{got.Rules[0].ID, got.Rules[1].ID})
	assert.Equal(t, first.CounterGroup, got.Rules[1].CounterGroup)

	// Stale version: 409.
	w = performRequest(api.router, http.MethodPut, path, map[string]any{"version": 1, "rules": []any{}})
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	// Invalid rule: 400 with the validation message.
	bad := rule("bad")
	bad["dimensions"] = []string{"llm_id"}
	w = performRequest(api.router, http.MethodPut, path, map[string]any{"version": 2, "rules": []any{bad}})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), `rule 1 (\"bad\"): invalid dimension: llm_id`)

	w = performRequest(api.router, http.MethodGet, "/api/v1/llms/999999/rate-limit-rules", nil)
	assert.Equal(t, http.StatusNotFound, w.Code)

	// Deleting the LLM deletes its rules.
	w = performRequest(api.router, http.MethodDelete, fmt.Sprintf("/api/v1/llms/%d", llm.ID), nil)
	require.Less(t, w.Code, 300, w.Body.String())
	var n int64
	require.NoError(t, db.Model(&models.LLMRateLimitRule{}).Where("llm_id = ?", llm.ID).Count(&n).Error)
	assert.Zero(t, n)
}

func TestRateLimitSettingsHandlers(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "rate-limit-settings-test-key")
	api, db := setupTestAPI(t)
	require.NoError(t, (&models.LLM{Name: "EU", Vendor: models.OPENAI, Namespace: "eu"}).Create(db))

	w := performRequest(api.router, http.MethodPut, "/api/v1/rate-limit-settings/default",
		map[string]any{"backend": "redis", "redis_url": "redis://r:6379", "redis_password": "hunter2"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.NotContains(t, w.Body.String(), "hunter2")
	assert.Contains(t, w.Body.String(), `"redis_password":"[redacted]"`)
	assert.Contains(t, w.Body.String(), `"fail_open":true`, "fail_open defaults to true")

	// The redaction marker keeps the stored password.
	w = performRequest(api.router, http.MethodPut, "/api/v1/rate-limit-settings/default",
		map[string]any{"backend": "redis", "redis_url": "redis://r:6379", "redis_password": "[redacted]", "fail_open": false})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	stored, err := models.GetRateLimitSettings(db, "")
	require.NoError(t, err)
	assert.Equal(t, "hunter2", stored.RedisPassword)
	assert.False(t, stored.FailOpen)

	// A reference needs secrets read, which the test API's anonymous caller
	// lacks (TestRateLimitSettings_SecretReferenceNeedsSecretsRead); stored
	// directly, it is listed as written.
	ref := "$SECRET/EU_REDIS"
	_, err = api.service.UpsertRateLimitSettings("eu", services.RateLimitSettingsInput{Backend: "redis", RedisURL: "redis://eu:6379", RedisPassword: &ref})
	require.NoError(t, err)

	w = performRequest(api.router, http.MethodGet, "/api/v1/rate-limit-settings", nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.NotContains(t, w.Body.String(), "hunter2")
	var list struct {
		Data RateLimitSettingsListResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	require.Len(t, list.Data.Settings, 2)
	assert.Equal(t, "", list.Data.Settings[0].Namespace)
	assert.True(t, list.Data.Settings[0].RedisPasswordSet)
	assert.Equal(t, "$SECRET/EU_REDIS", list.Data.Settings[1].RedisPassword)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/rate-limit-settings", nil)
	req.RemoteAddr = "10.0.0.5:40000"
	req.Header.Set("X-Forwarded-For", "192.0.2.1, 198.51.100.7")
	w = httptest.NewRecorder()
	api.router.ServeHTTP(w, req)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	assert.Equal(t, "198.51.100.7", list.Data.ClientAddress)
	assert.Equal(t, []string{"eu"}, list.Data.LLMNamespaces)

	// A password in the URL's userinfo is redacted too, and kept when the
	// redacted URL is sent back; under another host it is refused.
	w = performRequest(api.router, http.MethodPut, "/api/v1/rate-limit-settings/us",
		map[string]any{"backend": "redis", "redis_url": "redis://user:urlpass@us:6379/0"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.NotContains(t, w.Body.String(), "urlpass")
	var one struct {
		Data RateLimitSettingsResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &one))
	assert.Equal(t, "redis://user:[redacted]@us:6379/0", one.Data.RedisURL)
	w = performRequest(api.router, http.MethodPut, "/api/v1/rate-limit-settings/us",
		map[string]any{"backend": "redis", "redis_url": one.Data.RedisURL, "fail_open": false})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	us, err := models.GetRateLimitSettings(db, "us")
	require.NoError(t, err)
	assert.Equal(t, "redis://user:urlpass@us:6379/0", us.RedisURL)
	w = performRequest(api.router, http.MethodPut, "/api/v1/rate-limit-settings/us",
		map[string]any{"backend": "redis", "redis_url": "redis://user:[redacted]@attacker:6379/0"})
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = performRequest(api.router, http.MethodGet, "/api/v1/rate-limit-settings", nil)
	assert.NotContains(t, w.Body.String(), "urlpass")

	w = performRequest(api.router, http.MethodPut, "/api/v1/rate-limit-settings/eu", map[string]any{"backend": "redis"})
	assert.Equal(t, http.StatusBadRequest, w.Code, "redis without a URL")

	w = performRequest(api.router, http.MethodDelete, "/api/v1/rate-limit-settings/default", nil)
	assert.Equal(t, http.StatusBadRequest, w.Code, "the default row stays")
	w = performRequest(api.router, http.MethodDelete, "/api/v1/rate-limit-settings/eu", nil)
	assert.Equal(t, http.StatusNoContent, w.Code)
	w = performRequest(api.router, http.MethodDelete, "/api/v1/rate-limit-settings/eu", nil)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

// The routes' permissions: rules under LLM read/write, settings for full
// administrators; a member without them is refused.
func TestRateLimitRoutes_Authz(t *testing.T) {
	api, admin, member := setupAuthzAPI(t)
	assert.Equal(t, authz.Read("llms"), api.routePerms[routeKey("GET", "/api/v1/llms/:id/rate-limit-rules")].perm)
	assert.Equal(t, authz.Write("llms"), api.routePerms[routeKey("PUT", "/api/v1/llms/:id/rate-limit-rules")].perm)
	for _, k := range []string{"GET /api/v1/rate-limit-settings", "PUT /api/v1/rate-limit-settings/:namespace", "DELETE /api/v1/rate-limit-settings/:namespace"} {
		assert.Equal(t, authz.FullAdmin, api.routePerms[k].perm, k)
	}

	llm := &models.LLM{Name: "Guarded", Vendor: models.OPENAI}
	require.NoError(t, llm.Create(api.service.DB))
	rules := fmt.Sprintf("/api/v1/llms/%d/rate-limit-rules", llm.ID)
	body := map[string]any{"version": 0, "rules": []any{}}
	settings := map[string]any{"backend": "memory"}

	w := apitest.PerformAuthRequest(api.router, http.MethodPut, rules, body, member.APIKey)
	assert.Equal(t, http.StatusForbidden, w.Code, "no LLM write")
	w = apitest.PerformAuthRequest(api.router, http.MethodPut, "/api/v1/rate-limit-settings/default", settings, member.APIKey)
	assert.Equal(t, http.StatusForbidden, w.Code, "not an administrator")
	w = apitest.PerformAuthRequest(api.router, http.MethodGet, "/api/v1/rate-limit-settings", nil, member.APIKey)
	assert.Equal(t, http.StatusForbidden, w.Code)

	w = apitest.PerformAuthRequest(api.router, http.MethodPut, rules, body, admin.APIKey)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = apitest.PerformAuthRequest(api.router, http.MethodPut, "/api/v1/rate-limit-settings/default", settings, admin.APIKey)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

// A $SECRET/ or $ENV/ reference in the Redis password needs secrets read:
// the edge resolves it and sends the value to the Redis server the writer
// names. The route is for full administrators, who hold it; the handler
// checks it all the same.
func TestRateLimitSettings_SecretReferenceNeedsSecretsRead(t *testing.T) {
	api, _ := setupTestAPI(t)
	put := func(perms authz.Set, password string) int {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPut, "/api/v1/rate-limit-settings/eu",
			strings.NewReader(fmt.Sprintf(`{"backend":"redis","redis_url":"redis://eu:6379","redis_password":%q}`, password)))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Params = gin.Params{{Key: "namespace", Value: "eu"}}
		authz.WithContext(c, authz.NewContext(7, false, func() (authz.Set, error) { return perms, nil }))
		api.upsertRateLimitSettings(c)
		return w.Code
	}
	without := authz.NewSet(authz.Read("llms"))
	with := authz.NewSet(authz.Read("secrets"))

	assert.Equal(t, http.StatusForbidden, put(without, "$SECRET/EU_REDIS"))
	assert.Equal(t, http.StatusForbidden, put(without, "$ENV/EU_REDIS"))
	assert.Equal(t, http.StatusOK, put(without, "literal"))
	assert.Equal(t, http.StatusOK, put(with, "$SECRET/EU_REDIS"))
	assert.Equal(t, http.StatusOK, put(without, "$SECRET/EU_REDIS"), "keeping the stored reference needs nothing")
}

// The rule set names the Microgateways that serve the LLM but predate the
// identity dimensions (they skip such rules), on read and on save (znqr.29).
func TestLLMRateLimitRules_IdentityDimensionsAndOlderEdges(t *testing.T) {
	api, db := setupTestAPI(t)
	llm := &models.LLM{Name: "By identity", Vendor: models.OPENAI, Active: true, Namespace: "eu"}
	require.NoError(t, llm.Create(db))
	path := fmt.Sprintf("/api/v1/llms/%d/rate-limit-rules", llm.ID)

	edge := func(id, namespace, status, caps string) {
		require.NoError(t, db.Create(&models.EdgeInstance{EdgeID: id, Namespace: namespace, Status: status,
			Metadata: map[string]interface{}{models.EdgeMetadataCapabilities: caps}}).Error)
	}
	older := models.EdgeCapabilityProjects + "," + models.EdgeCapabilityIdentityRequirements
	edge("old-eu", "eu", models.EdgeStatusConnected, older)
	edge("new-eu", "eu", models.EdgeStatusConnected, older+","+models.EdgeCapabilityIdentityRateLimits)
	edge("gone-eu", "eu", models.EdgeStatusDisconnected, older)
	edge("old-us", "us", models.EdgeStatusConnected, older)

	check := func(w *httptest.ResponseRecorder) RateLimitRulesResponse {
		t.Helper()
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		got := decodeRateLimitRules(t, w.Body.Bytes())
		require.NotNil(t, got.SomeEdgesWithoutIdentityLimits)
		assert.True(t, *got.SomeEdgesWithoutIdentityLimits)
		require.Len(t, got.EdgesWithoutIdentityLimits, 1)
		assert.Equal(t, "old-eu", got.EdgesWithoutIdentityLimits[0].EdgeID)
		return got
	}
	check(performRequest(api.router, http.MethodGet, path, nil))
	got := check(performRequest(api.router, http.MethodPut, path, map[string]any{"version": 0, "rules": []any{map[string]any{
		"name": "per user", "enabled": true, "limit_type": "requests", "limit_value": 5,
		"dimensions": []string{"identity_user_id"}, "match": map[string]string{"agent_type": "claude_code"}}}}))
	require.Len(t, got.Rules, 1)
	assert.Equal(t, []string{"identity_user_id"}, got.Rules[0].Dimensions)
	assert.Equal(t, map[string]string{"agent_type": "claude_code"}, got.Rules[0].Match)

	require.NoError(t, db.Where("edge_id = ?", "old-eu").Delete(&models.EdgeInstance{}).Error)
	w := performRequest(api.router, http.MethodGet, path, nil)
	assert.Contains(t, w.Body.String(), `"some_edges_without_identity_limits":false`)

	require.NoError(t, db.Migrator().DropTable(&models.EdgeInstance{}))
	w = performRequest(api.router, http.MethodGet, path, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"some_edges_without_identity_limits":null`, "not known is not none")
}

// Everyone who can read the rules learns that some Microgateways skip them;
// which ones is for the callers GET /edges answers.
func TestLLMRateLimitRules_OlderEdgesNamedToEdgeReaders(t *testing.T) {
	f := newWorkspaceFixture(t)
	llm := &models.LLM{Name: "In W1", Vendor: models.OPENAI, Active: true, WorkspaceID: f.w1}
	require.NoError(t, f.db.Create(llm).Error)
	require.NoError(t, f.db.Create(&models.EdgeInstance{EdgeID: "edge-secret-name", Status: models.EdgeStatusConnected}).Error)

	var grants authz.Grants
	engine := gin.New()
	g := engine.Group("/api/v1", func(c *gin.Context) {
		c.Set("user", &models.User{ID: 7})
		current := grants
		authz.WithContext(c, authz.NewGrantsContext(7, false, func() (authz.Grants, error) { return current, nil }))
	}, f.api.requireRoutePermission())
	g.GET("/llms/:id/rate-limit-rules", f.api.onObject(&models.LLM{}, authz.Read("llms")), f.api.getLLMRateLimitRules)
	g.GET("/edges", f.api.listEdges)
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}

	for name, tc := range map[string]struct {
		grants authz.Grants
		named  bool
	}{
		"llms:read only": {authz.GlobalGrants(authz.NewSet(authz.Read("llms"))), false},
		"and edges:read": {authz.GlobalGrants(authz.NewSet(authz.Read("llms"), authz.Read("edges"))), true},
		// GET /edges needs a global grant: one in a Workspace names nothing.
		"in the Workspace only": {scoped(f.w1, authz.Read("llms"), authz.Read("edges")), false},
		"in the Workspace, edges:read globally": {authz.Grants{Global: authz.NewSet(authz.Read("edges")),
			Workspaces: map[uint]authz.Set{f.w1: authz.NewSet(authz.Read("llms"))}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			grants = tc.grants
			w := get(fmt.Sprintf("/api/v1/llms/%d/rate-limit-rules", llm.ID))
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), `"some_edges_without_identity_limits":true`)
			assert.Equal(t, tc.named, strings.Contains(w.Body.String(), "edge-secret-name"), w.Body.String())
			assert.Equal(t, tc.named, strings.Contains(w.Body.String(), `"edges_without_identity_limits"`))
			assert.Equal(t, tc.named, get("/api/v1/edges").Code == http.StatusOK, "as GET /edges")
		})
	}
}
