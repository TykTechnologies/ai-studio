package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
)

func features(on map[string]bool) func(string) bool {
	return func(name string) bool { return on[name] }
}

func allFeatures() map[string]bool {
	return map[string]bool{
		"feature_portal": true, "feature_chat": true, "feature_gateway": true,
		"feature_groups": true, "feature_rbac": true, "feature_model_router": true,
		"feature_semantic_router": true, "feature_tyk_mcp": true, "feature_webhooks": true,
		"feature_agent_tracing": true, "feature_spend_anomalies": true,
	}
}

func labels(items []NavItem) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.Text
	}
	return out
}

func find(items []NavItem, id string) *NavItem {
	for i := range items {
		if items[i].ID == id {
			return &items[i]
		}
		if f := find(items[i].Items, id); f != nil {
			return f
		}
	}
	return nil
}

func allowAll(NavItem) bool { return true }

func TestAdminNavGroupOrder(t *testing.T) {
	nav := filterNav(adminNav(navInputs{features: features(allFeatures()), enterprise: true}), allowAll)
	assert.Equal(t, []string{
		"Overview", "Analytics", "Spend anomalies", "Access", "Catalogs", "Agents", "Model management",
		"Context management", "Portal administration", "Community", "Governance",
		"Settings", "Chat administration", "Plugins",
	}, labels(nav))
}

// Every entry in the admin drawer has its own accessible name, and none
// repeats a console tab (TopNavigation: "Chat", "AI Portal",
// "Administration"), so screen-reader users and role/name locators can tell
// a drawer group from the surface it administers (#514 F3).
func TestAdminNavLabelsAreUnique(t *testing.T) {
	nav := filterNav(adminNav(navInputs{features: features(allFeatures()), enterprise: true}), allowAll)
	seen := map[string]string{"Chat": "a console tab", "AI Portal": "a console tab", "Administration": "a console tab"}
	var walk func(items []NavItem)
	walk = func(items []NavItem) {
		for _, it := range items {
			if prev, dup := seen[it.Text]; dup {
				t.Errorf("nav label %q (%s) repeats %s", it.Text, it.ID, prev)
			}
			seen[it.Text] = it.ID
			walk(it.Items)
		}
	}
	walk(nav)
}

// Plugin sections sit after Governance (after Community in CE, where there
// is no Governance), sorted by label, and before Settings.
func TestAdminNavPluginSections(t *testing.T) {
	plugins := []services.SidebarMenuItem{
		{ID: "plugin_2", Label: "Zeta Tools", PluginID: 2, SubItems: []services.SidebarSubItem{{ID: "z1", Text: "Home", Path: "/admin/plugins/zeta"}}},
		{ID: "plugin_1", Label: "Asset Catalog", PluginID: 1, RequiredPermission: "plugin_1:read", SubItems: []services.SidebarSubItem{
			{ID: "a1", Text: "Overview", Path: "/admin/ac"},
			{ID: "a2", Text: "Detail", Path: "/admin/ac/detail", RequiredPermission: "plugin_1:write"},
		}},
	}
	nav := filterNav(adminNav(navInputs{features: features(allFeatures()), enterprise: true, plugins: plugins}), allowAll)
	l := labels(nav)
	i := indexOf(l, "Governance")
	assert.Equal(t, []string{"Governance", "Asset Catalog", "Zeta Tools", "Settings"}, l[i:i+4])
	assert.Equal(t, "Plugins", l[len(l)-1])

	ac := find(nav, "plugin_1")
	require.NotNil(t, ac)
	assert.Equal(t, "puzzle-piece", ac.Icon)
	assert.Equal(t, uint(1), ac.PluginID)
	assert.True(t, find(nav, "a1").Exact, "a page whose path prefixes a sibling's is exact")
	assert.False(t, find(nav, "a2").Exact)
	assert.Equal(t, "plugin_1:read", find(nav, "a1").Permission, "a page inherits its section's permission")
	assert.Equal(t, "plugin_1:write", find(nav, "a2").Permission)
	assert.Equal(t, "plugins:execute", find(nav, "z1").Permission, "plugin pages default to plugins:execute")

	ce := labels(filterNav(adminNav(navInputs{features: features(allFeatures()), plugins: plugins[:1]}), allowAll))
	assert.NotContains(t, ce, "Governance")
	assert.Equal(t, indexOf(ce, "Community")+1, indexOf(ce, "Zeta Tools"))
	assert.Equal(t, indexOf(ce, "Zeta Tools")+1, indexOf(ce, "Settings"))
}

