package tokenauth

import "time"

// ID-JAG (Identity Assertion JWT Authorization Grant, the MCP
// Enterprise-Managed Authorization extension; identity contract rule R5).
// A client presents an ID-JAG its user's identity provider issued to
// Studio's OAuth server with the RFC 7523 jwt-bearer grant, and gets a
// Studio access token for the user, acting through the client.
//
// Validating one is Enterprise, like the token validator: Studio's
// Enterprise token authentication service does it
// (services/tokenauth.IDJAGValidator). In the Community Edition the grant
// is not offered.

// IDJAGType is the JWT typ header of an ID-JAG. The media-type form
// ("application/oauth-id-jag+jwt") is the same type (RFC 7515 section 4.1.9).
const IDJAGType = "oauth-id-jag+jwt"

// JWTBearerGrantType is the grant_type an ID-JAG is presented with (RFC 7523).
const JWTBearerGrantType = "urn:ietf:params:oauth:grant-type:jwt-bearer"

// ReasonWrongType: the assertion is not an ID-JAG (its typ header).
const ReasonWrongType Reason = "wrong_type"

// IDJAGResult is a validated ID-JAG. Result.Identity is the identity the
// assertion carries: the subject (iss, the issuer's subject claim),
// verified; the actor and prior actors of its act claim (rule R2); and the
// client of its client_id claim. Result.ClientID is that client_id.
type IDJAGResult struct {
	Result
	// Scope is the assertion's scope claim, space-separated ("" when
	// absent).
	Scope string
	// ExpiresAt is the assertion's exp.
	ExpiresAt time.Time
	// Claims are the assertion's verified claims, for the issuer's email,
	// name and groups claims (user provisioning, rule R12).
	Claims map[string]any
}
