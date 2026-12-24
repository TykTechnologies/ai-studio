package tokenauth

import (
	"context"

	ta "github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
)

// IDJAGValidator is implemented by an Enterprise Service that validates
// ID-JAGs for Studio's OAuth server (the jwt-bearer grant, contract rule
// R5; TAS-84 znqr.39).
type IDJAGValidator interface {
	// ValidateIDJAG validates assertion against the enabled issuers that
	// accept ID-JAGs (models.TokenIssuer.AcceptIDJAG): its typ header, its
	// signature against the issuer's keys, its times and required claims,
	// that its aud includes audience (Studio's issuer URL), and that it
	// names a subject and a client_id. A refusal is a *ta.RefusalError;
	// any other error means it could not be checked.
	ValidateIDJAG(ctx context.Context, assertion, audience string) (*ta.IDJAGResult, error)
}

// IDJAGValidatorOf returns s's ID-JAG validator, or nil when s is nil (the
// Community Edition) or an Enterprise build without one.
func IDJAGValidatorOf(s Service) IDJAGValidator {
	if v, ok := s.(IDJAGValidator); ok {
		return v
	}
	return nil
}
