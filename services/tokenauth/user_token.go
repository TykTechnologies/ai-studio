package tokenauth

import (
	"context"

	ta "github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
)

// UserTokenValidator is implemented by an Enterprise Service that validates
// the tokens edges send with a request to provision a user (identity
// contract R12, TAS-84 znqr.27), so the hub never creates a user from
// claims it has not verified itself.
type UserTokenValidator interface {
	// ValidateUserToken validates token against issuerID, which must be
	// enabled and have just-in-time provisioning on: its signature against
	// the issuer's keys, its times, audience and required claims, as the
	// hub configures them. The result carries the verified claims. A
	// refusal is a *ta.RefusalError; any other error means it could not be
	// checked.
	ValidateUserToken(ctx context.Context, token string, issuerID uint) (*ta.Result, error)
}

// UserTokenValidatorOf returns s's user token validator, or nil when s is
// nil (the Community Edition) or an Enterprise build without one.
func UserTokenValidatorOf(s Service) UserTokenValidator {
	if v, ok := s.(UserTokenValidator); ok {
		return v
	}
	return nil
}
