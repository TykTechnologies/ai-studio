package models

import "time"

// EdgeToken is a namespace-bound credential an edge (Microgateway) presents
// to the hub's gRPC control server. The token's namespace, not anything the
// edge sends, decides which namespace the edge may register in and read
// (E-H4, midsommar-clean-vhgj.10). The token is edg_<id>_<random>; only its
// lookup hash is stored (secrets.LookupHash), never the token itself.
type EdgeToken struct {
	// ID is the <id> part of the token, so a presented token names its row.
	ID        string `gorm:"primaryKey;size:32" json:"id"`
	Namespace string `gorm:"size:255;not null;index:idx_edge_tokens_namespace" json:"namespace"`
	Name      string `gorm:"size:200;not null" json:"name"`
	// TokenHash is secrets.LookupHash of the whole token.
	TokenHash string `gorm:"size:128;not null;uniqueIndex:idx_edge_tokens_token_hash" json:"-"`
	// Prefix is the start of the token, to tell tokens apart in the UI.
	Prefix     string     `gorm:"size:32" json:"prefix"`
	CreatedBy  uint       `json:"created_by"`
	LastUsedAt *time.Time `json:"last_used_at"`
	// RevokedAt is set when an administrator revokes the token; a revoked
	// token authenticates nothing.
	RevokedAt *time.Time `json:"revoked_at"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

func (EdgeToken) TableName() string { return "edge_tokens" }
