package api

import (
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/models"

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
	return func(r *http.Request, id *proxy.AuthIdentity) error {
		req := agentregistry.Request{Identity: &id.IdentityContext, OAuthClient: id.Method == proxy.AuthMethodOAuth}
		if id.Method == proxy.AuthMethodToken {
			req.IssuerID = issuerID(id.Claims[proxy.ClaimTokenIssuer])
			req.TenantID = id.Claims[proxy.ClaimTokenTenantID]
		}
		agent, err := registry().Resolve(req)
		if err != nil {
			return err
		}
		agentregistry.Apply(id, agent, r.Header)
		return nil
	}
}

// agentAppRefusal is the refusal for a request authenticated as appID when
// that is a suspended or revoked agent App (custom plugin endpoints, which
// build no identity context), or nil.
func agentAppRefusal(registry *agentregistry.Registry, appID uint) *authidentity.Error {
	if a := registry.Agent(appID); a != nil && !a.Usable() {
		return authidentity.NewError(authidentity.ErrAgentSuspended, agentregistry.ReasonAgentSuspended).ForApp(appID)
	}
	return nil
}

// newAgentAppHook is the gateway's AuthHooks.AgentApp (zcgh): whether the
// agent registry of the snapshot last applied holds the App, as the
// gateway's Apps carry no kind. A sign-in token is refused on it.
func newAgentAppHook(registry func() *agentregistry.Registry) func(appID uint) bool {
	return func(appID uint) bool { return registry().Agent(appID) != nil }
}

// newOAuthClientAgentHook is the gateway's AuthHooks.OAuthClientAgent
// (TAS-84 znqr.39): the Agent App an oauth_client binding of the snapshot
// last applied names. An ID-JAG token is valid for that App only, so
// unbinding the client stops its tokens at the next snapshot.
func newOAuthClientAgentHook(registry func() *agentregistry.Registry) func(clientID string) (uint, bool) {
	return func(clientID string) (uint, bool) {
		a := registry().Bound(agentregistry.Key{Kind: models.AppBindingOAuthClient, Value: clientID})
		if a == nil {
			return 0, false
		}
		return a.AppID, true
	}
}
