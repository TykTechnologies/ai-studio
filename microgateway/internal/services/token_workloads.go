package services

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
)

// Workload identity (identity contract R10, TAS-84 znqr.49 and znqr.65). A JWT-SVID
// that a configured SPIFFE trust domain vouched for (the validator checks
// its signature against the trust domain's bundle, its times and its
// audience) authenticates the Agent its SPIFFE ID is bound to
// (models.AppBindingSPIFFE, in the agent registry), while the control plane
// lists that binding as live (TokenBindingStore.liveSPIFFEBinding): the
// agent registry alone may be as old as the last push of the configuration,
// from before the agent was deleted or its trust domain disabled. The request
// runs as that agent App, its actor the SPIFFE ID, verified, at the
// attested assurance level. An endpoint with token auth
// on accepts every trust domain when it names no issuers; one that names
// its issuers accepts no JWT-SVID.
//
// An X.509-SVID, the client certificate of an mTLS connection
// (AuthenticateCertificate), is another proof of the same SPIFFE ID and goes
// by the same rules. It is checked at every request, not once per connection,
// so that access ends on open connections too. Beside a token, see
// AuthenticateCertificateAndToken.
//
// Every refusal of an SVID (an untrusted trust domain, a wrong
// audience, an expired SVID, an unbound SPIFFE ID) is the contract's
// invalid_token (401); the reason goes to the log, the auth span and the
// refusal metric only. A suspended or
// revoked agent is agent_suspended. While the edge cannot read the lists it last
// held, or the trust domain's bundle was never fetched or is older than the
// JWKS max staleness, the answer is a retryable 503.

// AuthenticateCertificate authenticates the workload whose X.509-SVID the
// client proved it holds: chain is its certificate, leaf first, then any
// intermediates. Errors are Authenticate's.
func (a *TokenAuthenticator) AuthenticateCertificate(ctx context.Context, chain []*x509.Certificate, setting EndpointTokenAuthSetting) (*TokenAuthentication, error) {
	validator, ok := a.validator.(tokenauth.CertificateValidator)
	if !ok {
		return nil, ErrTokenAuthUnavailable
	}
	if len(setting.IssuerIDs) > 0 {
		return nil, refuseWorkload(tokenauth.ReasonUnknownIssuer, "the endpoint accepts only the issuers it names, so no X.509-SVID")
	}
	a.feed()
	res, err := validator.ValidateCertificate(ctx, chain)
	if err != nil {
		return nil, workloadRefusal(err)
	}
	return a.authenticateWorkload(ctx, res)
}

// AuthenticateCertificateAndToken authenticates a request with both an
// X.509-SVID and a token. Each must authenticate, and the request runs as the
// certificate's agent, attested:
//   - with a token of a verified user, the agent acts for that user, by the
//     rules of every acting agent (bound): the user must be linked here, and
//     a client bound to an ordinary App also holds the request to that App;
//   - with any other token, which must be the same agent's own: its client, or
//     its SPIFFE ID, is bound to that agent.
//
// A token of another agent, or one that names another actor, is refused.
// Unlike AuthenticateRequest it neither auto-provisions a client nor serves a
// user's own access: the certificate says who is calling.
func (a *TokenAuthenticator) AuthenticateCertificateAndToken(ctx context.Context, chain []*x509.Certificate, credential string, setting EndpointTokenAuthSetting) (*TokenAuthentication, error) {
	workload, err := a.AuthenticateCertificate(ctx, chain, setting)
	if err != nil {
		return nil, err
	}
	agent := uint32(workload.AppID)
	res, err := a.validator.Validate(ctx, credential, setting.IssuerIDs)
	if err != nil {
		return nil, workloadRefusal(err)
	}
	mismatch := func(detail string) error {
		return refusedToken(res, workload.AppID, &tokenauth.RefusalError{Reason: tokenauth.ReasonAgentMismatch, IssuerSlug: res.IssuerSlug,
			Err: fmt.Errorf("%s, not agent App %d of the client certificate", detail, agent)})
	}
	if res.SPIFFEID != "" {
		token, err := a.authenticateWorkload(ctx, res)
		if err != nil {
			return nil, err
		}
		if token.AppID != workload.AppID {
			return nil, mismatch(fmt.Sprintf("the JWT-SVID is agent App %d's", token.AppID))
		}
		return workload, nil
	}
	if res.Identity == nil {
		return nil, mismatch("the token names nobody")
	}
	client, err := a.tokenClient(res)
	if err != nil {
		return nil, err
	}
	// Whoever the token names as acting must be this agent, also a client that
	// acts for itself, or for a user (an Entra agent identity).
	actor := res.Identity.Actor
	if actor != nil && actor.ID != "" {
		named, err := a.actingAgent(res, 0)
		if err != nil {
			return nil, err
		}
		if named != agent {
			return nil, mismatch("the token names another actor")
		}
	}
	appID := agent
	if client.bound {
		appID = client.appID
		held, err := a.hasApp(appID)
		if err != nil {
			return nil, err
		}
		if !held {
			appID, err = a.resolveClient(ctx, res, client.key, true, appID)
			if off := (*clientOffError)(nil); errors.As(err, &off) {
				return nil, a.clientAppOff(res, off.appID)
			}
			if err != nil {
				return nil, err
			}
		}
	}
	if client.agent != 0 && client.agent != agent || appID != agent && a.agentApp(appID) {
		return nil, mismatch("the token's client is another agent's")
	}
	if client.user.subject == "" {
		// The client acting for itself, which named says is this agent. One
		// also bound to an ordinary App would run as that App: refused.
		self := !client.bound && actor != nil && actor.ID == res.ClientID && res.ClientID != ""
		if !self && (!client.bound || appID != agent) {
			return nil, mismatch("the token has no user, and its client is bound to another App or none")
		}
	}

	// The token, with the workload as the actor its certificate proves.
	id := *res.Identity
	id.Actor, id.CredentialType = workload.Identity.Actor, workload.Identity.CredentialType
	acting := *res
	acting.Identity, acting.Actor = &id, workload.Actor
	if named, err := a.actingAgent(&acting, 0); err != nil {
		return nil, err
	} else if named != agent {
		return nil, mismatch("the SPIFFE ID is now bound to another agent")
	}
	return a.boundWithActor(ctx, &acting, res, appID, client.user, credential)
}

