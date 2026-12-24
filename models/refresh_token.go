package models

import "time"

// RefreshToken is an OAuth 2.0 refresh token issued by the MCP OAuth token
// endpoint (C-H1, midsommar-clean-vhgj.15). Each use rotates it: the row is
// marked used and a new one is issued in the same family. Presenting a used
// token again revokes the whole family, and with it the access tokens of the
// family (AccessToken.FamilyID). Only the hash of the token is stored.
type RefreshToken struct {
	ID uint `gorm:"primaryKey"`
	// TokenHash is "sha256:<hex>" of the token.
	TokenHash string `gorm:"type:varchar(255);uniqueIndex;not null"`
	// FamilyID is shared by every access and refresh token issued from one
	// authorization code.
	FamilyID  string    `gorm:"type:varchar(36);not null;index"`
	ClientID  string    `gorm:"type:varchar(255);not null"`
	UserID    uint      `gorm:"not null"`
	AppID     *uint     `gorm:"column:app_id;index"`
	Scope     string    `gorm:"type:varchar(255)"`
	ExpiresAt time.Time `gorm:"not null"`
	// UsedAt is set when the token is exchanged (rotated).
	UsedAt *time.Time
	// RevokedAt is set when the family is revoked.
	RevokedAt *time.Time
	// SignInBinding is set on a token a sign-in client was issued. A
	// rotation keeps AgentType and ProjectID and re-reads the policy.
	SignInBinding `gorm:"embedded"`
	CreatedAt     time.Time
}

func (RefreshToken) TableName() string { return "refresh_tokens" }
