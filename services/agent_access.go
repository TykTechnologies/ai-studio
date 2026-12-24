package services

import (
	"cmp"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/modelmatch"
	sr "github.com/TykTechnologies/midsommar/v2/pkg/semanticrouting"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// What an agent can reach (TAS-132, znqr.71), as the gateways decide it: the
// resources its App holds (for a project's agent member, the project's
// assets the App was given), without those no gateway serves to it. A
// gateway serves active objects only, and those of its namespace and the
// global ones.
//
// It is what the agent's App is entitled to. A call can still be refused for
// what it carries: its identity or assurance, the user the agent acts for,
// the budget, a rate limit or a guardrail.

// Where an agent is suspended (AgentAccess.SuspendIn).
const (
	AgentSuspendInStudio = "studio"
	AgentSuspendInIdP    = "idp"
	// AgentSuspendInUnknown: what the agent reaches could not be read, so
	// nobody can tell whether a suspension in Studio would stop it.
	AgentSuspendInUnknown = "unknown"
)

// Kinds of AgentModelRoute.
const (
	AgentRouteLLM            = "llm"
	AgentRouteModelRouter    = "model_router"
	AgentRouteSemanticRouter = "semantic_router"
)

// AgentModelRoute is an LLM or a router the agent calls models through.
type AgentModelRoute struct {
	Kind string `json:"kind"` // llm, model_router or semantic_router
	ID   uint   `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
	// Models are the model names the route lists: an LLM's allowed models
	// (patterns included), or what a router advertises.
	Models []string `json:"models"`
	// DefaultModel is an LLM's default model, when its allowed models let
	// the gateways accept it.
	DefaultModel string `json:"default_model,omitempty"`
	// AnyModel is true for an LLM without a list of allowed models.
	AnyModel bool `json:"any_model"`
}

// AgentTool is a tool the agent can call, and how.
type AgentTool struct {
	ID                uint     `json:"id"`
	Name              string   `json:"name"`
	Slug              string   `json:"slug"`
	RESTAccessEnabled bool     `json:"rest_access_enabled"`
	MCPAccessEnabled  bool     `json:"mcp_access_enabled"`
	Operations        []string `json:"operations"`
}

// AgentDatasource is a datasource the agent can query.
type AgentDatasource struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

// AgentMCPServer is an MCP server behind a Tyk Gateway that the agent can
// reach, and who governs access to it.
type AgentMCPServer struct {
	ID         uint                 `json:"id"`
	Name       string               `json:"name"`
	Slug       string               `json:"slug"`
	Governance models.MCPGovernance `json:"governance"`
}

// AgentAccess is what an agent can reach.
type AgentAccess struct {
	Models      []AgentModelRoute `json:"models"`
	Tools       []AgentTool       `json:"tools"`
	Datasources []AgentDatasource `json:"datasources"`
	MCPServers  []AgentMCPServer  `json:"mcp_servers"`
	// SuspendIn says where the agent is suspended: studio, or idp when a
	// suspension in Studio would stop nothing it reaches.
	SuspendIn string `json:"-"`
}

// AgentAccessOf returns what the App can reach.
func AgentAccessOf(db *gorm.DB, appID uint) (*AgentAccess, error) {
	var app models.App
	if err := db.Preload("LLMs").Preload("ModelRouters.Pools.Vendors.Mappings").Preload("SemanticRouters.Embedder.LLM").
		Preload("Tools").Preload("Datasources").Preload("MCPServers").First(&app, appID).Error; err != nil {
		return nil, err
	}
	// Only the types an App's credential gives access to: the gateways are
	// sent no others.
	var pluginResources int64
	if err := db.Model(&models.AppPluginResource{}).Where("app_id = ? AND plugin_resource_type_id IN (?)", appID,
		db.Model(&models.PluginResourceType{}).Select("id").Where("access_granted_via_app = ?", true)).
		Count(&pluginResources).Error; err != nil {
		return nil, err
	}
	// A gateway in some namespace holds both the App and the object, by the
	// rule of the configuration snapshots.
	served := func(active bool, namespace string) bool {
		return active && models.ServedTogether(app.Namespace, namespace)
	}
	out := &AgentAccess{Models: []AgentModelRoute{}, Tools: []AgentTool{}, Datasources: []AgentDatasource{}, MCPServers: []AgentMCPServer{}}
	for _, l := range app.LLMs {
		if !served(l.Active, l.Namespace) {
			continue
		}
		route := AgentModelRoute{Kind: AgentRouteLLM, ID: l.ID, Name: l.Name, Slug: models.LLMRouteSlug(l.Name),
			Models: distinct(l.AllowedModels), AnyModel: len(l.AllowedModels) == 0}
		if modelmatch.Allowed(l.AllowedModels, l.DefaultModel) { // the gateways refuse it otherwise
			route.DefaultModel = strings.TrimSpace(l.DefaultModel)
		}
		out.Models = append(out.Models, route)
	}
	for i := range app.ModelRouters {
		if r := &app.ModelRouters[i]; served(r.Active, r.Namespace) {
			out.Models = append(out.Models, AgentModelRoute{Kind: AgentRouteModelRouter, ID: r.ID, Name: r.Name, Slug: r.Slug, Models: distinct(r.AdvertisedModels())})
		}
	}
	for i := range app.SemanticRouters {
		if r := &app.SemanticRouters[i]; served(r.Active, r.Namespace) && embedderServes(r) {
			names := sr.ModelsFor(r.Slug, r.Config())
			for j := range names {
				names[j] = strings.TrimPrefix(names[j], r.Slug+"/")
			}
			out.Models = append(out.Models, AgentModelRoute{Kind: AgentRouteSemanticRouter, ID: r.ID, Name: r.Name, Slug: r.Slug, Models: distinct(names)})
		}
	}
	for i := range app.Tools {
		t := &app.Tools[i]
		if !served(t.Active, t.Namespace) || !t.AppGrantable() {
			continue
		}
		out.Tools = append(out.Tools, AgentTool{ID: t.ID, Name: t.Name, Slug: t.Slug,
			RESTAccessEnabled: t.RESTAccessEnabled(), MCPAccessEnabled: t.MCPAccessEnabled(), Operations: distinct(t.GetOperations())})
	}
	for _, d := range app.Datasources {
		if served(d.Active, d.Namespace) {
			out.Datasources = append(out.Datasources, AgentDatasource{ID: d.ID, Name: d.Name})
		}
	}
	// MCP servers are served by Tyk Gateways, which have no Studio
	// namespace: one that is not live there is not reached. Taking one out
	// of the catalogue (IsActive) does not change the keys that reach it.
	for i := range app.MCPServers {
		m := &app.MCPServers[i]
		if m.DashboardState != models.MCPDashboardActive {
			continue
		}
		out.MCPServers = append(out.MCPServers, AgentMCPServer{ID: m.ID, Name: m.Name, Slug: m.Slug, Governance: models.MCPGovernanceMode(m)})
	}
	slices.SortFunc(out.Models, func(a, b AgentModelRoute) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) })
	slices.SortFunc(out.Tools, func(a, b AgentTool) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) })
	slices.SortFunc(out.Datasources, func(a, b AgentDatasource) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) })
	slices.SortFunc(out.MCPServers, func(a, b AgentMCPServer) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) })

	// Everything the App holds counts for studio, served at the moment or
	// not: a suspension also keeps it off what comes back. A chat-only tool
	// and a plugin resource no App credential opens give the App nothing, so
	// they don't count. For idp the agent
	// has to reach a server now, whose provider the list names. A server that takes an
	// identity provider's tokens as well as keys Studio issues (Brokerable)
	// counts too: a suspension switches the agent's key off.
	out.SuspendIn = AgentSuspendInStudio
	held := len(app.LLMs) + len(app.ModelRouters) + len(app.SemanticRouters) + len(app.Datasources) + int(pluginResources)
	for i := range app.Tools {
		if app.Tools[i].AppGrantable() {
			held++
		}
	}
	if held == 0 && len(out.MCPServers) > 0 && !slices.ContainsFunc(app.MCPServers, func(m models.MCPServer) bool {
		return m.Brokerable || models.MCPGovernanceMode(&m).Mode != models.MCPGovernanceIdP
	}) {
		out.SuspendIn = AgentSuspendInIdP
	}
	return out, nil
}

// embedderServes reports whether the configuration snapshots carry the
// router as far as its embedder goes: one that is gone, whose LLM is gone or
// whose LLM is in another namespace keeps the router off the gateways.
// r.Embedder.LLM must be preloaded.
func embedderServes(r *models.SemanticRouter) bool {
	if r.EmbedderID == nil {
		return true
	}
	e := r.Embedder
	return e != nil && (!e.IsLinked() || e.LLM != nil) && e.UsableInNamespace(r.Namespace) == nil
}

// distinct returns the non-empty values once each, trimmed, in order.
func distinct(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, v := range in {
		if v = strings.TrimSpace(v); v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