func TestAdminNavEditionsAndModes(t *testing.T) {
	ent := filterNav(adminNav(navInputs{features: features(allFeatures()), enterprise: true}), allowAll)
	for _, id := range []string{"compliance", "audit", "metadata-schemas", "metadata-vocabularies", "metadata-compliance", "webhooks", "filters", "marketplace-settings"} {
		assert.NotNil(t, find(ent, id), id)
	}
	assert.Equal(t, "/admin/users", find(ent, "users").Path)
	assert.Nil(t, find(ent, "sso-profiles"), "identity providers need SSO, local sign-in and the permission")

	ce := filterNav(adminNav(navInputs{features: features(allFeatures())}), allowAll)
	for _, id := range []string{"governance", "filters", "marketplace-settings"} {
		assert.Nil(t, find(ce, id), id)
	}
	assert.NotNil(t, find(ce, "secrets"))

	gatewayOnly := labels(filterNav(adminNav(navInputs{features: features(map[string]bool{"feature_gateway": true, "feature_groups": true})}), allowAll))
	assert.Contains(t, gatewayOnly, "Apps & credentials")
	assert.NotContains(t, gatewayOnly, "Portal administration")
	assert.NotContains(t, gatewayOnly, "Catalogs")
	assert.NotContains(t, gatewayOnly, "Chat administration")
	assert.Equal(t, indexOf(gatewayOnly, "Context management")+1, indexOf(gatewayOnly, "Apps & credentials"))

	idp := filterNav(adminNav(navInputs{features: features(allFeatures()), identityProviders: true}), allowAll)
	assert.NotNil(t, find(idp, "sso-profiles"))
}

// Filtering follows the console drawer: pages by permission, groups kept
// while a page survives, Overview (no permission) always.
func TestFilterNavByPermission(t *testing.T) {
	granted := map[string]bool{"llms:read": true, "edges:read": true}
	nav := filterNav(adminNav(navInputs{features: features(allFeatures()), enterprise: true}), func(it NavItem) bool {
		return it.Permission == "" || granted[it.Permission]
	})
	assert.Equal(t, []string{"Overview", "Model management", "Portal administration"}, labels(nav))
	assert.Equal(t, []string{"Model providers"}, labels(find(nav, "llm-management").Items))
	assert.Equal(t, []string{"Edge Gateways"}, labels(find(nav, "ai-portal").Items))

	// Rate limiting is for full administrators only: no resource permission
	// shows it.
	assert.Nil(t, find(nav, "rate-limiting"))
	full := filterNav(adminNav(navInputs{features: features(allFeatures())}), func(it NavItem) bool {
		return it.Permission == "" || it.Permission == string(authz.FullAdmin)
	})
	require.NotNil(t, find(full, "rate-limiting"))
	assert.Equal(t, "/admin/rate-limiting", find(full, "rate-limiting").Path)

	// Data retention as well (TAS-108), in both editions.
	assert.Nil(t, find(nav, "retention"))
	require.NotNil(t, find(full, "retention"))
	assert.Equal(t, "/admin/retention", find(full, "retention").Path)

	// Token authentication (TAS-51): full administrators, Enterprise only.
	ent := filterNav(adminNav(navInputs{features: features(allFeatures()), enterprise: true}), func(it NavItem) bool {
		return it.Permission == "" || it.Permission == string(authz.FullAdmin)
	})
	require.NotNil(t, find(ent, "token-authentication"))
	assert.Equal(t, "/admin/token-authentication", find(ent, "token-authentication").Path)
	assert.Nil(t, find(full, "token-authentication"), "Community Edition")
	require.NotNil(t, find(ent, "sign-in-clients"))
	assert.Equal(t, "/admin/sign-in-clients", find(ent, "sign-in-clients").Path)
	assert.Nil(t, find(full, "sign-in-clients"), "Community Edition")
	require.NotNil(t, find(ent, "context-ledger"))
	assert.Nil(t, find(full, "context-ledger"), "Community Edition")
	assert.Nil(t, find(filterNav(adminNav(navInputs{features: features(allFeatures()), enterprise: true}), func(it NavItem) bool {
		return it.Permission == "llms:read"
	}), "token-authentication"))

	// A plugin section's own permission gates the whole section.
	plugins := []services.SidebarMenuItem{{ID: "p", Label: "P", RequiredPermission: "p:read", SubItems: []services.SidebarSubItem{{ID: "p1", Text: "One", Path: "/admin/p", RequiredPermission: "x:read"}}}}
	nav = filterNav(pluginNav(plugins), func(it NavItem) bool { return it.Permission == "x:read" })
	assert.Empty(t, nav)
}

