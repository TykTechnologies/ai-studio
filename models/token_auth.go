package models

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"golang.org/x/net/http/httpguts"
)

// Token authentication (TAS-51): Microgateways accept JWTs from external
// identity providers (OAuth2 client credentials) and map each client to an
// App. Token issuers and the settings are global;
// a client's App is recorded in AppTokenBinding; an endpoint opts in with
// EndpointTokenAuth.

// Claim name defaults of a TokenIssuer.
const (
	DefaultTokenTenantClaim      = "tid"
	DefaultTokenClientIDClaim    = "azp"
	DefaultTokenSubjectClaim     = "sub"
	DefaultTokenPermissionsClaim = "permissions"
)

// TokenIssuer is an external identity provider whose tokens edges accept.
// Several issuers may share an issuer URL; their audiences tell them apart.
type TokenIssuer struct {
	ID        uint      `json:"id" gorm:"primaryKey"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	Name string `json:"name" gorm:"size:255;not null"`
	Slug string `json:"slug" gorm:"size:255;not null;uniqueIndex"`
	// IssuerURL is the token's iss. It and JWKSURI may be $SECRET/
	// references, resolved at the hub (secrets.ForEdge).
	IssuerURL string `json:"issuer_url" gorm:"type:text;not null"`
	// JWKSURI is discovered from <issuer>/.well-known/openid-configuration
	// when empty.
	JWKSURI string `json:"jwks_uri" gorm:"type:text"`
	// Audience is checked against aud when set. It is required unless
	// AllowAnyAudience is set (E-L1).
	Audience string `json:"audience" gorm:"type:text"`
	// AllowAnyAudience lets the issuer have no Audience, so a token minted
	// by the identity provider for any other service is accepted. Issuers
	// stored without an audience before 2.4.0 have it set
	// (BackfillTokenIssuerAudienceWaiver).
	AllowAnyAudience bool `json:"allow_any_audience" gorm:"not null;default:false"`

	TenantClaim      string `json:"tenant_claim" gorm:"size:255;not null"`
	ClientIDClaim    string `json:"client_id_claim" gorm:"size:255;not null"`
	SubjectClaim     string `json:"subject_claim" gorm:"size:255;not null"`
	PermissionsClaim string `json:"permissions_claim" gorm:"size:255;not null"`
	// Adapter is how the issuer's tokens map to the identity context
	// (tokenauth.Adapters); SubjectMode whether a token without an act
	// claim names a human (tokenauth.SubjectModes, contract rule R4).
	Adapter     string `json:"adapter" gorm:"size:16;not null;default:'generic'"`
	SubjectMode string `json:"subject_mode" gorm:"size:16;not null;default:'auto'"`
	// AdditionalClaims must match exactly; names may be dot paths.
	AdditionalClaims map[string]string `json:"additional_claims" gorm:"serializer:json"`

	// RequestHeaders are sent with discovery and JWKS fetches (e.g.
	// Authorization for a private JWKS endpoint). Every value is a
	// credential: a literal is stored encrypted with TYK_AI_SECRET_KEY, a
	// $SECRET/ or $ENV/ reference as written.
	RequestHeaders map[string]string `json:"request_headers" gorm:"serializer:json"`
	// CABundle is an optional PEM bundle trusted for the issuer's endpoints.
	CABundle string `json:"ca_bundle" gorm:"type:text"`

	Enabled bool `json:"enabled" gorm:"not null"`

	// AcceptIDJAG trusts the issuer's ID-JAGs at Studio's OAuth server
	// (the jwt-bearer grant, contract rule R5): an ID-JAG it signed for
	// Studio gets an access token for its subject's Studio user, acting
	// through the requesting client's Agent. Off by default; Enterprise.
	AcceptIDJAG bool `json:"accept_id_jag" gorm:"not null;default:false"`

	// AcceptWAG trusts the issuer's Workload Authorization Grants at
	// Studio's OAuth server (preview): an agent the issuer vouches for gets
	// an access token for LLM routes, once an administrator has approved
	// it. The client id claim must then be sub, and the tenant claim iss or
	// pinned in AdditionalClaims. Off by default; Enterprise.
	//
	// An update replaces the whole issuer, as for AcceptIDJAG: one that
	// leaves this out switches WAG off, the safe direction, on purpose.
	AcceptWAG bool `json:"accept_wag" gorm:"not null;default:false"`
	// WAGTokenTTLSeconds is how long those access tokens last: 60 to 3600,
	// 600 when 0.
	WAGTokenTTLSeconds int `json:"wag_token_ttl_seconds" gorm:"not null;default:600"`

	// User resolution (contract R12). A verified subject of this issuer is
	// the Studio user linked to it in user_external_identities (its subject
	// id: sub, or oid for Entra; never the email or the client id).
	// JITProvisioning creates a user for a subject that has none on its
	// first request; off, such a subject is refused
	// (subject_not_provisioned). EmailClaim and NameClaim name the claims a
	// new user's email and name come from (email and name when empty);
	// the email is for display only.
	JITProvisioning bool   `json:"jit_provisioning" gorm:"not null;default:false"`
	EmailClaim      string `json:"email_claim" gorm:"size:255;not null;default:''"`
	NameClaim       string `json:"name_claim" gorm:"size:255;not null;default:''"`
	// GroupsClaim names the claim (dot path) listing the user's groups at
	// the identity provider. Set, the user's Studio groups (teams) follow
	// it on every request, as at SSO login (TokenUserGroups; UserTokenGroups
	// keeps an older token from undoing a newer one): each value
	// in GroupMapping gives its group; with none matched the user gets
	// DefaultGroupID, if set; every user keeps the Default group. Empty,
	// the user's groups are left to Studio's administration.
	GroupsClaim    string          `json:"groups_claim" gorm:"size:255;not null;default:''"`
	GroupMapping   map[string]uint `json:"group_mapping" gorm:"serializer:json"`
	DefaultGroupID *uint           `json:"default_group_id"`

	// UserLinksDropped is how many user links the last update of this
	// value dropped (AfterUpdate), for the caller's audit record. Not
	// stored.
	UserLinksDropped int64 `json:"-" gorm:"-"`
	// linkFieldsBefore holds the stored issuer URL, subject claim and
	// adapter between BeforeUpdate and AfterUpdate.
	linkFieldsBefore *[3]string
}

// Claim name defaults of a new user's email and name (TokenIssuer
// EmailClaim, NameClaim).
const (
	DefaultTokenEmailClaim = "email"
	DefaultTokenNameClaim  = "name"
)

// Lifetime of the access tokens issued for WAGs (TokenIssuer
// WAGTokenTTLSeconds). They have no refresh token.
const (
	DefaultWAGTokenTTLSeconds = 600
	MinWAGTokenTTLSeconds     = 60
	MaxWAGTokenTTLSeconds     = 3600
)

// ManagesGroups reports whether the issuer's tokens decide its users'
// groups (a groups claim is set).
func (i *TokenIssuer) ManagesGroups() bool { return strings.TrimSpace(i.GroupsClaim) != "" }

// TokenUserGroups maps the values of a token's groups claim to Studio
// group ids, as SSO login maps a profile's group field: each value found
// in GroupMapping gives its group; when none is found, DefaultGroupID (if
// set). The caller adds the Default group every user keeps. The result is
// sorted, without repeats; nil when the issuer does not manage groups.
func (i *TokenIssuer) TokenUserGroups(values []string) []uint {
	if !i.ManagesGroups() {
		return nil
	}
	var fallback uint
	if i.DefaultGroupID != nil {
		fallback = *i.DefaultGroupID
	}
	return tokenauth.MapGroups(values, i.GroupMapping, fallback)
}

// TokenUserGroupIDs lists every group id the issuer's group settings name
// (mapping and default), for the existence and grant checks of a write.
func (i *TokenIssuer) TokenUserGroupIDs() []uint {
	var ids []uint
	for _, id := range i.GroupMapping {
		ids = append(ids, id)
	}
	if i.DefaultGroupID != nil {
		ids = append(ids, *i.DefaultGroupID)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// TableName is the table's name.
func (TokenIssuer) TableName() string { return "token_issuers" }

// ApplyDefaults fills empty claim names and the WAG token lifetime with
// their defaults, trims the groups claim and clears a default group of 0.
func (i *TokenIssuer) ApplyDefaults() {
	if i.WAGTokenTTLSeconds == 0 {
		i.WAGTokenTTLSeconds = DefaultWAGTokenTTLSeconds
	}
	i.GroupsClaim = strings.TrimSpace(i.GroupsClaim)
	if i.DefaultGroupID != nil && *i.DefaultGroupID == 0 {
		i.DefaultGroupID = nil
	}
	for _, f := range []struct {
		v   *string
		def string
	}{
		{&i.TenantClaim, DefaultTokenTenantClaim},
		{&i.ClientIDClaim, DefaultTokenClientIDClaim},
		{&i.SubjectClaim, DefaultTokenSubjectClaim},
		{&i.PermissionsClaim, DefaultTokenPermissionsClaim},
		{&i.Adapter, tokenauth.AdapterGeneric},
		{&i.SubjectMode, tokenauth.SubjectModeAuto},
		{&i.EmailClaim, DefaultTokenEmailClaim},
		{&i.NameClaim, DefaultTokenNameClaim},
	} {
		if strings.TrimSpace(*f.v) == "" {
			*f.v = f.def
		}
	}
}

var tokenIssuerSlugRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Validate checks the issuer as written (after ApplyDefaults): name, slug
// and issuer URL are required, and an audience unless AllowAnyAudience; literal URLs are https (a reference is
// checked once resolved, ValidateTokenIssuerURL); claim names are not
// blank; the adapter and subject mode are known; header names are valid
// HTTP field names, each given once.
func (i *TokenIssuer) Validate() error {
	if strings.TrimSpace(i.Name) == "" {
		return errors.New("name is required")
	}
	if !tokenIssuerSlugRE.MatchString(i.Slug) {
		return errors.New("slug must be lowercase letters, digits and single hyphens")
	}
	if strings.TrimSpace(i.IssuerURL) == "" {
		return errors.New("issuer URL is required")
	}
	if strings.TrimSpace(i.Audience) == "" && !i.AllowAnyAudience {
		return errors.New("audience is required: set the audience the identity provider puts in aud for this gateway, or set allow_any_audience to accept tokens minted for any service")
	}
	for _, u := range []struct{ field, v string }{{"issuer URL", i.IssuerURL}, {"JWKS URI", i.JWKSURI}} {
		if u.v == "" || secrets.IsReference(u.v) {
			continue
		}
		if err := ValidateTokenIssuerURL(u.v); err != nil {
			return fmt.Errorf("%s: %w", u.field, err)
		}
	}
	for name, v := range map[string]string{
		"tenant claim": i.TenantClaim, "client id claim": i.ClientIDClaim,
		"subject claim": i.SubjectClaim, "permissions claim": i.PermissionsClaim,
	} {
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("%s must not be blank", name)
		}
	}
	if !slices.Contains(tokenauth.Adapters, i.Adapter) {
		return fmt.Errorf("adapter %q is not supported; use one of: %s", i.Adapter, strings.Join(tokenauth.Adapters, ", "))
	}
	if !slices.Contains(tokenauth.SubjectModes, i.SubjectMode) {
		return fmt.Errorf("subject mode %q is not supported; use one of: %s", i.SubjectMode, strings.Join(tokenauth.SubjectModes, ", "))
	}
	for k := range i.AdditionalClaims {
		if strings.TrimSpace(k) == "" {
			return errors.New("additional claim names must not be blank")
		}
	}
	if err := i.validateUserResolution(); err != nil {
		return err
	}
	if err := i.validateWAG(); err != nil {
		return err
	}
	seen := make(map[string]bool, len(i.RequestHeaders))
	for k := range i.RequestHeaders {
		if !httpguts.ValidHeaderFieldName(k) {
			return fmt.Errorf("request header name %q is not a valid HTTP header name", k)
		}
		canon := http.CanonicalHeaderKey(k)
		if seen[canon] {
			return fmt.Errorf("request header %q is given twice (names are case-insensitive)", canon)
		}
		seen[canon] = true
	}
	return nil
}

// validateWAG checks the settings an issuer that accepts WAGs needs. A WAG's
// agent is its sub, and shares the binding key (issuer, tenant, client) with
// the issuer's other tokens, so those must name their client by sub too.
// The tenant must be fixed, else any customer of a shared platform could
// register agents.
func (i *TokenIssuer) validateWAG() error {
	if !i.AcceptWAG {
		return nil
	}
	if i.ClientIDClaim != DefaultTokenSubjectClaim {
		return fmt.Errorf("an issuer that accepts Workload Authorization Grants must use %q as its client id claim, not %q", DefaultTokenSubjectClaim, i.ClientIDClaim)
	}
	if i.TenantClaim != "iss" && strings.TrimSpace(i.AdditionalClaims[i.TenantClaim]) == "" {
		return fmt.Errorf("an issuer that accepts Workload Authorization Grants must fix the tenant: add the tenant claim %q with your tenant's value to the additional claims, or set the tenant claim to iss if the issuer serves only your organisation", i.TenantClaim)
	}
	if i.WAGTokenTTLSeconds < MinWAGTokenTTLSeconds || i.WAGTokenTTLSeconds > MaxWAGTokenTTLSeconds {
		return fmt.Errorf("wag_token_ttl_seconds must be between %d and %d", MinWAGTokenTTLSeconds, MaxWAGTokenTTLSeconds)
	}
	return nil
}

// validateUserResolution checks the user resolution settings as written:
// claim names not blank, and a group mapping or default group only with a
// groups claim, mapping values and ids set. (That the groups exist is
// checked by the API, which reads them.)
func (i *TokenIssuer) validateUserResolution() error {
	for name, v := range map[string]string{"email claim": i.EmailClaim, "name claim": i.NameClaim} {
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("%s must not be blank", name)
		}
	}
	if !i.ManagesGroups() && (len(i.GroupMapping) > 0 || i.DefaultGroupID != nil) {
		return errors.New("a group mapping or default group needs a groups claim")
	}
	for v, id := range i.GroupMapping {
		if strings.TrimSpace(v) == "" || v != strings.TrimSpace(v) {
			return fmt.Errorf("group mapping value %q must not be blank or start or end with spaces", v)
		}
		if id == 0 {
			return fmt.Errorf("group mapping value %q names no group", v)
		}
	}
	return nil
}

// ValidateTokenIssuerURL checks an issuer URL or JWKS URI, after secret
// resolution: an absolute https URL with a host.
func ValidateTokenIssuerURL(v string) error {
	u, err := url.Parse(v)
	if err != nil || u.Host == "" {
		return errors.New("must be an absolute URL")
	}
	if u.Scheme != "https" {
		return errors.New("must use https")
	}
	return nil
}

// BeforeSave fills claim defaults and stores literal header values
// encrypted (an error without TYK_AI_SECRET_KEY); references are stored
// as written. The caller's map is not changed.
func (i *TokenIssuer) BeforeSave(*gorm.DB) error {
	i.ApplyDefaults()
	if len(i.RequestHeaders) == 0 {
		return nil
	}
	enc := make(map[string]string, len(i.RequestHeaders))
	for k, v := range i.RequestHeaders {
		if !secrets.IsReference(v) {
			var err error
			if v, err = encryptAtRest(v); err != nil {
				return fmt.Errorf("token issuer header %q: %w", k, err)
			}
		}
		enc[k] = v
	}
	i.RequestHeaders = enc
	return nil
}

// AfterSave puts the header values back in plaintext and keeps the
// issuer's secret_references rows current (issuer URL, JWKS URI and
// header values), so a referenced secret cannot be deleted or moved.
func (i *TokenIssuer) AfterSave(tx *gorm.DB) error {
	i.decryptHeaders()
	if i.ID == 0 || !secretReferenceIndexAvailable(tx) {
		return nil
	}
	var fresh TokenIssuer
	if err := tx.Session(&gorm.Session{NewDB: true}).
		Select("id", "name", "issuer_url", "jwks_uri", "request_headers").
		First(&fresh, i.ID).Error; err != nil {
		return err
	}
	return syncSecretReferences(tx, SecretRefObjectTokenIssuer, fresh.ID, fresh.Name, tokenIssuerSecretValues(&fresh))
}

// BeforeUpdate notes the stored issuer URL, subject claim and adapter, so
// AfterUpdate sees whether the update changed what the issuer's subject
// ids mean.
func (i *TokenIssuer) BeforeUpdate(tx *gorm.DB) error {
	i.UserLinksDropped, i.linkFieldsBefore = 0, nil
	if i.ID == 0 {
		return nil
	}
	f, err := issuerLinkFields(tx, i.ID)
	if err != nil {
		return err
	}
	i.linkFieldsBefore = f
	return nil
}

// AfterUpdate drops the user links of the issuer's subjects, in the
// update's transaction, when the update changed the issuer URL (the
// literal or the $SECRET/ reference as written), the subject claim or the
// adapter: a subject id then names someone else, so an old link would hand
// that person the linked user. UserLinksDropped says how many went. A
// referenced value that changes behind an unchanged reference is caught at
// lookup instead (UserExternalIdentity.MatchesLinkKey).
func (i *TokenIssuer) AfterUpdate(tx *gorm.DB) error {
	before := i.linkFieldsBefore
	i.linkFieldsBefore = nil
	if before == nil {
		return nil
	}
	after, err := issuerLinkFields(tx, i.ID)
	if err != nil || after == nil || *after == *before {
		return err
	}
	n, err := dropIssuerExternalIdentities(tx.Session(&gorm.Session{NewDB: true}), i.ID)
	if err != nil {
		return err
	}
	i.UserLinksDropped = n
	if n > 0 {
		logger.Warnf("Token issuer %d: its issuer URL, subject claim or adapter changed; dropped %d user link(s) of its subjects", i.ID, n)
	}
	return nil
}

// issuerLinkFields reads an issuer's stored issuer URL, subject claim and
// adapter (nil when there is no such row).
func issuerLinkFields(tx *gorm.DB, id uint) (*[3]string, error) {
	var stored TokenIssuer
	err := tx.Session(&gorm.Session{NewDB: true}).
		Select("id", "issuer_url", "subject_claim", "adapter").
		Take(&stored, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &[3]string{stored.IssuerURL, stored.SubjectClaim, stored.Adapter}, nil
}

// AfterDelete drops the issuer's secret references and the user links of
// its subjects (an issuer created later never inherits them).
func (i *TokenIssuer) AfterDelete(tx *gorm.DB) error {
	if i.ID == 0 {
		return nil
	}
	if err := DeleteIssuerExternalIdentities(tx, i.ID); err != nil {
		return err
	}
	return clearSecretReferences(tx, SecretRefObjectTokenIssuer, i.ID)
}

// AfterFind decrypts the header values. One that does not decrypt (no
// key, another key) reads as secrets.RefusedCredential, never its
// ciphertext.
func (i *TokenIssuer) AfterFind(*gorm.DB) error {
	i.decryptHeaders()
	return nil
}

func (i *TokenIssuer) decryptHeaders() {
	if len(i.RequestHeaders) == 0 {
		return
	}
	dec := make(map[string]string, len(i.RequestHeaders))
	for k, v := range i.RequestHeaders {
		if strings.HasPrefix(v, encryptedPrefix) {
			if v = secrets.DecryptValue(v); v == secrets.RefusedCredential {
				logger.Errorf("token issuer %q: the stored value of request header %q does not decrypt with TYK_AI_SECRET_KEY (unset or changed); it is refused until it is set again", i.Slug, k)
				v = secrets.RefusedCredential
			}
		}
		dec[k] = v
	}
	i.RequestHeaders = dec
}

// tokenIssuerSecretValues lists every issuer field that may hold a
// $SECRET/ reference.
func tokenIssuerSecretValues(i *TokenIssuer) []string {
	values := []string{i.IssuerURL, i.JWKSURI}
	for _, v := range i.RequestHeaders {
		values = append(values, v)
	}
	return values
}

// ListTokenIssuers lists every issuer by name.
func ListTokenIssuers(db *gorm.DB) ([]TokenIssuer, error) {
	var out []TokenIssuer
	err := db.Order("name, id").Find(&out).Error
	return out, err
}

// Token auth settings defaults and bounds.
const (
	DefaultTokenJWKSCacheTTLSeconds     = 3600
	DefaultTokenJWKSMaxStaleSeconds     = 86400
	DefaultTokenLeewaySeconds           = 30
	DefaultTokenProvisionTimeoutSeconds = 10
)

// tokenAuthSettingsRowID is the one row of token_auth_settings.
const tokenAuthSettingsRowID = 1

// TokenAuthSettings are the validation defaults and auto-provisioning
// settings, one row for every edge. No column defaults: gorm would write a
// default over an explicit 0 (a valid leeway) on create; the defaults live
// in DefaultTokenAuthSettings.
type TokenAuthSettings struct {
	ID        uint      `json:"-" gorm:"primaryKey;autoIncrement:false"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	JWKSCacheTTLSeconds int `json:"jwks_cache_ttl_seconds" gorm:"not null"`
	JWKSMaxStaleSeconds int `json:"jwks_max_stale_seconds" gorm:"not null"`
	TokenLeewaySeconds  int `json:"token_leeway_seconds" gorm:"not null"`

	AutoProvisionEnabled bool `json:"auto_provision_enabled" gorm:"not null"`
	// RequireApproval holds auto-provisioned Apps for an approver; a
	// mapping can override it.
	RequireApproval bool `json:"require_approval" gorm:"not null"`
	// SystemUserID owns auto-provisioned Apps.
	SystemUserID            *uint `json:"system_user_id"`
	ProvisionTimeoutSeconds int   `json:"provision_timeout_seconds" gorm:"not null"`
}

