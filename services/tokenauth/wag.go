package tokenauth

import (
	"context"

	ta "github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
)

// WAGValidator is implemented by an Enterprise Service that validates
// Workload Authorization Grants for Studio's OAuth server (the jwt-bearer
// grant without a client login; TAS-154).
type WAGValidator interface {
	// ValidateWAG validates assertion against the enabled issuers that
	// accept WAGs (models.TokenIssuer.AcceptWAG): its typ header, its
	// signature against the issuer's keys, its times, jti, subject, tenant
	// and required claims, and that its aud is exactly one value, one of
	// audiences (Studio's issuer URL and its token endpoint URL). It does
	// not check for replay. A refusal is a *ta.RefusalError; any other
	// error means it could not be checked.
	ValidateWAG(ctx context.Context, assertion string, audiences []string) (*ta.WAGResult, error)
}

// WAGValidatorOf returns s's WAG validator, or nil when s is nil (the
// Community Edition) or an Enterprise build without one.
func WAGValidatorOf(s Service) WAGValidator {
	if v, ok := s.(WAGValidator); ok {
		return v
	}
	return nil
}
