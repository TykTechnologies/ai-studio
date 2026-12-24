package database

// Token authentication (TAS-51). Token issuers and
// the settings are held in memory from the snapshot
// (services.InstalledTokenAuth); these tables keep what the request path
// reads.

// EndpointTypeLLM is an LLM in EndpointTokenAuth.ObjectType; the other
// endpoint kinds are the EndpointType* of EndpointAuthPlugin.
const EndpointTypeLLM = "llm"

// EndpointTokenAuth is an endpoint with token authentication on, from the
// snapshot. An endpoint without a row has it off.
type EndpointTokenAuth struct {
	ObjectType string `gorm:"primaryKey;size:32" json:"object_type"`
	ObjectID   uint   `gorm:"primaryKey;autoIncrement:false" json:"object_id"`
	// IssuerIDs are the accepted issuers; empty accepts every one,
	// and every SPIFFE trust domain.
	IssuerIDs []uint `gorm:"serializer:json" json:"issuer_ids"`
	// AllowAppKeys also accepts App keys (credentials that are not JWTs).
	AllowAppKeys bool `gorm:"not null" json:"allow_app_keys"`
}

func (EndpointTokenAuth) TableName() string { return "endpoint_token_auths" }

// TokenBinding is one entry of the token binding table the control plane
// sends on its stream (services.TokenBindingStore). It is stored so that a
// restarted edge refuses a revoked client from its first request, before
// the control plane answers.
type TokenBinding struct {
	IssuerID uint32 `gorm:"primaryKey;autoIncrement:false" json:"issuer_id"`
	TenantID string `gorm:"primaryKey;size:255" json:"tenant_id"`
	ClientID string `gorm:"primaryKey;size:255" json:"client_id"`
	// AppID is indexed for lookups by App. (The agent flags are stored with
	// the rows: TokenBindingStore.storeTable.)
	AppID uint32 `gorm:"not null;index" json:"app_id"`
	// Agent: the App is an agent (TokenBindingTable.agent_apps, TAS-84
	// znqr.25), so a restarted edge narrows its tokens acting for a user
	// before any snapshot arrives.
	Agent bool `gorm:"not null;default:false" json:"agent"`
	// AppOff: the App is not served, so the client is refused
	// (TokenBinding.app_off, znqr.428).
	AppOff bool `gorm:"not null;default:false" json:"app_off"`
}

func (TokenBinding) TableName() string { return "token_bindings" }

// TokenUserLink is one token user link the control plane sends with the
// binding table (TAS-84 znqr.27, services.TokenBindingStore): the Studio
// user a verified subject of an issuer is. Stored, like the binding table,
// so a restarted edge serves its users before the control plane answers,
// and keeps serving them while it is unreachable.
type TokenUserLink struct {
	IssuerID uint32 `gorm:"primaryKey;autoIncrement:false" json:"issuer_id"`
	Subject  string `gorm:"primaryKey;size:255" json:"subject"`
	// IssuerKey is the issuer's key when the subject was linked
	// (models.TokenIssuer.LinkKey); the link resolves only while the
	// installed issuer has the same key.
	IssuerKey        string `gorm:"size:64;not null;default:''" json:"issuer_key"`
	UserID           uint32 `gorm:"not null;index" json:"user_id"`
	DefaultProjectID uint32 `gorm:"not null;default:0" json:"default_project_id"`
	// HasMemberApp: the user has a project member App this edge may serve
	// (TokenUserLink.has_member_app, TAS-84 znqr.25).
	HasMemberApp bool `gorm:"not null;default:false" json:"has_member_app"`
	// Entitlements is the user's entitlements as JSON
	// (pkg/delegation.Entitlements); "" or one that does not decode
	// entitles to nothing.
	Entitlements string `gorm:"type:text;not null;default:''" json:"entitlements"`
	// EntitlementsSet: the control plane sent HasMemberApp and the
	// entitlements (TokenBindingTable.entitlements_set). False: one that
	// predates them, whose links are the users with a member App.
	EntitlementsSet bool `gorm:"not null;default:false" json:"entitlements_set"`
	// Groups is the last token the user's groups followed, as JSON
	// (services.UserGroups, TAS-84 znqr.312); "" when none has.
	Groups string `gorm:"type:text;not null;default:''" json:"groups"`
	// Disabled: the user is disabled (TokenUserLink.disabled, znqr.427).
	Disabled bool `gorm:"not null;default:false" json:"disabled"`
}

func (TokenUserLink) TableName() string { return "token_user_links" }