// TableName is the table's name; it holds one row.
func (TokenAuthSettings) TableName() string { return "token_auth_settings" }

// DefaultTokenAuthSettings are the settings before any are saved.
func DefaultTokenAuthSettings() TokenAuthSettings {
	return TokenAuthSettings{
		ID:                      tokenAuthSettingsRowID,
		JWKSCacheTTLSeconds:     DefaultTokenJWKSCacheTTLSeconds,
		JWKSMaxStaleSeconds:     DefaultTokenJWKSMaxStaleSeconds,
		TokenLeewaySeconds:      DefaultTokenLeewaySeconds,
		ProvisionTimeoutSeconds: DefaultTokenProvisionTimeoutSeconds,
	}
}

// Validate checks the ranges, and that auto-provisioning has a system
// user. (That it also has a template mapping is checked by the service,
// which reads the mappings.)
func (s *TokenAuthSettings) Validate() error {
	switch {
	case s.JWKSCacheTTLSeconds < 60 || s.JWKSCacheTTLSeconds > 86400:
		return errors.New("jwks_cache_ttl_seconds must be between 60 and 86400")
	case s.JWKSMaxStaleSeconds < 60:
		return errors.New("jwks_max_stale_seconds must be at least 60")
	case s.TokenLeewaySeconds < 0 || s.TokenLeewaySeconds > 300:
		return errors.New("token_leeway_seconds must be between 0 and 300")
	case s.ProvisionTimeoutSeconds < 3 || s.ProvisionTimeoutSeconds > 30:
		return errors.New("provision_timeout_seconds must be between 3 and 30")
	case s.AutoProvisionEnabled && (s.SystemUserID == nil || *s.SystemUserID == 0):
		return errors.New("auto-provisioning needs a system user")
	}
	return nil
}

