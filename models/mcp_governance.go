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
// It fails closed: studio only when AI Studio issues the key the proxy
// takes and so can switch it off, which is MCPServer.Brokerable (a broker
// connection, active on the Dashboard, a key scheme, an access policy
// pinned). A catalogue connection, a proxy found on a gateway Studio does
// not mint on, or any other non-brokerable server is never studio.
//
//   - idp: the proxy takes an identity provider's token (jwt,
//     oauth_external, oauth21), alone or as one scheme of a mixed proxy:
//     suspending in Studio does not stop that path, so a mixed proxy with
//     a key and an IdP scheme is idp too.
//   - studio: a brokerable server whose every scheme is a key scheme
//     (auth_token, basic). A mixed proxy that also takes mTLS, HMAC, Tyk
//     OAuth, a custom plugin, no credential or an unknown scheme is not:
//     that path does not stop with the key.
//   - external: everything else.
func MCPGovernanceMode(m *MCPServer) MCPGovernance {
	if m == nil {
		return MCPGovernance{Mode: MCPGovernanceExternal}
	}
	details := m.AuthDetails()
	// The schemes the proxy accepts: each enabled one for a mixed proxy.
	kinds := []string{governanceForAuth(m.AuthMode)}
	if m.AuthMode == MCPAuthMixed {
		kinds = nil
		for _, s := range details.Schemes {
			kinds = append(kinds, governanceForAuth(s.Type))
		}
	}
	allKeys := len(kinds) > 0
	for _, k := range kinds {
		if k == MCPGovernanceIdP {
			return MCPGovernance{Mode: MCPGovernanceIdP, Issuers: governanceIssuers(details)}
		}
		if k != MCPGovernanceStudio {
			allKeys = false
		}
	}
	if allKeys && m.Brokerable {
		return MCPGovernance{Mode: MCPGovernanceStudio}
	}
	return MCPGovernance{Mode: MCPGovernanceExternal}
}

// governanceForAuth classifies one auth scheme: a key Studio could issue
// (studio, subject to Brokerable), an IdP token (idp), or other (external).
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
