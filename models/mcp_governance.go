package models

import "strings"

// Governance modes: who decides whether a caller reaches an MCP server.
const (
	// MCPGovernanceStudio: the proxy accepts keys Studio mints, so a Studio
	// suspension or revocation stops the caller at the gateway.
	MCPGovernanceStudio = "studio"
	// MCPGovernanceIdP: the proxy accepts tokens an identity provider issues.
	// Access is governed there; a Studio suspension does not revoke them.
	MCPGovernanceIdP = "idp"
	// MCPGovernanceExternal: the proxy authenticates callers by something
	// Studio neither issues nor governs (keyless, Tyk OAuth, mTLS, HMAC,
	// custom plugins).
	MCPGovernanceExternal = "external"
)

// MCPGovernance is how access to an MCP server is governed.
type MCPGovernance struct {
	Mode string `json:"mode"`
	// Issuers are the identity providers whose tokens the proxy accepts
	// (idp only): the validated JWT issuers, else the advertised
	// authorization servers. Empty when the definition names none.
	Issuers []string `json:"issuers,omitempty"`
}

// MCPGovernanceMode derives the governance mode of an MCP server from its
// consumer authentication. It is the single place this rule lives.
//
// auth_token and basic are studio; jwt, oauth_external and oauth21 are idp;
// mixed is studio when any enabled scheme takes a Studio key, else idp when
// any scheme takes an IdP token, else external; everything else is external.
func MCPGovernanceMode(m *MCPServer) MCPGovernance {
	if m == nil {
		return MCPGovernance{Mode: MCPGovernanceExternal}
	}
	details := m.AuthDetails()
	mode := governanceForAuth(m.AuthMode)
	if m.AuthMode == MCPAuthMixed {
		mode = MCPGovernanceExternal
		for _, s := range details.Schemes {
			switch governanceForAuth(s.Type) {
			case MCPGovernanceStudio:
				mode = MCPGovernanceStudio
			case MCPGovernanceIdP:
				mode = MCPGovernanceIdP
			}
			if mode == MCPGovernanceStudio {
				break
			}
		}
	}
	g := MCPGovernance{Mode: mode}
	if mode == MCPGovernanceIdP {
		g.Issuers = governanceIssuers(details)
	}
	return g
}

func governanceForAuth(authMode string) string {
	switch authMode {
	case MCPAuthToken, MCPAuthBasic:
		return MCPGovernanceStudio
	case MCPAuthJWT, MCPAuthOAuthExternal, MCPAuthOAuth21:
		return MCPGovernanceIdP
	default:
		return MCPGovernanceExternal
	}
}

func governanceIssuers(d MCPAuthDetails) []string {
	var src []string
	if d.TokenValidation != nil {
		src = d.TokenValidation.Issuers
	}
	if len(nonBlank(src)) == 0 && d.PRM != nil {
		src = d.PRM.AuthorizationServers
	}
	return nonBlank(src)
}

// nonBlank returns the trimmed, non-empty, distinct values in order.
func nonBlank(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}
