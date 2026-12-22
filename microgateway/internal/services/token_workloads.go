package services

import (
	"errors"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
)

// Workload identity (identity contract R10, TAS-84 znqr.49). A JWT-SVID
// that a configured SPIFFE trust domain vouched for (the validator checks
// its signature against the trust domain's bundle, its times and its
// audience) authenticates the Agent its SPIFFE ID is bound to
// (models.AppBindingSPIFFE, in the snapshot's agent Apps): the request
// runs as that agent App, its actor the SPIFFE ID, verified, at the
// attested assurance level. Trust domains are global: any endpoint with
// token auth on accepts them, whatever issuers it names.
//
// Every refusal of a JWT-SVID (an untrusted trust domain, a wrong
// audience, an expired SVID, a bundle that could not be refreshed within
// the JWKS max staleness, an unbound SPIFFE ID) is the contract's
// invalid_token (401); the reason goes to the log only. A suspended or
// revoked agent is agent_suspended.

// authenticateWorkload resolves a JWT-SVID's agent App.
func (a *TokenAuthenticator) authenticateWorkload(res *tokenauth.Result) (*TokenAuthentication, error) {
	// The validator says who the workload is. Anything but an attested SPIFFE
	// actor is refused, not run as the agent at a lower assurance.
	if id := res.Identity; id == nil || id.CredentialType != authidentity.CredentialSVIDJWT || id.Subject != nil ||
		id.Actor == nil || id.Actor.ID != res.SPIFFEID || id.Actor.Verification != authidentity.VerificationVerified {
		return nil, authidentity.NewError(authidentity.ErrInvalidToken, "the validator returned no attested identity for the SPIFFE ID")
	}
	agent := InstalledAgents().Bound(agentregistry.Key{Kind: models.AppBindingSPIFFE, Value: res.SPIFFEID})
	if agent == nil {
		return nil, authidentity.NewError(authidentity.ErrInvalidToken, string(tokenauth.ReasonUnboundSPIFFEID)+": no Agent is bound to the SPIFFE ID")
	}
	if !agent.Usable() {
		return nil, agentSuspended(agent.AppID)
	}
	held, err := a.hasApp(uint32(agent.AppID))
	if err != nil {
		return nil, err
	}
	if !held {
		return nil, authidentity.NewError(authidentity.ErrInvalidToken, string(tokenauth.ReasonUnboundSPIFFEID)+
			": the agent App "+strconv.FormatUint(uint64(agent.AppID), 10)+" is not on this gateway")
	}
	return &TokenAuthentication{AppID: agent.AppID, Result: res}, nil
}

// workloadRefusal answers a refused JWT-SVID with the contract's
// invalid_token; other refusals are returned as they are.
func workloadRefusal(err error) error {
	var r *tokenauth.RefusalError
	if errors.As(err, &r) && r.SPIFFE {
		return authidentity.NewError(authidentity.ErrInvalidToken, r.Error())
	}
	return err
}
