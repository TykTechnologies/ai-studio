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
// so that access ends on open connections too.
//
// Every refusal of an SVID (an untrusted trust domain, a wrong
// audience, an expired SVID, a bundle that could not be refreshed within
// the JWKS max staleness, an unbound SPIFFE ID) is the contract's
// invalid_token (401); the reason goes to the log, the auth span and the
// refusal metric only. A suspended or
// revoked agent is agent_suspended. While the edge cannot read the lists it last
// held, the answer is a retryable 503.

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
	return a.authenticateWorkload(res)
}

// authenticateWorkload resolves an SVID's agent App.
func (a *TokenAuthenticator) authenticateWorkload(res *tokenauth.Result) (*TokenAuthentication, error) {
	// The validator says who the workload is. Anything but an attested SPIFFE
	// actor is refused, not run as the agent at a lower assurance.
	if id := res.Identity; id == nil || !id.CredentialType.SVID() || id.Subject != nil ||
		id.Actor == nil || id.Actor.ID != res.SPIFFEID || id.Actor.Verification != authidentity.VerificationVerified {
		return nil, refuseWorkload(tokenauth.ReasonMalformedToken, "the validator returned no attested identity for the SPIFFE ID")
	}
	if err := a.bindingsReady(); err != nil {
		return nil, err
	}
	registry := InstalledAgents()
	agent := registry.Bound(agentregistry.Key{Kind: models.AppBindingSPIFFE, Value: res.SPIFFEID})
	if (agent == nil || agent.Usable()) && registry.Unchecked() {
		return nil, fmt.Errorf("the agents this gateway last held cannot be read: %w", coresvc.ErrCredentialCheckUnavailable)
	}
	if agent == nil {
		return nil, refuseWorkload(tokenauth.ReasonUnboundSPIFFEID, "no Agent is bound to the SPIFFE ID")
	}
	if !agent.Usable() {
		return nil, refusedToken(res, agent.AppID, agentSuspended(agent.AppID))
	}
	live, err := a.bindings.liveSPIFFEBinding(res.SPIFFEID, uint32(agent.AppID))
	if err != nil {
		return nil, err
	}
	if !live {
		return nil, refuseWorkload(tokenauth.ReasonUnboundSPIFFEID, "the control plane does not list the SPIFFE ID as live for agent App "+strconv.FormatUint(uint64(agent.AppID), 10))
	}
	held, err := a.hasApp(uint32(agent.AppID))
	if err != nil {
		return nil, err
	}
	if !held {
		return nil, refuseWorkload(tokenauth.ReasonUnboundSPIFFEID, "the agent App "+strconv.FormatUint(uint64(agent.AppID), 10)+" is not on this gateway")
	}
	return &TokenAuthentication{AppID: agent.AppID, Result: res}, nil
}

// workloadError is a refused SVID: answered with the contract's
// invalid_token, and still the validator's refusal, whose reason goes on the
// auth span and in the refusal metric like any other token's.
type workloadError struct {
	answer  *authidentity.Error
	refusal *tokenauth.RefusalError
}

func (e *workloadError) Error() string   { return e.answer.Error() }
func (e *workloadError) Unwrap() []error { return []error{e.answer, e.refusal} }

// workloadRefusal answers a refused SVID with the contract's
// invalid_token; other refusals are returned as they are.
func workloadRefusal(err error) error {
	var r *tokenauth.RefusalError
	if errors.As(err, &r) && r.SPIFFE {
		return &workloadError{answer: authidentity.NewError(authidentity.ErrInvalidToken, r.Error()), refusal: r}
	}
	return err
}

// refuseWorkload refuses an SVID the validator accepted.
func refuseWorkload(reason tokenauth.Reason, detail string) error {
	return workloadRefusal(&tokenauth.RefusalError{Reason: reason, SPIFFE: true, Err: errors.New(detail)})
}