// GetTokenAuthSettings loads the settings, or the defaults when none are
// saved.
func GetTokenAuthSettings(db *gorm.DB) (TokenAuthSettings, error) {
	var s TokenAuthSettings
	err := db.First(&s, tokenAuthSettingsRowID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return DefaultTokenAuthSettings(), nil
	}
	return s, err
}

// SaveTokenAuthSettings writes the one settings row.
func SaveTokenAuthSettings(db *gorm.DB, s *TokenAuthSettings) error {
	s.ID = tokenAuthSettingsRowID
	return db.Save(s).Error
}

// TokenAuthTemplateMapping maps a permission in a token to a template App:
// an unbound client holding the permission is provisioned an App cloned
// from the template (auto-provisioning).
type TokenAuthTemplateMapping struct {
	ID        uint      `json:"id" gorm:"primaryKey"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	PermissionTag string `json:"permission_tag" gorm:"size:255;not null;uniqueIndex"`
	TemplateAppID uint   `json:"template_app_id" gorm:"not null;index"`
	Description   string `json:"description" gorm:"type:text"`
	// RequireApproval overrides TokenAuthSettings.RequireApproval for Apps
	// provisioned through this mapping; nil follows it. A project mapping
	// is always stored true (its clients always await approval).
	RequireApproval *bool `json:"require_approval"`
	// ProjectID, when set, makes an unknown client matching this mapping
	// join that project as an agent member awaiting approval (Enterprise,
	// znqr.15) instead of getting an App cloned from the template.
	ProjectID *uint `json:"project_id,omitempty" gorm:"index"`
}

// TableName is the table's name.
func (TokenAuthTemplateMapping) TableName() string { return "token_auth_template_mappings" }

// ListTokenAuthTemplateMappings lists every mapping by permission tag.
func ListTokenAuthTemplateMappings(db *gorm.DB) ([]TokenAuthTemplateMapping, error) {
	var out []TokenAuthTemplateMapping
	err := db.Order("permission_tag, id").Find(&out).Error
	return out, err
}

// App token binding approval states.
const (
	TokenBindingApproved = "approved"
	TokenBindingPending  = "pending"
	TokenBindingRejected = "rejected"
)

// TokenBindingOriginWAG is the AppTokenBinding.Origin of a client that was
// provisioned from a Workload Authorization Grant.
const TokenBindingOriginWAG = "wag"

// AppTokenBinding is one identity binding of an App: something a caller
// presents that resolves to the App. Kind says what (AppBindingKinds); an
// issuer's client (tenant and client id claims) is the original kind,
// token_client. An App may hold several bindings, but at most one
// token_client binding (idx_app_token_bindings_one_client); the unique
// index on kind, issuer, tenant and value lets a binding resolve to one App
// only. Deleted with its App (App.Delete).
type AppTokenBinding struct {
	ID        uint      `json:"id" gorm:"primaryKey"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	AppID    uint   `json:"app_id" gorm:"not null;index:idx_app_token_bindings_app"`
	Kind     string `json:"kind" gorm:"size:32;not null;default:'token_client';uniqueIndex:idx_app_token_bindings_kind_value,priority:1"`
	IssuerID uint   `json:"issuer_id" gorm:"not null;default:0;uniqueIndex:idx_app_token_bindings_kind_value,priority:2"`
	TenantID string `json:"tenant_id" gorm:"size:255;not null;default:'';uniqueIndex:idx_app_token_bindings_kind_value,priority:3"`
	// ClientID is the bound value: the client id of a token_client, the
	// subject of a token_subject, the agent object id of an entra_agent,
	// the credential id of a key, the OAuth client id of an oauth_client,
	// the client metadata URL of a cimd, the SPIFFE ID of a spiffe.
	ClientID string `json:"client_id" gorm:"size:255;not null;uniqueIndex:idx_app_token_bindings_kind_value,priority:4"`

	// A pending spiffe binding is approved only by
	// services.ApproveSPIFFEBindings, which needs an administrator: never
	// set it approved elsewhere. (Apart from the field's comment, which is
	// API documentation.)

	// ApprovalStatus is approved, pending (an auto-provisioned App
	// waiting for an approver) or rejected (an auto-provisioned agent
	// member, or an agent of origin wag, that an approver refused: its App
	// is revoked and the binding kept, so the client is refused and not
	// provisioned again).
	ApprovalStatus string `json:"approval_status" gorm:"size:16;not null"`
	// Provisioning record of an auto-provisioned App: the token's
	// permissions and the template mappings it matched.
	ProvisionedPermissions []string `json:"provisioned_permissions" gorm:"serializer:json"`
	ProvisionedTemplateIDs []uint   `json:"provisioned_template_ids" gorm:"serializer:json"`
	AutoProvisioned        bool     `json:"auto_provisioned" gorm:"not null"`
	// Origin is how the client first asked: "" for a bearer token at an
	// edge or a binding set by hand, wag for a Workload Authorization Grant.
	// A pending wag binding is only ever approved by an administrator
	// (services.RequireWAGApprover).
	Origin string `json:"origin" gorm:"size:16;not null;default:''"`
}

