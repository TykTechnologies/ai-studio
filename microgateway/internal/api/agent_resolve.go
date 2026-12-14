package api

import (
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/proxy"
)

// newResolveAgentHook is the gateway's AuthHooks.ResolveAgent (TAS-84
// znqr.12): the request's Agent, from the agent registry of the snapshot
// last applied (services.InstalledAgents), goes on its identity, and a
// suspended or revoked one is refused. registry returns the registry to
// use, and issuerID the id of the token issuer a slug names
// (services.TokenIssuerID).
func newResolveAgentHook(registry func() *agentregistry.Registry, issuerID func(slug string) uint) func(*http.Request, *proxy.AuthIdentity) error {
	return func(_ *http.Request, id *proxy.AuthIdentity) error {
		req := agentregistry.Request{Identity: &id.IdentityContext, OAuthClient: id.Method == proxy.AuthMethodOAuth}
		if id.Method == proxy.AuthMethodToken {
			req.IssuerID = issuerID(id.Claims[proxy.ClaimTokenIssuer])
			req.TenantID = id.Claims[proxy.ClaimTokenTenantID]
		}
		agent, err := registry().Resolve(req)
		if err != nil {
			return err
		}
		agentregistry.Apply(&id.IdentityContext, agent)
		return nil
	}
}

// agentAppRefusal is the refusal for a request authenticated as appID when
// that is a suspended or revoked agent App (custom plugin endpoints, which
// build no identity context), or nil.
func agentAppRefusal(registry *agentregistry.Registry, appID uint) *authidentity.Error {
	if a := registry.Agent(appID); a != nil && !a.Usable() {
		return authidentity.NewError(authidentity.ErrAgentSuspended, agentregistry.ReasonAgentSuspended)
	}
	return nil
}
