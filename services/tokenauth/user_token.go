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

// GroupsTokenValidator is implemented by an Enterprise Service that validates
// the tokens edges send to bring a user's groups in line with the token
// (TAS-84 znqr.312).
type GroupsTokenValidator interface {
	// ValidateGroupsToken is ValidateUserToken for an enabled issuer with a
	// groups claim, with or without just-in-time provisioning: a token it
	// accepts may update its user's groups, but never create a user.
	ValidateGroupsToken(ctx context.Context, token string, issuerID uint) (*ta.Result, error)
}
