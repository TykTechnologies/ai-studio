package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMCPGovernanceMode(t *testing.T) {
	scheme := func(types ...string) []MCPAuthScheme {
		out := make([]MCPAuthScheme, 0, len(types))
		for i, typ := range types {
			out = append(out, MCPAuthScheme{Name: string(rune('a' + i)), Type: typ})
		}
		return out
	}
	cases := []struct {
		name       string
		mode       string
		brokerable bool
		details    MCPAuthDetails
		want       MCPGovernance
	}{
		{"auth token, brokerable", MCPAuthToken, true, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceStudio}},
		{"basic, brokerable", MCPAuthBasic, true, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceStudio}},
		// .280: Studio cuts a key off only where it mints it. A catalogue
		// connection (keys minted by the platform team), a proxy found on a
		// gateway Studio does not mint on, or no access policy pinned yet:
		// all are not brokerable, and read as outside Studio.
		{"auth token on a catalogue connection", MCPAuthToken, false, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"basic found on a gateway", MCPAuthBasic, false, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"auth token with no policy pinned", MCPAuthToken, false, MCPAuthDetails{HeaderName: "Authorization"}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"jwt without issuers", MCPAuthJWT, false, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceIdP}},
		{"oauth external", MCPAuthOAuthExternal, false, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceIdP}},
		{"oauth21 with validated issuers", MCPAuthOAuth21, false, MCPAuthDetails{
			TokenValidation: &MCPTokenValidation{Issuers: []string{" https://idp.example ", "", "https://idp.example", "https://b.example"}},
			PRM:             &MCPProtectedResourceMetadata{AuthorizationServers: []string{"https://prm.example"}},
		}, MCPGovernance{Mode: MCPGovernanceIdP, Issuers: []string{"https://idp.example", "https://b.example"}}},
		{"oauth21 falls back to the advertised servers", MCPAuthOAuth21, false, MCPAuthDetails{
			TokenValidation: &MCPTokenValidation{Issuers: []string{" "}},
			PRM:             &MCPProtectedResourceMetadata{AuthorizationServers: []string{"https://prm.example"}},
		}, MCPGovernance{Mode: MCPGovernanceIdP, Issuers: []string{"https://prm.example"}}},
		{"keyless", MCPAuthKeyless, false, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"keyless marked brokerable", MCPAuthKeyless, true, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"tyk oauth", MCPAuthOAuthTyk, false, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"mtls", MCPAuthMTLS, false, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"hmac", MCPAuthHMAC, false, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"custom", MCPAuthCustom, false, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"unknown", "something-new", true, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"empty", "", false, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceExternal}},
		// Mixed: an IdP scheme always reads idp (suspension does not stop
		// that path); otherwise a key scheme is studio only when brokerable.
		{"mixed key and idp, brokerable", MCPAuthMixed, true, MCPAuthDetails{
			Schemes: scheme(MCPAuthToken, MCPAuthJWT),
			PRM:     &MCPProtectedResourceMetadata{AuthorizationServers: []string{"https://prm.example"}},
		}, MCPGovernance{Mode: MCPGovernanceIdP, Issuers: []string{"https://prm.example"}}},
		{"mixed idp before key, brokerable", MCPAuthMixed, true, MCPAuthDetails{Schemes: scheme(MCPAuthOAuth21, MCPAuthBasic)}, MCPGovernance{Mode: MCPGovernanceIdP}},
		// Visor #1708: a key next to any non-key scheme reads external, as
		// that path does not stop with the key.
		{"mixed keys only, brokerable", MCPAuthMixed, true, MCPAuthDetails{Schemes: scheme(MCPAuthBasic, MCPAuthToken)}, MCPGovernance{Mode: MCPGovernanceStudio}},
		{"mixed keys only, not brokerable", MCPAuthMixed, false, MCPAuthDetails{Schemes: scheme(MCPAuthBasic, MCPAuthToken)}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"mixed key and mtls, brokerable", MCPAuthMixed, true, MCPAuthDetails{Schemes: scheme(MCPAuthMTLS, MCPAuthBasic)}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"mixed key and hmac, brokerable", MCPAuthMixed, true, MCPAuthDetails{Schemes: scheme(MCPAuthToken, MCPAuthHMAC)}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"mixed key and tyk oauth, brokerable", MCPAuthMixed, true, MCPAuthDetails{Schemes: scheme(MCPAuthToken, MCPAuthOAuthTyk)}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"mixed key and custom, brokerable", MCPAuthMixed, true, MCPAuthDetails{Schemes: scheme(MCPAuthToken, MCPAuthCustom)}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"mixed key and keyless, brokerable", MCPAuthMixed, true, MCPAuthDetails{Schemes: scheme(MCPAuthKeyless, MCPAuthToken)}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"mixed key and an unknown scheme, brokerable", MCPAuthMixed, true, MCPAuthDetails{Schemes: scheme(MCPAuthToken, "something-new")}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"mixed key and mtls, not brokerable", MCPAuthMixed, false, MCPAuthDetails{Schemes: scheme(MCPAuthMTLS, MCPAuthToken)}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"mixed key and idp, not brokerable", MCPAuthMixed, false, MCPAuthDetails{
			Schemes:         scheme(MCPAuthToken, MCPAuthOAuth21),
			TokenValidation: &MCPTokenValidation{Issuers: []string{"https://idp.example"}},
		}, MCPGovernance{Mode: MCPGovernanceIdP, Issuers: []string{"https://idp.example"}}},
		{"mixed idp and external schemes", MCPAuthMixed, false, MCPAuthDetails{
			Schemes:         scheme(MCPAuthHMAC, MCPAuthOAuth21, MCPAuthMTLS),
			TokenValidation: &MCPTokenValidation{Issuers: []string{"https://idp.example"}},
		}, MCPGovernance{Mode: MCPGovernanceIdP, Issuers: []string{"https://idp.example"}}},
		{"mixed external schemes only", MCPAuthMixed, true, MCPAuthDetails{Schemes: scheme(MCPAuthHMAC, MCPAuthMTLS)}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"mixed with no schemes", MCPAuthMixed, true, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"issuers only for idp", MCPAuthToken, true, MCPAuthDetails{
			TokenValidation: &MCPTokenValidation{Issuers: []string{"https://idp.example"}},
		}, MCPGovernance{Mode: MCPGovernanceStudio}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := &MCPServer{AuthMode: tc.mode, Brokerable: tc.brokerable}
			srv.SetAuthDetails(tc.details)
			assert.Equal(t, tc.want, MCPGovernanceMode(srv))
		})
	}
	assert.Equal(t, MCPGovernance{Mode: MCPGovernanceExternal}, MCPGovernanceMode(nil))
}

// The administrator response carries the derived mode.
func TestMCPServerResponse_Governance(t *testing.T) {
	srv := &MCPServer{AuthMode: MCPAuthOAuth21}
	srv.SetAuthDetails(MCPAuthDetails{TokenValidation: &MCPTokenValidation{Issuers: []string{"https://idp.example"}}})
	assert.Equal(t, MCPGovernance{Mode: MCPGovernanceIdP, Issuers: []string{"https://idp.example"}}, srv.ToResponse(false).Governance)
}
