package api

import (
	"math"
	"net/http"

	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/proxy"
)

// newResolveAgentHook is the gateway's AuthHooks.ResolveAgent (TAS-84
// znqr.12): the request's Agent, from the agent registry of the snapshot
// last applied (services.InstalledAgents), goes on its identity, and a
// suspended or revoked one is refused. registry returns the registry to
// use, and issuer the id and URL of the token issuer a slug names
// (services.TokenIssuer).
func newResolveAgentHook(registry func() *agentregistry.Registry, issuer func(slug string) (uint, string)) func(*http.Request, *proxy.AuthIdentity) error {
	return func(r *http.Request, id *proxy.AuthIdentity) error {
		req := agentregistry.Request{Identity: &id.IdentityContext, OAuthClient: id.Method == proxy.AuthMethodOAuth}
		if id.Method == proxy.AuthMethodToken {
			req.IssuerID, req.IssuerURL = issuer(id.Claims[proxy.ClaimTokenIssuer])
			req.TenantID = id.Claims[proxy.ClaimTokenTenantID]
		}
		agent, err := registry().Resolve(req)
		if err != nil {
			return err
		}
		if agent != nil && agent.AppID == id.AppID {
			proxy.SetAgentKeyActor(id) // whatever kind the App was stored with
		}
		agentregistry.Apply(id, agent, r.Header)
		return nil
	}
}

// newAgentAppHook is the gateway's AuthHooks.AgentApp (zcgh): whether the
// agent registry of the snapshot last applied holds the App, as the
// gateway's Apps carry no kind. A sign-in token is refused on it.
func newAgentAppHook(registry func() *agentregistry.Registry) func(appID uint) bool {
	return func(appID uint) bool { return registry().IsAgent(appID) }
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

// newTokenClientAppHook is the gateway's AuthHooks.TokenClientApp (TAS-154):
// the App the token binding table has for a token issuer's client. It is nil,
// so that WAG tokens are refused, on a gateway without the table (one that is
// no edge).
func newTokenClientAppHook(bindings *services.TokenBindingStore) func(issuerID uint, tenantID, clientID string) (uint, bool, error) {
	if bindings == nil {
		return nil
	}
	return func(issuerID uint, tenantID, clientID string) (uint, bool, error) {
		if issuerID > math.MaxUint32 { // never another issuer's id, truncated
			return 0, false, nil
		}
		appID, ok, err := bindings.ServedApp(uint32(issuerID), tenantID, clientID)
		return uint(appID), ok, err
	}
}
