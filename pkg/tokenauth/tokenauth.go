// Package tokenauth is the core interface of native token authentication in
// the Microgateway: OAuth2 client-credentials access tokens (JWTs) issued by
// an external identity provider, validated against the issuer's JWKS
// (features/TokenAuth.md).
//
// The validator is an Enterprise feature. The enterprise module registers it
// from an init function (Register); the Community Edition registers none, and
// New returns nil. Only the edge registers it: Studio's embedded gateway does
// not run token auth and refuses endpoints that require it.
//
// The validator authenticates the token and reports who issued it and for
// which client. Mapping the client to an App (the binding table),
// provisioning and approval are the caller's.
package tokenauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Defaults applied when a setting or claim name is zero.
const (
	DefaultJWKSCacheTTL  = time.Hour
	DefaultJWKSMaxStale  = 24 * time.Hour
	DefaultLeeway        = 30 * time.Second
	DefaultTenantClaim   = "tid"
	DefaultClientIDClaim = "azp"
	DefaultSubjectClaim  = "sub"
	// Entra ID carries application permissions in "roles"; set
	// PermissionsClaim for it.
	DefaultPermissionsClaim = "permissions"
)

// Issuer is a token issuer as the edge receives it: secrets already resolved
// and header values decrypted.
type Issuer struct {
	ID   uint
	Slug string
	Name string
	// IssuerURL is matched against the token's iss (trailing slashes
	// ignored). JWKSURI, when empty, is discovered from
	// <IssuerURL>/.well-known/openid-configuration.
	IssuerURL string
	JWKSURI   string
	// Audience, when set, must be among the token's aud.
	Audience string
	// Claim names (dot paths allowed); empty means the default.
	TenantClaim      string
	ClientIDClaim    string
	SubjectClaim     string
	PermissionsClaim string
	// AdditionalClaims must match exactly (claim path -> value).
	AdditionalClaims map[string]string
	// RequestHeaders are sent with discovery and JWKS fetches. Every value
	// is a credential: never logged.
	RequestHeaders map[string]string
	// CABundle is PEM text trusted for discovery and JWKS fetches, in
	// addition to the system roots.
	CABundle string
	Enabled  bool
	// Unusable: the hub could not resolve one of the issuer's credentials.
	// Tokens from it are refused with ReasonIssuerUnusable.
	Unusable bool
}

// Settings are the validation defaults (Settings > Token authentication).
// Zero durations mean the defaults. Leeway is a pointer because 0 is a valid
// setting: nil means the default (30 s), where the plugin fell to 0.
type Settings struct {
	JWKSCacheTTL time.Duration
	JWKSMaxStale time.Duration
	Leeway       *time.Duration
}

// WithDefaults returns s with unset values replaced by the defaults.
func (s Settings) WithDefaults() Settings {
	if s.JWKSCacheTTL <= 0 {
		s.JWKSCacheTTL = DefaultJWKSCacheTTL
	}
	if s.JWKSMaxStale <= 0 {
		s.JWKSMaxStale = DefaultJWKSMaxStale
	}
	if s.Leeway == nil || *s.Leeway < 0 {
		d := DefaultLeeway
		s.Leeway = &d
	}
	return s
}

// Config is everything the validator needs.
type Config struct {
	Issuers  []Issuer
	Settings Settings
}

// Result is an authenticated token.
type Result struct {
	IssuerID   uint
	IssuerSlug string
	TenantID   string
	ClientID   string
	// Subject is who the token was issued for (the subject claim), recorded
	// as on_behalf_of. Actor is the agent acting for them: act.sub, else
	// azp, else client_id, else ClientID; recorded as acting_agent.
	Subject     string
	Actor       string
	Permissions []string
}

// Reason is why a request was refused, logged as the structured field
// "reason". The client always gets a plain 401.
type Reason string

// Refusal reasons. The validator reports the first group; the caller the
// rest (binding table, approval, App state).
const (
	ReasonMissingCredential Reason = "missing_credential"
	ReasonMalformedToken    Reason = "malformed_token"
	ReasonUnknownIssuer     Reason = "unknown_issuer"
	ReasonBadSignature      Reason = "bad_signature"
	ReasonUnknownKey        Reason = "unknown_key"
	ReasonWrongAudience     Reason = "wrong_audience"
	ReasonExpired           Reason = "expired"
	ReasonNotYetValid       Reason = "not_yet_valid"
	ReasonClaimMismatch     Reason = "claim_mismatch"
	ReasonJWKSUnavailable   Reason = "jwks_unavailable"
	ReasonIssuerUnusable    Reason = "issuer_unusable"

	ReasonUnknownClient   Reason = "unknown_client"
	ReasonPendingApproval Reason = "pending_approval"
	ReasonAppInactive     Reason = "app_inactive"
)

// RefusalError is a refused token. Err is for logs and never holds the
// token or a header value.
type RefusalError struct {
	Reason     Reason
	IssuerSlug string // empty when no issuer was matched
	Err        error
}

func (e *RefusalError) Error() string {
	if e.Err == nil {
		return string(e.Reason)
	}
	return fmt.Sprintf("%s: %v", e.Reason, e.Err)
}

func (e *RefusalError) Unwrap() error { return e.Err }

// ReasonOf returns the refusal reason of err, or "" when err is not a
// RefusalError.
func ReasonOf(err error) Reason {
	var r *RefusalError
	if errors.As(err, &r) {
		return r.Reason
	}
	return ""
}

// Validator authenticates bearer tokens.
type Validator interface {
	// Update replaces the issuers and settings, on every configuration
	// sync. Cached keys of unchanged JWKS URIs are kept.
	Update(cfg Config)
	// Validate authenticates credential (an Authorization header value or
	// a bare token) against the enabled issuers in issuerIDs, or every
	// enabled issuer when issuerIDs is empty. A refusal is a
	// *RefusalError.
	Validate(ctx context.Context, credential string, issuerIDs []uint) (*Result, error)
}

var (
	mu      sync.RWMutex
	factory func() Validator
)

// Register installs the validator factory. The enterprise edition calls it
// from an init function.
func Register(f func() Validator) {
	mu.Lock()
	defer mu.Unlock()
	factory = f
}

// Available reports whether a validator is registered.
func Available() bool {
	mu.RLock()
	defer mu.RUnlock()
	return factory != nil
}

// New returns a new validator, or nil when none is registered (Community
// Edition, or Studio's embedded gateway).
func New() Validator {
	mu.RLock()
	f := factory
	mu.RUnlock()
	if f == nil {
		return nil
	}
	return f()
}

// BearerToken strips an optional "Bearer " prefix (any case) and
// surrounding space.
func BearerToken(credential string) string {
	credential = strings.TrimSpace(credential)
	if strings.EqualFold(credential, "bearer") {
		return ""
	}
	if len(credential) > 7 && strings.EqualFold(credential[:7], "bearer ") {
		credential = strings.TrimSpace(credential[7:])
	}
	return credential
}

// LooksLikeJWT reports whether credential has the shape of a compact JWS:
// three dot-separated segments, the first a base64url JSON object. It does
// not verify anything: it decides whether a refused token may fall back to
// the app-key path (EndpointTokenAuth.allow_app_keys), which a JWT never
// does.
func LooksLikeJWT(credential string) bool {
	parts := strings.Split(BearerToken(credential), ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" {
		return false
	}
	header, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return false
	}
	var obj map[string]any
	return json.Unmarshal(header, &obj) == nil && obj != nil
}