// TableName is the table's name.
func (AppTokenBinding) TableName() string { return "app_token_bindings" }

// GetAppTokenBinding loads an App's token_client binding
// (gorm.ErrRecordNotFound when it has none).
func GetAppTokenBinding(db *gorm.DB, appID uint) (*AppTokenBinding, error) {
	var b AppTokenBinding
	if err := db.Where("app_id = ? AND kind = ?", appID, AppBindingTokenClient).First(&b).Error; err != nil {
		return nil, err
	}
	return &b, nil
}

// DeleteAppTokenBinding deletes an App's token_client binding, if any.
func DeleteAppTokenBinding(db *gorm.DB, appID uint) error {
	return db.Where("app_id = ? AND kind = ?", appID, AppBindingTokenClient).Delete(&AppTokenBinding{}).Error
}

// DeleteAppBindings deletes all of an App's identity bindings.
func DeleteAppBindings(db *gorm.DB, appID uint) error {
	return db.Where("app_id = ?", appID).Delete(&AppTokenBinding{}).Error
}

// EndpointTypeLLM is an LLM in EndpointTokenAuth.ObjectType; the other
// endpoint kinds are EndpointTypes.
const EndpointTypeLLM = "llm"

// TokenAuthEndpointTypes lists the endpoint kinds token auth attaches to.
var TokenAuthEndpointTypes = append([]string{EndpointTypeLLM}, EndpointTypes...)