// The policy status names users, so it needs their read right besides the one
// for policy packs, as its API does, and it is an Enterprise page.
func TestAdminNavPolicyStatus(t *testing.T) {
	only := func(perm string) func(NavItem) bool {
		return func(it NavItem) bool { return it.Permission == perm }
	}
	shown := func(in navInputs, allow func(NavItem) bool) bool {
		in.features = features(allFeatures())
		return find(filterNav(adminNav(in), allow), "policy-status") != nil
	}
	assert.True(t, shown(navInputs{enterprise: true, readsUsers: true}, only("policy-packs:read")))
	assert.False(t, shown(navInputs{enterprise: true}, only("policy-packs:read")), "without users:read")
	assert.False(t, shown(navInputs{enterprise: true, readsUsers: true}, only("users:read")), "without policy-packs:read")
	assert.False(t, shown(navInputs{readsUsers: true}, only("policy-packs:read")), "Community Edition")
}

// Developer costs need the analytics' read right too, and the Enterprise Edition.
func TestAdminNavDeveloperCosts(t *testing.T) {
	shown := func(in navInputs) bool {
		in.features = features(allFeatures())
		return find(adminNav(in), "developer-costs") != nil
	}
	assert.True(t, shown(navInputs{enterprise: true, readsAnalytics: true}))
	assert.False(t, shown(navInputs{enterprise: true}))
	assert.False(t, shown(navInputs{readsAnalytics: true}))
}

// The menus with every feature on are kept as a golden file in the
// frontend, where a Jest test checks each path against the console's routes.
// UPDATE_NAV_GOLDEN=1 rewrites it.
func TestNavGolden(t *testing.T) {
	golden := map[string][]NavItem{
		"admin": filterNav(adminNav(navInputs{features: features(allFeatures()), enterprise: true, identityProviders: true, isOwner: true, projectSettings: true, readsUsers: true, readsAnalytics: true}), allowAll),
		"portal": portalNav(portalNavInputs{
			features:      features(allFeatures()),
			resourceTypes: []navResourceType{{PluginID: 7, Slug: "datasets", Name: "Datasets"}},
			projects:      true,
		}),
		"chat": chatNav(chatNavInputs{
			chats:   []models.Chat{{ID: 3, Name: "Support"}},
			history: []models.ChatHistoryRecord{{ID: 9, ChatID: 3, SessionID: "s-1", Name: "Yesterday"}},
			agents:  []models.AgentConfig{{ID: 4, Name: "Helper"}},
		}),
	}
	got, err := json.MarshalIndent(golden, "", "  ")
	require.NoError(t, err)
	got = append(got, '\n')
	path := filepath.Join("..", "ui", "admin-frontend", "src", "admin", "nav.golden.json")
	if os.Getenv("UPDATE_NAV_GOLDEN") != "" {
		require.NoError(t, os.WriteFile(path, got, 0o644))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "run with UPDATE_NAV_GOLDEN=1 to create it")
	assert.Equal(t, string(want), string(got), "the navigation changed; rerun with UPDATE_NAV_GOLDEN=1 and review the diff")
}

