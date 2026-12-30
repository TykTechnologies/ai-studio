package tokenauth

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
)

// Workload Authorization Grants (draft-carleton-workload-authz-grant-02,
// TAS-154, preview). An agent on a trusted platform presents a grant the
// platform signed for it to Studio's OAuth server with the RFC 7523
// jwt-bearer grant (JWTBearerGrantType) and no client login, and gets a
// Studio access token to call LLM routes as itself. No user is involved.
//
// Validating one is Enterprise (services/tokenauth.WAGValidator). In the
// Community Edition the grant is not offered.

// WAGType is the JWT typ header of a WAG. The media-type form
// ("application/oauth-wag+jwt") is the same type (RFC 7515 section 4.1.9).
const WAGType = "oauth-wag+jwt"

// WAGProfile names the grant profile in the authorization server metadata
// (authorization_grant_profiles_supported).
const WAGProfile = "urn:ietf:params:oauth:grant-profile:wag"

// WAGResult is a validated WAG. The agent it names is (IssuerID, TenantID,
// Subject), which is also the key of its token_client binding: the client
// id of a WAG is always its sub.
type WAGResult struct {
	IssuerID   uint
	IssuerSlug string
	// Issuer is the grant's iss: with Subject, the verified actor.
	Issuer      string
	TenantID    string
	Subject     string
	Permissions []string
	// Scope is the grant's scope claim, space-separated ("" when absent).
	Scope string
	// JTI and ExpiresAt are the grant's jti and exp, for the replay check.
	JTI       string
	ExpiresAt time.Time
	// Nickname is the agent's name as the platform gives it, cleaned and
	// cut to length. Unverified: for display only.
	Nickname string
}

// IsWAG reports whether assertion says it is a WAG, by its typ header. The
// header is not verified: use it only to choose who validates the assertion.
func IsWAG(assertion string) bool {
	header, _, ok := strings.Cut(strings.TrimSpace(assertion), ".")
	if !ok {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(header)
	if err != nil {
		return false
	}
	var h struct {
		Typ string `json:"typ"`
	}
	if json.Unmarshal(raw, &h) != nil {
		return false
	}
	typ := strings.ToLower(strings.TrimSpace(h.Typ))
	return strings.TrimPrefix(typ, "application/") == WAGType
}