// EndpointTokenAuth turns token auth on for one endpoint. Rows are
// hard-deleted with their endpoint (DeleteEndpointTokenAuth).
type EndpointTokenAuth struct {
	ObjectType string    `json:"object_type" gorm:"primaryKey;size:32"`
	ObjectID   uint      `json:"object_id" gorm:"primaryKey;autoIncrement:false"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`

	Enabled bool `json:"enabled" gorm:"not null"`
	// IssuerIDs are the accepted issuers; empty accepts every enabled one
	// and every enabled SPIFFE trust domain.
	IssuerIDs []uint `json:"issuer_ids" gorm:"serializer:json"`
	// AllowAppKeys also accepts the App key credential; off, as on an
	// endpoint with auth plugins, app keys are refused.
	AllowAppKeys bool `json:"allow_app_keys" gorm:"not null"`
}

// TableName is the table's name.
func (EndpointTokenAuth) TableName() string { return "endpoint_token_auths" }

// GetEndpointTokenAuth loads an endpoint's row (gorm.ErrRecordNotFound
// when it has none: token auth is off).
func GetEndpointTokenAuth(db *gorm.DB, objectType string, objectID uint) (*EndpointTokenAuth, error) {
	var e EndpointTokenAuth
	if err := db.Where("object_type = ? AND object_id = ?", objectType, objectID).First(&e).Error; err != nil {
		return nil, err
	}
	return &e, nil
}