func TestPortalNav(t *testing.T) {
	plugins := []services.SidebarMenuItem{
		{ID: "one", Label: "One page", PluginID: 2, SubItems: []services.SidebarSubItem{{ID: "o1", Text: "Home", Path: "/portal/plugins/one"}}},
		{ID: "two", Label: "Two pages", PluginID: 3, SubItems: []services.SidebarSubItem{
			{ID: "t1", Text: "List", Path: "/portal/plugins/two", RequiredPermission: "plugins:execute"},
			{ID: "t2", Text: "Mine", Path: "/portal/plugins/two/mine"},
		}},
	}
	nav := portalNav(portalNavInputs{
		features:      features(map[string]bool{"feature_portal": true}),
		resourceTypes: []navResourceType{{PluginID: 5, Slug: "my set", Name: "Sets"}},
		plugins:       plugins,
	})
	assert.Equal(t, []string{"Overview", "Apps", "Agents", "Browse", "Community", "One page", "Two pages"}, labels(nav))
	assert.Equal(t, []string{"All assets", "Model providers", "Data sources", "Tools", "Sets"}, labels(find(nav, "browse").Items),
		"routers and MCP servers only with their features")
	assert.Equal(t, "/portal/catalog/resources/5/my%20set", find(nav, "browse-resource-5-my set").Path)
	assert.Equal(t, "/portal/plugins/one", find(nav, "one").Path, "a one-page section links to its page")
	assert.Empty(t, find(nav, "one").Items)
	assert.True(t, find(nav, "t1").Exact)
	assert.Empty(t, find(nav, "t1").Permission, "portal pages are filtered by team, not admin permission")

	all := portalNav(portalNavInputs{features: features(allFeatures())})
	assert.Equal(t, []string{"All assets", "Model providers", "Data sources", "Tools", "Model routers", "Semantic routers", "MCP servers"}, labels(find(all, "browse").Items))

	// Projects (Enterprise) follows Apps when projects are enabled.
	withProjects := portalNav(portalNavInputs{features: features(map[string]bool{"feature_portal": true}), projects: true})
	assert.Equal(t, []string{"Overview", "Apps", "Agents", "Projects", "Browse", "Community"}, labels(withProjects))
	assert.Equal(t, "/portal/projects", find(withProjects, "projects").Path)
}

func TestChatNav(t *testing.T) {
	assert.Equal(t, []string{"Overview"}, labels(chatNav(chatNavInputs{})), "empty groups are left out")

	nav := chatNav(chatNavInputs{
		chats:   []models.Chat{{ID: 1, Name: "General"}},
		history: []models.ChatHistoryRecord{{ID: 8, ChatID: 1, SessionID: "a b&c", Name: "Earlier"}},
		agents:  []models.AgentConfig{{ID: 2, Name: "Zed"}, {ID: 1, Name: "Ada"}},
	})
	assert.Equal(t, []string{"Overview", "Chats", "Past Conversations", "Managed Agents"}, labels(nav))
	assert.Equal(t, "/chat/1", find(nav, "chat-1").Path)
	assert.Equal(t, "/chat/1?continue_id=a+b%26c", find(nav, "history-8").Path)
	assert.Equal(t, []string{"Earlier", "View all conversations"}, labels(find(nav, "past-conversations").Items))
	assert.Equal(t, []string{"Ada", "Zed"}, labels(find(nav, "agents").Items), "agents sorted by name")
}

func indexOf(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}
