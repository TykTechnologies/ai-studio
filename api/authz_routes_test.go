package api

import (
	"net/http/httptest"
	"sort"
	"strconv"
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

// Every route under /api/v1 must carry a permission annotation. This test
// walks gin's routing table and the annotation registry in both directions
// so an unannotated route, a stale annotation, or a drift between the
// registry key and gin's path joining all fail loudly. It runs in both
// editions because the annotations live in core.
// publicV1Routes are deliberately unauthenticated routes that share the
// /api/v1 prefix but are registered on the public group. Adding to this list
// is a conscious decision to expose an endpoint without any permission.
var publicV1Routes = map[string]bool{
	"GET /api/v1/branding/settings": true,
	"GET /api/v1/branding/logo":     true,
	"GET /api/v1/branding/favicon":  true,
	// Tyk Pump delivers analytics with the connection's ingest token, not a
	// session; the service authenticates the token.
	"POST /api/v1/ingest/tyk-analytics": true,
}

func assertRoutesAnnotated(t *testing.T, api *API) {
	t.Helper()
	var missing, orphan []string
	seen := map[string]bool{}
	for _, r := range api.router.Routes() {
		if !strings.HasPrefix(r.Path, "/api/v1/") {
			continue
		}
		key := routeKey(r.Method, r.Path)
		if publicV1Routes[key] {
			continue
		}
		seen[key] = true
		if _, ok := api.routePerms[key]; !ok {
			missing = append(missing, key)
		}
	}
	for key := range api.routePerms {
		if !seen[key] {
			orphan = append(orphan, key)
		}
	}
	sort.Strings(missing)
	sort.Strings(orphan)
	assert.Empty(t, missing, "routes under /api/v1 without a permission annotation")
	assert.Empty(t, orphan, "annotations that match no registered route")

	for key, e := range api.routePerms {
		if e.dynamic() {
			continue
		}
		for _, p := range e.permissions(nil) {
			assert.True(t, p.Valid(), "%s annotated with unknown permission %q", key, p)
		}
	}
}

func TestAuthzRoutes_AllAnnotated(t *testing.T) {
	api, _ := setupTestAPI(t)
	assertRoutesAnnotated(t, api)
	assert.Greater(t, len(api.routePerms), 300, "sanity: the registry covers the whole management API")
}

// The marketplace routes are only registered when the service is wired, so
// they need their own construction to be covered by the completeness check.
func TestAuthzRoutes_AllAnnotated_WithMarketplace(t *testing.T) {
	db := apitest.SetupTestDB(t)
	service := apitest.SetupTestService(db)
	service.MarketplaceService = services.NewMarketplaceService(db, nil, service.PluginService, nil, t.TempDir(), "", 0)
	config := apitest.SetupTestAuthConfig(db, service)
	authService := apitest.SetupTestAuthService(db, service)
	api := NewAPI(service, true, authService, config, nil, emptyFile, nil)

	assertRoutesAnnotated(t, api)
	_, ok := api.routePerms[routeKey("GET", "/api/v1/marketplace/plugins")]
	assert.True(t, ok, "marketplace routes are annotated")
}

func TestAuthzRoutes_RegistryLookup(t *testing.T) {
	api, _ := setupTestAPI(t)

	get := func(method, path string) permEntry {
		e, ok := api.routePerms[routeKey(method, path)]
		require.True(t, ok, "%s %s", method, path)
		return e
	}
	assert.Equal(t, authz.Read("llms"), get("GET", "/api/v1/llms").perm)
	assert.Equal(t, authz.Write("llms"), get("PATCH", "/api/v1/llms/:id").perm)
	assert.Equal(t, authz.Delete("users"), get("DELETE", "/api/v1/users/:id").perm)
	assert.Equal(t, authz.Execute("filters"), get("POST", "/api/v1/filters/test").perm)
	assert.Equal(t, authz.Write("model-prices"), get("GET", "/api/v1/model-prices/by-name").perm, "get-or-create is a write")
	assert.Equal(t, authz.AnyAdmin, get("POST", "/api/v1/logout").perm)
	assert.Equal(t, authz.AnyAdmin, get("GET", "/api/v1/plugins/sidebar-menu").perm)
	assert.Equal(t, authz.Write("tools"), get("GET", "/api/v1/tools/import/tyk/connections").perm, "importing creates a tool")
	assert.Equal(t, authz.Read("marketplace"), get("GET", "/api/v1/admin/marketplaces").perm)
	// The figures of a coding session, and the content of its calls.
	assert.Equal(t, authz.Read("analytics"), get("GET", "/api/v1/analytics/coding-sessions").perm)
	assert.Equal(t, authz.Read("analytics"), get("GET", "/api/v1/analytics/coding-sessions/:id").perm)
	assert.Equal(t, authz.Read("analytics"), get("GET", "/api/v1/analytics/coding-sessions/:id/calls").perm)
	assert.Equal(t, authz.Read("analytics"), get("GET", "/api/v1/analytics/repository-usage").perm)
	assert.Equal(t, authz.Read("analytics"), get("GET", "/api/v1/analytics/session-usage").perm)
	assert.Equal(t, authz.Read("analytics"), get("GET", "/api/v1/analytics/ledger").perm)
	assert.Equal(t, authz.Read("analytics"), get("GET", "/api/v1/analytics/insights").perm)
	assert.Equal(t, authz.Read("analytics"), get("POST", "/api/v1/analytics/what-if").perm)
	assert.Equal(t, authz.Read("analytics"), get("DELETE", "/api/v1/analytics/what-if/:id").perm)
	for _, path := range []string{"breakdown", "turns", "calls/:call_id/breakdown", "tool-calls", "insights"} {
		assert.Equal(t, authz.Read("analytics"), get("GET", "/api/v1/analytics/coding-sessions/:id/"+path).perm, path)
	}
	assert.Equal(t, authz.Read("proxy-logs"), get("GET", "/api/v1/analytics/proxy-logs-for-app").perm)
	assert.Equal(t, authz.Write("marketplace"), get("POST", "/api/v1/admin/marketplaces/validate").perm, "validate makes Studio fetch a URL")
	assert.Equal(t, authz.Write("sso-profiles"), get("POST", "/api/v1/sso-profiles").perm)

	// Dedicated activate/deactivate routes carry publish, not write.
	assert.Equal(t, authz.Publish("llms"), get("POST", "/api/v1/llms/:id/activate").perm)
	assert.Equal(t, authz.Publish("llms"), get("POST", "/api/v1/llms/:id/deactivate").perm)
	assert.Equal(t, authz.Publish("tools"), get("POST", "/api/v1/tools/:id/activate").perm)
	assert.Equal(t, authz.Publish("datasources"), get("POST", "/api/v1/datasources/:id/deactivate").perm)
	assert.Equal(t, authz.Publish("apps"), get("POST", "/api/v1/apps/:id/activate").perm)
	assert.Equal(t, authz.Write("apps"), get("POST", "/api/v1/apps/:id/activate-credential").perm, "credential toggles stay write")
	assert.Equal(t, authz.Publish("apps"), get("POST", "/api/v1/apps/:id/token-binding/approve").perm, "approving activates the App")
	assert.Equal(t, authz.Delete("apps"), get("POST", "/api/v1/apps/:id/token-binding/reject").perm, "rejecting deletes the App")
	assert.Equal(t, authz.Publish("agents"), get("POST", "/api/v1/agents/:id/activate").perm)
	assert.Equal(t, authz.Publish("model-routers"), get("PATCH", "/api/v1/model-routers/:id/toggle").perm)
	assert.Equal(t, authz.Publish("semantic-routers"), get("PATCH", "/api/v1/semantic-routers/:id/toggle").perm)
	assert.Equal(t, authz.Write("semantic-routers"), get("POST", "/api/v1/semantic-routers/:id/test").perm, "a test prompt spends tokens")
	assert.Equal(t, authz.Publish("plugins"), get("POST", "/api/v1/plugins/:id/enable").perm)
	assert.Equal(t, authz.Publish("plugins"), get("POST", "/api/v1/plugins/:id/disable").perm)
	assert.Equal(t, authz.Write("plugins"), get("POST", "/api/v1/plugins/:id/upgrade").perm)
	assert.Equal(t, authz.Write("plugins"), get("POST", "/api/v1/plugins/:id/upgrade/preview").perm, "the preview pulls and starts the target artifact")
	assert.Equal(t, authz.Publish("metadata"), get("POST", "/api/v1/metadata/schemas/:id/activate").perm)
}

func TestAuthzRoutes_MetadataObjectResolver(t *testing.T) {
	api, _ := setupTestAPI(t)
	e, ok := api.routePerms[routeKey("PUT", "/api/v1/metadata/objects/:object_type/:object_id")]
	require.True(t, ok)
	require.NotNil(t, e.resolve)

	resolveFor := func(objectType string) authz.Permission {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Params = gin.Params{{Key: "object_type", Value: objectType}, {Key: "object_id", Value: "1"}}
		return e.permission(c)
	}
	assert.Equal(t, authz.Write("llms"), resolveFor("llm"))
	assert.Equal(t, authz.Write("tools"), resolveFor("tool"))
	assert.Equal(t, authz.Write("datasources"), resolveFor("datasource"))
	assert.Equal(t, authz.Write("plugins"), resolveFor("plugin_resource"))
	assert.Equal(t, authz.Write("metadata"), resolveFor("something-else"), "unknown types fall back to schema governance")
}

// The plugin routes resolve to the platform-level permission or the
// per-plugin one of the plugin named in the path.
func TestAuthzRoutes_PluginResolvers(t *testing.T) {
	api, db := setupTestAPI(t)
	plugin := &models.Plugin{
		Name:      "Asset catalog",
		Command:   "/bin/true",
		HookType:  models.HookTypeStudioUI,
		HookTypes: []string{models.HookTypeStudioUI},
		Manifest:  map[string]interface{}{"id": "com.example.assets"},
	}
	require.NoError(t, plugin.Create(db))
	const key = "plugin:com.example.assets"
	assert.Equal(t, key, plugin.PermissionKey())

	ctxFor := func(id string, method string) *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Params = gin.Params{{Key: "id", Value: id}, {Key: "method", Value: method}}
		return c
	}
	entry := func(method, path string) permEntry {
		e, ok := api.routePerms[routeKey(method, path)]
		require.True(t, ok, "%s %s", method, path)
		require.True(t, e.dynamic())
		return e
	}
	id := strconv.FormatUint(uint64(plugin.ID), 10)

	get := entry("GET", "/api/v1/plugins/:id")
	assert.Equal(t, []authz.Permission{authz.Read("plugins"), authz.Read(key)}, get.permissions(ctxFor(id, "")))
	assert.Equal(t, authz.Read("plugins"), get.permission(ctxFor(id, "")), "the platform permission is the one a denial reports")
	assert.Equal(t, []authz.Permission{authz.Read("plugins")}, get.permissions(ctxFor("999999", "")), "unknown plugin: platform permission only")

	patch := entry("PATCH", "/api/v1/plugins/:id")
	assert.Equal(t, []authz.Permission{authz.Write("plugins"), authz.Write(key)}, patch.permissions(ctxFor(id, "")))

	rpc := entry("POST", "/api/v1/plugins/:id/rpc/:method")
	assert.Equal(t, []authz.Permission{authz.Write(key)}, rpc.permissions(ctxFor(id, "admin_stats")))
	assert.Equal(t, []authz.Permission{authz.Execute("plugins")}, rpc.permissions(ctxFor("999999", "x")))

	// The umbrella rule makes the resolved permissions satisfiable by the
	// legacy grant, and a per-plugin grant satisfies them without it.
	require.NoError(t, authz.Replace(services.PluginBaseResource(plugin)))
	t.Cleanup(func() { authz.UnregisterPlugin(key) })
	assert.True(t, authz.NewSet(authz.Execute("plugins")).HasAny(rpc.permissions(ctxFor(id, "x"))...))
	assert.True(t, authz.NewSet(authz.Write(key)).HasAny(rpc.permissions(ctxFor(id, "x"))...))
	assert.False(t, authz.NewSet(authz.Read(key)).HasAny(rpc.permissions(ctxFor(id, "x"))...))
	assert.True(t, authz.NewSet(authz.Read(key)).HasAny(get.permissions(ctxFor(id, ""))...))
	assert.False(t, authz.NewSet(authz.Read("plugins")).HasAny(rpc.permissions(ctxFor(id, "x"))...))

	// A manifest rbac block maps methods onto declared sub-resources; the
	// sub-resources are registered from the stored manifest.
	plugin.Manifest["rbac"] = map[string]interface{}{
		"resources": []interface{}{
			map[string]interface{}{"key": "assets", "label": "Assets", "actions": []interface{}{"read", "write", "publish"}},
		},
		"rpc_methods": map[string]interface{}{
			"admin_stats":       "read",
			"admin_list_assets": "assets:read",
			"admin_release":     "assets:publish",
			"admin_typo":        "nope:write",
			"admin_platform":    "plugins:execute",
		},
	}
	require.NoError(t, db.Model(plugin).Select("Manifest").Updates(plugin).Error)
	api.service.SyncPluginPermissions(plugin)
	_, ok := authz.ResourceByKey(key + ":assets")
	require.True(t, ok, "sub-resource registered from the manifest")

	assert.Equal(t, []authz.Permission{authz.Read(key)}, rpc.permissions(ctxFor(id, "admin_stats")))
	assert.Equal(t, []authz.Permission{authz.Read(key + ":assets")}, rpc.permissions(ctxFor(id, "admin_list_assets")))
	assert.Equal(t, []authz.Permission{authz.Publish(key + ":assets")}, rpc.permissions(ctxFor(id, "admin_release")))
	assert.Equal(t, []authz.Permission{authz.Write(key)}, rpc.permissions(ctxFor(id, "admin_typo")), "unknown resource falls back to base write")
	assert.Equal(t, []authz.Permission{authz.Execute("plugins")}, rpc.permissions(ctxFor(id, "admin_platform")))
	assert.Equal(t, []authz.Permission{authz.Write(key)}, rpc.permissions(ctxFor(id, "undeclared")))

	// Runtime registration adds rows beneath the plugin; removeMissing only touches runtime rows.
	pluginKey, removed, err := api.service.RegisterPluginPermissionResources(plugin.ID, []models.PluginPermissionResource{
		{Key: "assets-agent", Label: "Assets: Agent", Actions: models.StringList{"read", "write", "publish"}},
	}, true)
	require.NoError(t, err)
	assert.Equal(t, key, pluginKey)
	assert.Equal(t, 0, removed)
	_, ok = authz.ResourceByKey(key + ":assets-agent")
	assert.True(t, ok)
	_, ok = authz.ResourceByKey(key + ":assets")
	assert.True(t, ok, "manifest rows survive a runtime replace")
	_, _, err = api.service.RegisterPluginPermissionResources(plugin.ID, []models.PluginPermissionResource{
		{Key: "Bad Key", Label: "x", Actions: models.StringList{"read"}},
	}, false)
	assert.Error(t, err)
	_, removed, err = api.service.RegisterPluginPermissionResources(plugin.ID, nil, true)
	require.NoError(t, err)
	assert.Equal(t, 1, removed)
	_, ok = authz.ResourceByKey(key + ":assets-agent")
	assert.False(t, ok)

	// Uninstall removes everything, including the stored rows.
	api.service.RemovePluginPermissions(plugin)
	_, ok = authz.ResourceByKey(key + ":assets")
	assert.False(t, ok)
	rows, err := models.ListPluginPermissionResources(db, plugin.ID)
	require.NoError(t, err)
	assert.Empty(t, rows)
}

func TestPermRouter_RejectsUnknownPermission(t *testing.T) {
	api, _ := setupTestAPI(t)
	g := api.permGroup(gin.New().Group("/x"))
	assert.Panics(t, func() { g.GET("/y", authz.Permission("nope:read"), func(*gin.Context) {}) })
	assert.Panics(t, func() { g.GET("/z", authz.Permission("analytics:write"), func(*gin.Context) {}) })
}

func TestJoinRoutePath_MatchesGin(t *testing.T) {
	assert.Equal(t, "/api/v1/llms", joinRoutePath("/api/v1", "/llms"))
	assert.Equal(t, "/api/v1/admin/marketplaces", joinRoutePath("/api/v1/admin/marketplaces", ""))
	assert.Equal(t, "/api/v1/x/", joinRoutePath("/api/v1", "/x/"))
	assert.Equal(t, "/api/v1/plugins/assets/:id/*filepath", joinRoutePath("/api/v1", "/plugins/assets/:id/*filepath"))
}