// EndpointKey names an endpoint ("llm/3") in a set of endpoints.
func EndpointKey(objectType string, objectID uint) string {
	return objectType + "/" + strconv.FormatUint(uint64(objectID), 10)
}

// ListEndpointTokenAuth lists every row by endpoint (the configuration
// snapshot reads them in one query).
func ListEndpointTokenAuth(db *gorm.DB) ([]EndpointTokenAuth, error) {
	var out []EndpointTokenAuth
	err := db.Order("object_type, object_id").Find(&out).Error
	return out, err
}

// SaveEndpointTokenAuth creates or replaces an endpoint's row.
func SaveEndpointTokenAuth(db *gorm.DB, e *EndpointTokenAuth) error {
	return db.Save(e).Error
}

// DeleteEndpointTokenAuth removes an endpoint's row. The endpoint's delete
// calls it.
func DeleteEndpointTokenAuth(db *gorm.DB, objectType string, objectID uint) error {
	return db.Where("object_type = ? AND object_id = ?", objectType, objectID).
		Delete(&EndpointTokenAuth{}).Error
}

// BackfillTokenIssuerAudienceWaiver sets AllowAnyAudience on issuers stored
// without an audience (E-L1). An audience is now required unless the waiver
// is set, and before 2.4.0 an issuer without one accepted any audience, so
// this keeps every existing issuer behaving as before. Validate refuses an
// issuer with neither, so only rows from older builds match. It runs on
// every start and touches only those rows.
func BackfillTokenIssuerAudienceWaiver(db *gorm.DB) error {
	return db.Model(&TokenIssuer{}).
		Where("(audience IS NULL OR TRIM(audience) = '') AND allow_any_audience = ?", false).
		UpdateColumn("allow_any_audience", true).Error
}
