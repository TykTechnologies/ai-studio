package models

import "github.com/TykTechnologies/midsommar/v2/pkg/authidentity"

// BindingAssurances returns the assurance levels the gateways record for
// calls identified by a binding of this kind, weakest first. They come from
// the gateways' own rule (authidentity.IdentityContext.Assurance), applied to
// the identity each way of signing in produces. An unknown kind has none.
func BindingAssurances(kind string) []authidentity.Assurance {
	const verified = authidentity.VerificationVerified
	user := &authidentity.Principal{ID: "user", Verification: verified}
	agent := &authidentity.Principal{ID: "agent", Verification: verified}
	client := &authidentity.Client{ID: "client"}

	var calls []authidentity.IdentityContext
	switch kind {
	case AppBindingKey:
		calls = []authidentity.IdentityContext{{Actor: agent, CredentialType: authidentity.CredentialAppSecret}}
	case AppBindingTokenClient, AppBindingTokenSubject, AppBindingEntraAgent:
		// The agent's own token, then one for a user it acts for.
		calls = []authidentity.IdentityContext{
			{Actor: agent, Client: client, CredentialType: authidentity.CredentialJWT},
			{Subject: user, Actor: agent, Client: client, CredentialType: authidentity.CredentialJWT},
		}
	case AppBindingOAuthClient, AppBindingCIMD:
		// Studio's OAuth server issues tokens for a user only.
		calls = []authidentity.IdentityContext{{Subject: user, Client: client, CredentialType: authidentity.CredentialOAuthOpaque}}
	case AppBindingSPIFFE:
		calls = []authidentity.IdentityContext{
			{Actor: agent, CredentialType: authidentity.CredentialSVIDJWT},
			{Actor: agent, CredentialType: authidentity.CredentialSVIDX509},
		}
	}
	var levels []authidentity.Assurance
	for i := range calls {
		level := calls[i].Assurance()
		if n := len(levels); n == 0 || levels[n-1] != level {
			levels = append(levels, level)
		}
	}
	return levels
}
