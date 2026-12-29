package models

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// AccessToken represents an OAuth 2.0 access token.
type AccessToken struct {
	gorm.Model
	Token     string    `gorm:"type:varchar(255);uniqueIndex;not null"` // The access token itself
	ClientID  string    `gorm:"type:varchar(255);not null"`
	UserID    uint      `gorm:"not null"`
	Scope     string    `gorm:"type:varchar(255)"`
	ExpiresAt time.Time `gorm:"not null"`
	// AppID is the app the user selected at consent. It is what the token is
	// authorised against: the gateway resolves this app and checks the requested
	// tool against app.Tools, exactly as the app-secret and API-key paths do.
	// Nullable so pre-existing rows migrate, but a token without it authorises
	// nothing - see the OAuth branch of proxy.CredentialValidator.
	AppID *uint `gorm:"column:app_id;index"`
	// FamilyID links the token to the refresh tokens issued with it from
	// one authorization code (RefreshToken.FamilyID), so a reused code or
	// refresh token revokes it. Empty for tokens issued before families.
	FamilyID string `gorm:"type:varchar(36);index"`
	// Grant is how the token was obtained: "" for the authorization code,
	// refresh and device grants (AppID is the App the user consented to,
	// and the user owns it), AccessTokenGrantIDJAG for an ID-JAG (AppID is
	// the Agent App bound to the client), AccessTokenGrantWAG for a WAG
	// (AppID is the Agent App bound to the grant's subject; UserID is the
	// App's owner, for bookkeeping only). Its column is grant_type: GRANT
	// is a reserved word in SQL.
	Grant string `gorm:"column:grant_type;type:varchar(32);not null;default:''"`
	// Identity is the identity an ID-JAG or WAG carried
	// (AccessTokenIdentity as JSON): an ID-JAG's subject and the actors of
	// its act claim (contract rules R5, R2), a WAG's agent and its binding.
	// Empty for the other grants.
	Identity string `gorm:"type:text;not null;default:''"`
	// SignInBinding is set on a token a sign-in client was issued.
	SignInBinding `gorm:"embedded"`
}

// AccessTokenGrantIDJAG: the token was issued for an ID-JAG (jwt-bearer
// grant).
const AccessTokenGrantIDJAG = "id_jag"

// AccessTokenGrantWAG: the token was issued for a Workload Authorization
// Grant (jwt-bearer grant without a client login). It names no user.
const AccessTokenGrantWAG = "wag"

// AccessTokenIdentity is AccessToken.Identity: the principals an ID-JAG or
// WAG carried, all verified when issued. PriorActors are most recent first.
// Binding is set for a WAG only.
type AccessTokenIdentity struct {
	Subject     *authidentity.Principal  `json:"subject,omitempty"`
	Actor       *authidentity.Principal  `json:"actor,omitempty"`
	PriorActors []authidentity.Principal `json:"prior_actors,omitempty"`
	Binding     *AccessTokenBinding      `json:"binding,omitempty"`
}

// WAGBinding returns the binding a WAG's token (AccessTokenGrantWAG) was
// issued through. A stored identity that does not decode, or names no
// binding, is an error, and the token is refused.
func (t *AccessToken) WAGBinding() (*AccessTokenBinding, error) {
	var id AccessTokenIdentity
	if err := json.Unmarshal([]byte(t.Identity), &id); err != nil {
		return nil, fmt.Errorf("the WAG token's identity does not decode: %w", err)
	}
	if id.Binding == nil {
		return nil, errors.New("the WAG token's identity names no binding")
	}
	return id.Binding, nil
}

// AccessTokenBinding is the key of the token_client binding
// (AppTokenBinding) that a WAG's token was issued through. The token is
// accepted only while that binding still leads to its App.
type AccessTokenBinding struct {
	IssuerID uint   `json:"issuer_id"`
	TenantID string `json:"tenant_id"`
	ClientID string `json:"client_id"`
}
