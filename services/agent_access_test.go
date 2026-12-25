package services

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Where an agent is suspended: in Studio as soon as a suspension there
// stops anything the agent reaches, and at the identity provider only when
// that alone governs all of it.
func TestAgentAccess_SuspendIn(t *testing.T) {
	jwt := []models.MCPAuthScheme{{Name: "jwt", Type: models.MCPAuthJWT}}
	key := []models.MCPAuthScheme{{Name: "key", Type: models.MCPAuthToken}}
	server := func(name string, brokerable bool, schemes ...models.MCPAuthScheme) *models.MCPServer {
		s := &models.MCPServer{Name: name, Slug: name, DashboardState: models.MCPDashboardActive, Brokerable: brokerable, AuthMode: schemes[0].Type}
		if len(schemes) > 1 {
			s.AuthMode = models.MCPAuthMixed
		}
		s.SetAuthDetails(models.MCPAuthDetails{Schemes: schemes, TokenValidation: &models.MCPTokenValidation{Issuers: []string{"https://idp.example"}}})
		return s
	}
	idp := func() *models.MCPServer { return server("idp", false, jwt...) }
	for name, tc := range map[string]struct {
		hold func(*models.App)
		want string
	}{
		"nothing":                       {func(*models.App) {}, AgentSuspendInStudio},
		"only the provider's":           {func(a *models.App) { a.MCPServers = []models.MCPServer{*idp()} }, AgentSuspendInIdP},
		"provider's tokens and our key": {func(a *models.App) { a.MCPServers = []models.MCPServer{*server("both", true, append(jwt, key...)...)} }, AgentSuspendInStudio},
		"another server is ours":        {func(a *models.App) { a.MCPServers = []models.MCPServer{*idp(), *server("ours", true, key...)} }, AgentSuspendInStudio},
		"another is governed elsewhere": {func(a *models.App) { a.MCPServers = []models.MCPServer{*idp(), *server("theirs", false, key...)} }, AgentSuspendInStudio},
		"an LLM": {func(a *models.App) {
			a.MCPServers, a.LLMs = []models.MCPServer{*idp()}, []models.LLM{{Name: "LLM", Active: true}}
		}, AgentSuspendInStudio},
		"an LLM that is off": {func(a *models.App) {
			a.MCPServers, a.LLMs = []models.MCPServer{*idp()}, []models.LLM{{Name: "LLM"}}
		}, AgentSuspendInIdP},
		"an LLM no gateway serves with the agent": {func(a *models.App) {
			a.Namespace = "eu"
			a.MCPServers, a.LLMs = []models.MCPServer{*idp()}, []models.LLM{{Name: "LLM", Active: true, Namespace: "us"}}
		}, AgentSuspendInIdP},
		"a semantic router whose embedder is gone": {func(a *models.App) {
			gone := uint(4711)
			a.MCPServers = []models.MCPServer{*idp()}
			a.SemanticRouters = []models.SemanticRouter{{Name: "Router", Slug: "router", Active: true, EmbedderID: &gone}}
		}, AgentSuspendInIdP},
		"a datasource that is off": {func(a *models.App) {
			a.MCPServers, a.Datasources = []models.MCPServer{*idp()}, []models.Datasource{{Name: "Docs"}}
		}, AgentSuspendInIdP},
		"a tool": {func(a *models.App) {
			a.MCPServers, a.Tools = []models.MCPServer{*idp()}, []models.Tool{{Name: "Tool", Active: true}}
		}, AgentSuspendInStudio},
		"a tool for chat only": {func(a *models.App) {
			a.MCPServers, a.Tools = []models.MCPServer{*idp()}, []models.Tool{{Name: "Tool", Active: true, RESTAccessDisabled: true, MCPAccessDisabled: true}}
		}, AgentSuspendInIdP},
		"a datasource": {func(a *models.App) {
			a.MCPServers, a.Datasources = []models.MCPServer{*idp()}, []models.Datasource{{Name: "Docs", Active: true}}
		}, AgentSuspendInStudio},
	} {
		t.Run(name, func(t *testing.T) {
			db := setupTestDB(t)
			app := &models.App{Name: "agent", Kind: models.AppKindAgent, AgentStatus: models.AgentStatusActive}
			tc.hold(app)
			require.NoError(t, db.Create(app).Error)
			got, err := AgentAccessOf(db, app.ID)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got.SuspendIn)
			for _, m := range got.MCPServers {
				if m.Name == "idp" {
					assert.Equal(t, models.MCPGovernance{Mode: models.MCPGovernanceIdP, Issuers: []string{"https://idp.example"}}, m.Governance)
				}
			}
		})
	}
	t.Run("a plugin resource", func(t *testing.T) {
		db := setupTestDB(t)
		app := &models.App{Name: "agent", Kind: models.AppKindAgent, MCPServers: []models.MCPServer{*idp()}}
		require.NoError(t, db.Create(app).Error)
		// One no App credential opens gives the agent nothing.
		informational := &models.PluginResourceType{PluginID: 1, Slug: "docs", Name: "Docs"}
		opened := &models.PluginResourceType{PluginID: 1, Slug: "boxes", Name: "Boxes", AccessGrantedViaApp: true}
		for _, tc := range []struct {
			typ  *models.PluginResourceType
			want string
		}{{informational, AgentSuspendInIdP}, {opened, AgentSuspendInStudio}} {
			require.NoError(t, db.Create(tc.typ).Error)
			require.NoError(t, db.Create(&models.AppPluginResource{AppID: app.ID, PluginResourceTypeID: tc.typ.ID, InstanceID: "x"}).Error)
			got, err := AgentAccessOf(db, app.ID)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got.SuspendIn, tc.typ.Slug)
		}
	})
	t.Run("a tool for chat only is not reached", func(t *testing.T) {
		db := setupTestDB(t)
		app := &models.App{Name: "agent", Kind: models.AppKindAgent, Tools: []models.Tool{
			{Name: "Chat only", Slug: "chat-only", Active: true, RESTAccessDisabled: true, MCPAccessDisabled: true},
			{Name: "MCP only", Slug: "mcp-only", Active: true, RESTAccessDisabled: true, AvailableOperations: "getThing, listThings,getThing "},
		}}
		require.NoError(t, db.Create(app).Error)
		got, err := AgentAccessOf(db, app.ID)
		require.NoError(t, err)
		require.Len(t, got.Tools, 1)
		assert.Equal(t, "MCP only", got.Tools[0].Name)
		assert.True(t, got.Tools[0].MCPAccessEnabled)
		assert.False(t, got.Tools[0].RESTAccessEnabled)
		assert.Equal(t, []string{"getThing", "listThings"}, got.Tools[0].Operations)
	})
	t.Run("a server gone from Tyk is not reached", func(t *testing.T) {
		db := setupTestDB(t)
		gone := idp()
		gone.DashboardState = models.MCPDashboardMissing
		app := &models.App{Name: "agent", Kind: models.AppKindAgent, MCPServers: []models.MCPServer{*gone}}
		require.NoError(t, db.Create(app).Error)
		got, err := AgentAccessOf(db, app.ID)
		require.NoError(t, err)
		assert.Empty(t, got.MCPServers)
		assert.Equal(t, AgentSuspendInStudio, got.SuspendIn, "no provider to name")

		// Next to one it reaches, whose provider the list names; a server
		// Studio governs counts while it is there.
		require.NoError(t, db.Model(app).Association("MCPServers").Append(server("here", false, jwt...)))
		got, err = AgentAccessOf(db, app.ID)
		require.NoError(t, err)
		require.Len(t, got.MCPServers, 1)
		assert.Equal(t, AgentSuspendInIdP, got.SuspendIn)
		ours := server("ours", true, key...)
		ours.DashboardState = models.MCPDashboardMissing
		require.NoError(t, db.Model(app).Association("MCPServers").Append(ours))
		got, err = AgentAccessOf(db, app.ID)
		require.NoError(t, err)
		require.Len(t, got.MCPServers, 1)
		assert.Equal(t, AgentSuspendInIdP, got.SuspendIn)
		require.NoError(t, db.Model(&models.MCPServer{}).Where("slug = ?", "ours").Update("dashboard_state", models.MCPDashboardActive).Error)
		got, err = AgentAccessOf(db, app.ID)
		require.NoError(t, err)
		require.Len(t, got.MCPServers, 2)
		assert.Equal(t, AgentSuspendInStudio, got.SuspendIn)
	})
}

// An LLM's default model is named when a gateway accepts it: when there is
// no list of allowed models, or one that matches it.
func TestAgentAccess_LLMModels(t *testing.T) {
	for name, tc := range map[string]struct {
		allowed []string
		want    []string
		def     string
		anyM    bool
	}{
		"no list":          {nil, []string{}, "large-1", true},
		"matches the list": {[]string{"^large-", "small"}, []string{"^large-", "small"}, "large-1", false},
		"not in the list":  {[]string{"small"}, []string{"small"}, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			db := setupTestDB(t)
			app := &models.App{Name: "agent", Kind: models.AppKindAgent, LLMs: []models.LLM{
				{Name: "LLM", Active: true, AllowedModels: tc.allowed, DefaultModel: "large-1"}}}
			require.NoError(t, db.Create(app).Error)
			got, err := AgentAccessOf(db, app.ID)
			require.NoError(t, err)
			require.Len(t, got.Models, 1)
			assert.Equal(t, tc.want, got.Models[0].Models)
			assert.Equal(t, tc.def, got.Models[0].DefaultModel)
			assert.Equal(t, tc.anyM, got.Models[0].AnyModel)
		})
	}
}
