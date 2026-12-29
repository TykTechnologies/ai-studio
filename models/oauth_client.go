package models

import (
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// WAGClientIDPrefix starts the client id of the internal clients that the
// tokens of Workload Authorization Grants belong to, one for each token issuer
// (services.WAGClientID). Nobody registers or logs in as one, and none can be
// bound to an App (NormalizeAppBinding).
const WAGClientIDPrefix = "wag-issuer-"

// OAuthClient represents an OAuth 2.0 client application.
type OAuthClient struct {
	gorm.Model
	ClientID     string `gorm:"type:varchar(255);uniqueIndex;not null"`
	ClientSecret string `gorm:"type:varchar(255);not null"` // Store hashed
	ClientName   string `gorm:"type:varchar(255);not null"`
	RedirectURIs string `gorm:"type:text;not null"` // Comma-separated or JSON array
	UserID       *uint  `gorm:"index"`               // Foreign key to users table, nullable for system clients
	User         User   // GORM association
	Scope        string `gorm:"type:varchar(255)"` // Space-separated scopes
	// TokenEndpointAuthMethod is the method the client registered (RFC
	// 7591): client_secret_post, client_secret_basic or none. The token
	// endpoint accepts only that one. Empty on a client registered before
	// 2.4, which may use either secret method (or none without a secret).
	TokenEndpointAuthMethod string `gorm:"type:varchar(32);not null;default:''"`
	// GrantTypes is the space-separated grant types the client registered
	// (authorization_code, refresh_token). Empty on a client registered
	// before 2.4, which may use both.
	GrantTypes string `gorm:"type:varchar(255);not null;default:''"`
	// SelfRegistered says the client registered itself through open
	// dynamic registration (/oauth/register_client): its name and redirect
	// URIs are whatever it chose. The device grant is refused to it.
	// CreateClientWithAuthMethod sets it for a client without an owner;
	// clients written before 2.4 were backfilled the same way.
	SelfRegistered bool `gorm:"not null;default:false"`
	// AgentType is set on a sign-in client (sign_in_client.go): the agent
	// type its tokens are bound to. Empty on any other client.
	AgentType string `gorm:"type:varchar(64);not null;default:''"`
	// TokenTTLSeconds is the access token lifetime of a sign-in client;
	// 0 is DefaultSignInTokenTTLSeconds. Other clients ignore it.
	TokenTTLSeconds int `gorm:"not null;default:0"`
	// DefaultProjectID is the project a sign-in is bound to when the user
	// is a member of it (Enterprise). Nil: the user's only project, else
	// the user chooses.
	DefaultProjectID *uint `gorm:"column:default_project_id"`
	// JWKS and JWKSURI are the keys a private_key_jwt client's metadata
	// document published (Client ID Metadata Document, znqr.40): the
	// inline jwks, or the jwks_uri. Empty on any other client.
	JWKS    string `gorm:"column:jwks;type:text;not null;default:''"`
	JWKSURI string `gorm:"column:jwks_uri;type:varchar(2048);not null;default:''"`
}

// IsSignInClient reports whether the client is a seeded sign-in client.
func (c *OAuthClient) IsSignInClient() bool {
	return c.AgentType != ""
}

// AccessTokenTTL is the access token lifetime of a sign-in client.
func (c *OAuthClient) AccessTokenTTL() time.Duration {
	if c.TokenTTLSeconds > 0 {
		return time.Duration(c.TokenTTLSeconds) * time.Second
	}
	return DefaultSignInTokenTTLSeconds * time.Second
}

// OAuthGrantTypesDefault is what a client that names no grant types
// registers: both grants the token endpoint offers.
var OAuthGrantTypesDefault = []string{"authorization_code", "refresh_token"}

// AllowsGrantType reports whether the client registered grantType. A
// client registered before 2.4 (no grant types stored) may use the
// defaults.
func (c *OAuthClient) AllowsGrantType(grantType string) bool {
	registered := strings.Fields(c.GrantTypes)
	if len(registered) == 0 {
		registered = OAuthGrantTypesDefault
	}
	return slices.Contains(registered, grantType)
}
