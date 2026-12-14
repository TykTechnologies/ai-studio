package models

import (
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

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

// SelfRegistered reports whether the client registered itself through open
// dynamic registration (/oauth/register_client), which stores no owner: its
// name and redirect URIs are whatever it chose. A client Studio provisions
// has an owner. The device grant is refused to self-registered clients.
func (c *OAuthClient) SelfRegistered() bool {
	return c.UserID == nil
}