// authenticateWorkload resolves an SVID's agent App. One that this edge does
// not hold yet (an agent approved since its last configuration push) is
// fetched from the control plane, which only a verified SVID with a live
// binding can cause (fetchAgentApp).
func (a *TokenAuthenticator) authenticateWorkload(ctx context.Context, res *tokenauth.Result) (*TokenAuthentication, error) {
	agent, held, err := a.workloadAgent(res)
	if err != nil {
		return nil, err
	}
	if !held {
		if err := a.fetchAgentApp(ctx, agent.AppID); err != nil {
			return nil, err
		}
		// The control plane may have suspended the agent, or bound its SPIFFE
		// ID to another one, meanwhile.
		if agent, held, err = a.workloadAgent(res); err != nil {
			return nil, err
		}
		if !held {
			return nil, fmt.Errorf("the agent App %d is not on this gateway yet: %w", agent.AppID, coresvc.ErrCredentialCheckUnavailable)
		}
	}
	return &TokenAuthentication{AppID: agent.AppID, Result: res}, nil
}

// workloadAgent is the usable agent an SVID's SPIFFE ID is bound to, live,
// and whether this edge holds its App.
func (a *TokenAuthenticator) workloadAgent(res *tokenauth.Result) (agent *agentregistry.Agent, held bool, err error) {
	// The validator says who the workload is. Anything but an attested SPIFFE
	// actor is refused, not run as the agent at a lower assurance.
	if id := res.Identity; id == nil || !id.CredentialType.SVID() || id.Subject != nil ||
		id.Actor == nil || id.Actor.ID != res.SPIFFEID || id.Actor.Verification != authidentity.VerificationVerified {
		return nil, false, refuseWorkload(tokenauth.ReasonMalformedToken, "the validator returned no attested identity for the SPIFFE ID")
	}
	if err := a.bindingsReady(); err != nil {
		return nil, false, err
	}
	registry := InstalledAgents()
	agent = registry.Bound(agentregistry.Key{Kind: models.AppBindingSPIFFE, Value: res.SPIFFEID})
	if (agent == nil || agent.Usable()) && registry.Unchecked() {
		return nil, false, fmt.Errorf("the agents this gateway last held cannot be read: %w", coresvc.ErrCredentialCheckUnavailable)
	}
	if agent == nil {
		return nil, false, refuseWorkload(tokenauth.ReasonUnboundSPIFFEID, "no Agent is bound to the SPIFFE ID")
	}
	if !agent.Usable() {
		return nil, false, refusedToken(res, agent.AppID, agentSuspended(agent.AppID))
	}
	live, err := a.bindings.liveSPIFFEBinding(res.SPIFFEID, uint32(agent.AppID))
	if err != nil {
		return nil, false, err
	}
	if !live {
		return nil, false, refuseWorkload(tokenauth.ReasonUnboundSPIFFEID, "the control plane does not list the SPIFFE ID as live for agent App "+strconv.FormatUint(uint64(agent.AppID), 10))
	}
	held, err = a.hasApp(uint32(agent.AppID))
	return agent, held, err
}

// answeredRefusal is a refused token that is answered with an identity error:
// a refused SVID with the contract's invalid_token, for one. It is still a
// token refusal, whose reason goes on the auth span and in the refusal metric
// like any other token's.
type answeredRefusal struct {
	answer  *authidentity.Error
	refusal *tokenauth.RefusalError
}

func (e *answeredRefusal) Error() string   { return e.answer.Error() }
func (e *answeredRefusal) Unwrap() []error { return []error{e.answer, e.refusal} }

// workloadRefusal answers a refused SVID with the contract's
// invalid_token; other refusals are returned as they are.
func workloadRefusal(err error) error {
	var r *tokenauth.RefusalError
	if errors.As(err, &r) && r.SPIFFE {
		return &answeredRefusal{answer: authidentity.NewError(authidentity.ErrInvalidToken, r.Error()), refusal: r}
	}
	return err
}

// refuseWorkload refuses an SVID the validator accepted.
func refuseWorkload(reason tokenauth.Reason, detail string) error {
	return workloadRefusal(&tokenauth.RefusalError{Reason: reason, SPIFFE: true, Err: errors.New(detail)})
}
