package models

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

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

// EdgeTokenPrefix starts every edge token, so the hub can tell one from the
// legacy shared GRPC_AUTH_TOKEN.
const EdgeTokenPrefix = "edg_"

// ErrEdgeTokenInvalid: no live edge token matches (unknown, malformed or
// revoked).
var ErrEdgeTokenInvalid = errors.New("invalid edge token")

// NewEdgeToken creates a token for namespace and returns it with its row.
// The token is shown once: only its lookup hash is stored.
func NewEdgeToken(db *gorm.DB, namespace, name string, createdBy uint) (string, *EdgeToken, error) {
	idBytes := make([]byte, 8)
	secret := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return "", nil, err
	}
	if _, err := rand.Read(secret); err != nil {
		return "", nil, err
	}
	id := hex.EncodeToString(idBytes)
	token := EdgeTokenPrefix + id + "_" + hex.EncodeToString(secret)
	row := &EdgeToken{
		ID:        id,
		Namespace: CanonicalNamespace(namespace),
		Name:      name,
		TokenHash: secrets.LookupHash(token),
		Prefix:    token[:len(EdgeTokenPrefix)+len(id)],
		CreatedBy: createdBy,
	}
	if err := db.Create(row).Error; err != nil {
		return "", nil, err
	}
	return token, row, nil
}

// LookupEdgeToken returns the live (not revoked) row for token, or
// ErrEdgeTokenInvalid. The row must be the one the token names by its id
// part as well as by hash.
func LookupEdgeToken(db *gorm.DB, token string) (*EdgeToken, error) {
	rest, ok := strings.CutPrefix(token, EdgeTokenPrefix)
	if !ok {
		return nil, ErrEdgeTokenInvalid
	}
	id, _, ok := strings.Cut(rest, "_")
	if !ok || id == "" {
		return nil, ErrEdgeTokenInvalid
	}
	var row EdgeToken
	err := db.Where("id = ? AND token_hash = ?", id, secrets.LookupHash(token)).Take(&row).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		return nil, ErrEdgeTokenInvalid
	case err != nil:
		return nil, err
	case row.RevokedAt != nil:
		return nil, ErrEdgeTokenInvalid
	}
	return &row, nil
}

// EdgeTokenLive reports whether the token with this ID exists and is not
// revoked (the per-heartbeat check of a connected edge).
func EdgeTokenLive(db *gorm.DB, id string) (bool, error) {
	var n int64
	err := db.Model(&EdgeToken{}).Where("id = ? AND revoked_at IS NULL", id).Count(&n).Error
	return n > 0, err
}

// edgeTokenUsedEvery bounds how often a token's last_used_at is written.
const edgeTokenUsedEvery = 5 * time.Minute

// TouchEdgeToken records that the token was used, at most once every
// edgeTokenUsedEvery.
func TouchEdgeToken(db *gorm.DB, id string) error {
	now := time.Now()
	return db.Model(&EdgeToken{}).
		Where("id = ? AND (last_used_at IS NULL OR last_used_at < ?)", id, now.Add(-edgeTokenUsedEvery)).
		UpdateColumn("last_used_at", now).Error
}

// ListEdgeTokens returns the tokens of namespace (all namespaces when it is
// empty), newest first, revoked ones included.
func ListEdgeTokens(db *gorm.DB, namespace string) ([]EdgeToken, error) {
	q := db.Order("created_at DESC")
	if namespace != "" {
		q = q.Where("namespace = ?", CanonicalNamespace(namespace))
	}
	var rows []EdgeToken
	return rows, q.Find(&rows).Error
}

// ErrEdgeTokenNotFound: no edge token has this ID.
var ErrEdgeTokenNotFound = errors.New("edge token not found")

// RevokeEdgeToken revokes the token with this ID and returns its row. A
// token already revoked keeps its first revocation time. An edge connected
// with it is dropped at its next heartbeat (EdgeTokenLive).
func RevokeEdgeToken(db *gorm.DB, id string) (*EdgeToken, error) {
	if err := db.Model(&EdgeToken{}).
		Where("id = ? AND revoked_at IS NULL", id).
		UpdateColumn("revoked_at", time.Now()).Error; err != nil {
		return nil, err
	}
	var row EdgeToken
	if err := db.Where("id = ?", id).Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrEdgeTokenNotFound
		}
		return nil, err
	}
	return &row, nil
}
