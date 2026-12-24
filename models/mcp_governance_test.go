package models

import (
	"slices"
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
		// Schemes, when there are any, decide, not AuthMode; with none,
		// "mixed" is an unknown scheme.
		{"key auth mode, idp scheme listed", MCPAuthToken, true, MCPAuthDetails{
			Schemes:         scheme(MCPAuthToken, MCPAuthOAuth21),
			TokenValidation: &MCPTokenValidation{Issuers: []string{"https://idp.example"}},
		}, MCPGovernance{Mode: MCPGovernanceIdP, Issuers: []string{"https://idp.example"}}},
		{"key auth mode, keyless scheme listed", MCPAuthToken, true, MCPAuthDetails{Schemes: scheme(MCPAuthKeyless)}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"mixed with no schemes", MCPAuthMixed, true, MCPAuthDetails{}, MCPGovernance{Mode: MCPGovernanceExternal}},
		{"mixed key and idp falls back to the advertised servers", MCPAuthMixed, true, MCPAuthDetails{
			Schemes: scheme(MCPAuthToken, MCPAuthJWT),
			PRM:     &MCPProtectedResourceMetadata{AuthorizationServers: []string{"https://prm.example"}},
		}, MCPGovernance{Mode: MCPGovernanceIdP, Issuers: []string{"https://prm.example"}}},
		{"oauth21 folded with its jwt validation", MCPAuthOAuth21, false, MCPAuthDetails{Schemes: scheme(MCPAuthOAuth21, MCPAuthJWT)}, MCPGovernance{Mode: MCPGovernanceIdP}},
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

// Every scheme alone, every ordered pair, and every ordered triple, each
// brokerable and not: the server is as weakly governed as its weakest scheme.
func TestMCPGovernanceMode_WeakestSchemeDecides(t *testing.T) {
	// 0 external, 1 idp, 2 studio; a key is studio only when brokerable.
	keys := []string{MCPAuthToken, MCPAuthBasic}
	idps := []string{MCPAuthJWT, MCPAuthOAuthExternal, MCPAuthOAuth21}
	others := []string{MCPAuthKeyless, MCPAuthOAuthTyk, MCPAuthMTLS, MCPAuthHMAC, MCPAuthCustom, "something-new", ""}
	modes := []string{MCPGovernanceExternal, MCPGovernanceIdP, MCPGovernanceStudio}
	rank := func(scheme string, brokerable bool) int {
		if slices.Contains(idps, scheme) {
			return 1
		}
		if slices.Contains(keys, scheme) && brokerable {
			return 2
		}
		return 0
	}
	all := slices.Concat(keys, idps, others)
	issuers := []string{"https://idp.example"}

	check := func(authMode string, brokerable bool, schemes ...string) {
		weakest := 2
		details := MCPAuthDetails{TokenValidation: &MCPTokenValidation{Issuers: issuers}}
		for _, s := range schemes {
			weakest = min(weakest, rank(s, brokerable))
			details.Schemes = append(details.Schemes, MCPAuthScheme{Name: s, Type: s})
		}
		want := MCPGovernance{Mode: modes[weakest]}
		if want.Mode == MCPGovernanceIdP {
			want.Issuers = issuers
		}
		srv := &MCPServer{AuthMode: authMode, Brokerable: brokerable}
		srv.SetAuthDetails(details)
		assert.Equal(t, want, MCPGovernanceMode(srv), "auth_mode=%s brokerable=%v schemes=%q", authMode, brokerable, schemes)
	}
	for _, brokerable := range []bool{true, false} {
		for _, a := range all {
			check(a, brokerable, a)
			for _, b := range all {
				check(MCPAuthMixed, brokerable, a, b)
				for _, c := range all {
					check(MCPAuthMixed, brokerable, a, b, c)
				}
			}
		}
	}
}

// The administrator response carries the derived mode.
func TestMCPServerResponse_Governance(t *testing.T) {
	srv := &MCPServer{AuthMode: MCPAuthOAuth21}
	srv.SetAuthDetails(MCPAuthDetails{TokenValidation: &MCPTokenValidation{Issuers: []string{"https://idp.example"}}})
	assert.Equal(t, MCPGovernance{Mode: MCPGovernanceIdP, Issuers: []string{"https://idp.example"}}, srv.ToResponse(false).Governance)
}
