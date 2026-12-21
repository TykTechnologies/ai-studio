package api

import (
	"net/http"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/models"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/proxy"
)

// newResolveAgentHook is the gateway's AuthHooks.ResolveAgent (TAS-84
// znqr.12): the request's Agent, from the agent registry of the snapshot
// last applied (services.InstalledAgents), goes on its identity, and a
// suspended or revoked one is refused. A sign-in token is refused on an
// agent App, bound to a project or not (models.SignInAppRefusal; zcgh):
// the edge's App carries no kind, so the registry answers for it here. registry returns
// the registry to use, and issuerID the id of the token issuer a slug
// names (services.TokenIssuerID).
func newResolveAgentHook(registry func() *agentregistry.Registry, issuerID func(slug string) uint) func(*http.Request, *proxy.AuthIdentity) error {
	return func(r *http.Request, id *proxy.AuthIdentity) error {
		if b, ok := proxy.SignInBindingFromContext(r.Context()); ok && b.IsSet() && registry().Agent(id.AppID) != nil {
			return authidentity.NewError(authidentity.ErrInvalidToken, "sign_in_agent_app: app "+strconv.FormatUint(uint64(id.AppID), 10))
		}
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
		return authidentity.NewError(authidentity.ErrAgentSuspended, agentregistry.ReasonAgentSuspended)
	}
	return nil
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
