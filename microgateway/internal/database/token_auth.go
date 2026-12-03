package database

// Token authentication (TAS-51, features/TokenAuth.md). Token issuers and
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
	// IssuerIDs are the accepted issuers; empty accepts every one.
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
	AppID    uint32 `gorm:"not null" json:"app_id"`
}

func (TokenBinding) TableName() string { return "token_bindings" }
