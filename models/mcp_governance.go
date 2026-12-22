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
	// MCPGovernanceExternal: at least one way in is controlled neither by
	// Studio nor by an identity provider (keyless, Tyk OAuth, mTLS, HMAC,
	// custom plugins, a key Studio does not issue).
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
// Each scheme the proxy accepts is a way in, and a caller needs only one, so
// the server is as weakly governed as its weakest scheme (governanceForAuth):
// external if any scheme is, else idp if any is, else studio. It fails
// closed: an unknown scheme, or none at all, is external.
//
// The schemes are AuthDetails.Schemes (each enabled one) when it lists any,
// whatever AuthMode says; otherwise AuthMode is the one scheme.
func MCPGovernanceMode(m *MCPServer) MCPGovernance {
	if m == nil {
		return MCPGovernance{Mode: MCPGovernanceExternal}
	}
	details := m.AuthDetails()
	schemes := details.Schemes
	if len(schemes) == 0 {
		schemes = []MCPAuthScheme{{Type: m.AuthMode}}
	}
	gov := MCPGovernance{Mode: MCPGovernanceStudio}
	for _, s := range schemes {
		switch governanceForAuth(s.Type, m.Brokerable) {
		case MCPGovernanceStudio:
		case MCPGovernanceIdP:
			gov.Mode = MCPGovernanceIdP
		default:
			return MCPGovernance{Mode: MCPGovernanceExternal}
		}
	}
	if gov.Mode == MCPGovernanceIdP {
		gov.Issuers = governanceIssuers(details)
	}
	return gov
}

// governanceForAuth classifies one auth scheme:
//   - a key (auth_token, basic) is studio only when AI Studio issues it and
//     so can switch it off: MCPServer.Brokerable (a broker connection,
//     active on the Dashboard, a key scheme, an access policy pinned). On a
//     catalogue connection, or a gateway Studio does not mint on, it is
//     external.
//   - an identity provider's token (jwt, oauth_external, oauth21) is idp.
//   - anything else, unknown included, is external.
func governanceForAuth(scheme string, brokerable bool) string {
	switch scheme {
	case MCPAuthToken, MCPAuthBasic:
		if brokerable {
			return MCPGovernanceStudio
		}
		return MCPGovernanceExternal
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
