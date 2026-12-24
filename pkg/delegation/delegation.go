// Package delegation is the delegation policy of the identity contract
// (section 5, TAS-84 znqr.25): what an agent acting for a user may reach.
//
// Effective access is the App's grants intersected with the user's
// entitlements. An Agent is an App of kind agent, so for an agent token
// the App is the Agent; for a user's own token (R12) it is the user's
// project member App. A user's entitlements are what the user's groups
// reach through their catalogues: LLMs and routers (catalogues), data
// sources (data catalogues), tools and MCP servers (tool catalogues).
// Without group filtering (Community Edition) a user is entitled to
// everything, and the intersection narrows nothing.
//
// The gateway (proxy) enforces it and the Studio preview
// (GET /api/v1/apps/{id}/effective-permissions) shows it; both read
// Entitlements through the methods here, so they cannot drift.
package delegation

import (
	"encoding/json"
	"sort"
)

// Entitlements is what a user's groups entitle the user to.
//
// The zero value entitles to nothing: a user whose entitlements are
// missing or do not decode is refused, never let through. Unrestricted
// is set only where group filtering is off.
type Entitlements struct {
	// Unrestricted: no group filtering, the user is entitled to everything.
	Unrestricted    bool   `json:"unrestricted,omitempty"`
	LLMs            []uint `json:"llms,omitempty"`
	Datasources     []uint `json:"datasources,omitempty"`
	Tools           []uint `json:"tools,omitempty"`
	ModelRouters    []uint `json:"model_routers,omitempty"`
	SemanticRouters []uint `json:"semantic_routers,omitempty"`
	// MCPServers are shown by the preview; the gateway does not serve
	// MCP servers (a Tyk MCP proxy enforces its own keys).
	MCPServers []uint `json:"mcp_servers,omitempty"`
}

// Unrestricted entitles to everything (no group filtering).
func Unrestricted() *Entitlements { return &Entitlements{Unrestricted: true} }

// Normalize sorts and dedupes every list, so equal entitlements compare
// and hash the same, and the lookups can search.
func (e *Entitlements) Normalize() *Entitlements {
	if e == nil {
		return nil
	}
	for _, l := range []*[]uint{&e.LLMs, &e.Datasources, &e.Tools, &e.ModelRouters, &e.SemanticRouters, &e.MCPServers} {
		*l = sortedSet(*l)
	}
	return e
}

// UnmarshalJSON decodes normalized entitlements: the lookups search
// sorted lists, so decoded ones must be.
func (e *Entitlements) UnmarshalJSON(b []byte) error {
	type plain Entitlements
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*e = Entitlements(p)
	e.Normalize()
	return nil
}

func sortedSet(ids []uint) []uint {
	if len(ids) == 0 {
		return nil
	}
	out := append([]uint(nil), ids...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	n := 0
	for i, id := range out {
		if i > 0 && id == out[n-1] {
			continue
		}
		out[n] = id
		n++
	}
	return out[:n]
}

func has(ids []uint, id uint) bool {
	i := sort.Search(len(ids), func(i int) bool { return ids[i] >= id })
	return i < len(ids) && ids[i] == id
}

// The lookups expect normalized lists (Normalize). A nil Entitlements
// entitles to nothing.

// HasLLM reports whether the user is entitled to the LLM directly.
func (e *Entitlements) HasLLM(id uint) bool {
	return e != nil && (e.Unrestricted || has(e.LLMs, id))
}

// HasDatasource reports whether the user is entitled to the data source.
func (e *Entitlements) HasDatasource(id uint) bool {
	return e != nil && (e.Unrestricted || has(e.Datasources, id))
}

// HasTool reports whether the user is entitled to the tool.
func (e *Entitlements) HasTool(id uint) bool {
	return e != nil && (e.Unrestricted || has(e.Tools, id))
}

// HasModelRouter reports whether the user is entitled to the Model Router.
func (e *Entitlements) HasModelRouter(id uint) bool {
	return e != nil && (e.Unrestricted || has(e.ModelRouters, id))
}

// HasSemanticRouter reports whether the user is entitled to the Semantic
// Router.
func (e *Entitlements) HasSemanticRouter(id uint) bool {
	return e != nil && (e.Unrestricted || has(e.SemanticRouters, id))
}

// HasMCPServer reports whether the user is entitled to the MCP server.
func (e *Entitlements) HasMCPServer(id uint) bool {
	return e != nil && (e.Unrestricted || has(e.MCPServers, id))
}
