// Package tokenauth is the core interface of native token authentication in
// the Microgateway: OAuth2 client-credentials access tokens (JWTs) issued by
// an external identity provider, validated against the issuer's JWKS
// (TAS-51).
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

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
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

// Identity adapters (Issuer.Adapter): how an issuer's tokens map to the
// identity context (identity contract section 4).
const (
	// AdapterGeneric: RFC 8693 act (R2), else the issuer's subject mode
	// (R4).
	AdapterGeneric = "generic"
	// AdapterEntra: Microsoft Entra ID, with Entra Agent ID (contract
	// R3). The token's facet claims (xms_act_fct, xms_sub_fct) decide
	// whether an agent acts, for a person or for itself; the subject is
	// (iss, oid), the actor (iss, azp or appid). The client id defaults to
	// azp, else appid.
	AdapterEntra = "entra"
)

// Adapters are the adapters an issuer may use.
var Adapters = []string{AdapterGeneric, AdapterEntra}

// Subject modes (Issuer.SubjectMode, contract rule R4): whether a token
// with no act claim names a human subject.
const (
	// SubjectModeAuto: a human only when the subject differs from the
	// client (client id claim, client_id and azp) and the token is not
	// recognized as a service token of Keycloak, Auth0 or Entra.
	SubjectModeAuto = "auto"
	// SubjectModeAlways: the subject is always a human.
	SubjectModeAlways = "always"
	// SubjectModeNever: the token never names a human.
	SubjectModeNever = "never"
)

// SubjectModes are the subject modes an issuer may use.
var SubjectModes = []string{SubjectModeAuto, SubjectModeAlways, SubjectModeNever}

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
	// Adapter and SubjectMode decide the identity context; empty means
	// generic and auto.
	Adapter     string
	SubjectMode string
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
	Issuers []Issuer
	// TrustDomains are the SPIFFE trust domains whose JWT-SVIDs
	// authenticate workloads (contract R10, TAS-84 znqr.49). An
	// endpoint with token auth on accepts them all when it names no
	// issuers, and none when it does.
	TrustDomains []TrustDomain
	Settings     Settings
}

// Result is an authenticated token.
type Result struct {
	IssuerID   uint
	IssuerSlug string
	// TrustDomainID and SPIFFEID are set for a JWT-SVID (contract R10):
	// the trust domain that vouched for it and the workload's SPIFFE ID,
	// which is the verified actor. IssuerID is then 0 and there is no
	// tenant or client.
	TrustDomainID uint
	SPIFFEID      string
	TenantID      string
	ClientID      string
	// Identity is the token's identity context (contract section 4):
	// subject, actor, prior actors and client, built by the issuer's
	// adapter. Subject and Actor are its on_behalf_of and acting_agent
	// (the actor, else the client).
	Identity    *authidentity.IdentityContext
	Subject     string
	Actor       string
	Permissions []string
	// UnprovenAgent is set for a Microsoft Entra ID token for a subject
	// without the claims that identify an agent. Whoever knows the bindings
	// refuses such a token of a client bound as an Entra agent.
	UnprovenAgent *UnprovenAgent
	// Claims are the token's verified claims, for the issuer's email, name
	// and groups claims when a subject is provisioned a user (rule R12).
	// Nil from a validator that does not keep them: such a subject is
	// provisioned without an email, which just-in-time provisioning refuses.
	Claims map[string]any
}

// UnprovenAgent says which of the claims that identify an agent a Microsoft
// Entra ID token for a subject lacks. The token is refused
// (ReasonAgentUnproven) when its client is bound as an Entra agent
// (models.AppBindingEntraAgent).
type UnprovenAgent struct {
	// ClientID is the token's client as an Entra agent binding names it.
	ClientID string
	// Detail is what the token lacks, for the log and the audit trail.
	Detail string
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

	// SPIFFE (contract R10): a JWT-SVID whose SPIFFE ID is in no
	// configured trust domain, and one whose ID no Agent is bound to.
	ReasonUntrustedDomain Reason = "untrusted_trust_domain"
	ReasonUnboundSPIFFEID Reason = "unbound_spiffe_id"
	// ReasonAgentMismatch: a token beside an X.509-SVID that is not for the
	// certificate's agent.
	ReasonAgentMismatch Reason = "agent_mismatch"

	// ReasonAgentUnproven: a token whose client is bound as an Entra agent
	// lacks the claims that identify the agent (UnprovenAgent).
	ReasonAgentUnproven Reason = "agent_unproven"
	// ReasonAgentTenant: a token of an agent whose binding names another tenant
	// than the token's, or none.
	ReasonAgentTenant Reason = "agent_tenant_mismatch"

	ReasonUnknownClient   Reason = "unknown_client"
	ReasonPendingApproval Reason = "pending_approval"
	ReasonAppInactive     Reason = "app_inactive"
)

// RefusalError is a refused token. Err is for logs and never holds the
// token or a header value.
type RefusalError struct {
	Reason     Reason
	IssuerSlug string // empty when no issuer was matched
	// SPIFFE marks the refusal of a JWT-SVID (a spiffe:// subject that a
	// trust domain, or none, was to vouch for): the client is answered
	// with the contract's invalid_token (R10), not a plain 401.
	SPIFFE bool
	Err    error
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
