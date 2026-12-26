package delegation

import "github.com/TykTechnologies/midsommar/v2/pkg/authidentity"

// Kind is a kind of resource an App is granted and a user entitled to.
type Kind string

const (
	KindLLM            Kind = "llm"
	KindModelRouter    Kind = "model_router"
	KindSemanticRouter Kind = "semantic_router"
	KindDatasource     Kind = "datasource"
	KindTool           Kind = "tool"
	KindMCPServer      Kind = "mcp_server"
)

// Has reports whether the user is entitled to the resource of kind k.
func (e *Entitlements) Has(k Kind, id uint) bool {
	switch k {
	case KindLLM:
		return e.HasLLM(id)
	case KindModelRouter:
		return e.HasModelRouter(id)
	case KindSemanticRouter:
		return e.HasSemanticRouter(id)
	case KindDatasource:
		return e.HasDatasource(id)
	case KindTool:
		return e.HasTool(id)
	case KindMCPServer:
		return e.HasMCPServer(id)
	}
	return false
}

// Resource is a resource an App is granted.
type Resource struct {
	Kind Kind   `json:"kind"`
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

// Why a resource is not effective.
const (
	// ReasonNotEntitled: the App holds the resource, the user does not.
	ReasonNotEntitled = "user_not_entitled"
	// ReasonAgentSuspended: the agent is not served, so every call is
	// refused.
	ReasonAgentSuspended = authidentity.ErrAgentSuspended
	// ReasonNotProvisioned: no edge resolves the user from a token.
	ReasonNotProvisioned = authidentity.ErrSubjectNotProvisioned
)

// Permission is what an agent acting for the user may do with a resource
// its App is granted: Effective when the user is entitled to it too, unless
// every call is refused (Refuse).
// Reached directly; a router the App and the user both hold reaches its
// LLMs, and an LLM both may reach its failover rungs, at the gateway.
type Permission struct {
	Resource
	Entitled  bool   `json:"entitled"`
	Effective bool   `json:"effective"`
	Reason    string `json:"reason,omitempty"`
}

// Preview is the effective permissions of an agent acting for the user
// whose entitlements are e, over the resources its App is granted, in
// their order. A nil e entitles to nothing.
func Preview(granted []Resource, e *Entitlements) []Permission {
	out := make([]Permission, 0, len(granted))
	for _, r := range granted {
		p := Permission{Resource: r, Entitled: e.Has(r.Kind, r.ID)}
		p.Effective = p.Entitled
		if !p.Effective {
			p.Reason = ReasonNotEntitled
		}
		out = append(out, p)
	}
	return out
}

// Refuse marks as not effective, for reason, the permissions the gateway
// refuses whatever the user is entitled to. An agent that is not served
// reaches nothing. A user no edge resolves is refused by the gateway only:
// it does not serve MCP servers.
func Refuse(perms []Permission, reason string) {
	for i := range perms {
		if reason == ReasonNotProvisioned && perms[i].Kind == KindMCPServer {
			continue
		}
		perms[i].Effective, perms[i].Reason = false, reason
	}
}
