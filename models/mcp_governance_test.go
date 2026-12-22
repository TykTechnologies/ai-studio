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
		name    string
		mode    string
		details MCPAuthDetails
		want    MCPGovernance
	}{
		{"auth token", MCPAuthToken, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceStudio}},
		{"basic", MCPAuthBasic, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceStudio}},
		{"jwt without issuers", MCPAuthJWT, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceIdP}},
		{"oauth external", MCPAuthOAuthExternal, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceIdP}},
		{"oauth21 with validated issuers", MCPAuthOAuth21, MCPAuthDetails{
			TokenValidation: &MCPTokenValidation{Issuers: []string{" https://idp.example ", "", "https://idp.example", "https://b.example"}},
			PRM:             &MCPProtectedResourceMetadata{AuthorizationServers: []string{"https://prm.example"}},
		}, MCPGovernance{Mode: MCPGovernanceIdP, Issuers: []string{"https://idp.example", "https://b.example"}}},
		{"oauth21 falls back to the advertised servers", MCPAuthOAuth21, MCPAuthDetails{
			TokenValidation: &MCPTokenValidation{Issuers: []string{" "}},
			PRM:             &MCPProtectedResourceMetadata{AuthorizationServers: []string{"https://prm.example"}},
		}, MCPGovernance{Mode: MCPGovernanceIdP, Issuers: []string{"https://prm.example"}}},
		{"keyless", MCPAuthKeyless, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"tyk oauth", MCPAuthOAuthTyk, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"mtls", MCPAuthMTLS, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"hmac", MCPAuthHMAC, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"custom", MCPAuthCustom, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"unknown", "something-new", MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"empty", "", MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"mixed with a key scheme after an idp one", MCPAuthMixed, MCPAuthDetails{
			Schemes: scheme(MCPAuthJWT, MCPAuthToken),
			PRM:     &MCPProtectedResourceMetadata{AuthorizationServers: []string{"https://prm.example"}},
		}, MCPGovernance{Mode: MCPGovernanceStudio}},
		{"mixed with a key scheme before an idp one", MCPAuthMixed, MCPAuthDetails{Schemes: scheme(MCPAuthToken, MCPAuthOAuth21)}, MCPGovernance{Mode: MCPGovernanceStudio}},
		{"mixed with basic and mtls", MCPAuthMixed, MCPAuthDetails{Schemes: scheme(MCPAuthMTLS, MCPAuthBasic)}, MCPGovernance{Mode: MCPGovernanceStudio}},
		{"mixed with idp and external schemes", MCPAuthMixed, MCPAuthDetails{
			Schemes:         scheme(MCPAuthHMAC, MCPAuthOAuth21, MCPAuthMTLS),
			TokenValidation: &MCPTokenValidation{Issuers: []string{"https://idp.example"}},
		}, MCPGovernance{Mode: MCPGovernanceIdP, Issuers: []string{"https://idp.example"}}},
		{"mixed with external schemes only", MCPAuthMixed, MCPAuthDetails{Schemes: scheme(MCPAuthHMAC, MCPAuthMTLS)}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"mixed with no schemes", MCPAuthMixed, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"issuers only for idp", MCPAuthToken, MCPAuthDetails{
			TokenValidation: &MCPTokenValidation{Issuers: []string{"https://idp.example"}},
		}, MCPGovernance{Mode: MCPGovernanceStudio}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := &MCPServer{AuthMode: tc.mode}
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
