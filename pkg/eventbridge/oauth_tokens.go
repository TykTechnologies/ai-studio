package eventbridge

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// OAuthTokensRevokedTopic is the DirDown event the control plane raises when
// it revokes MCP OAuth access tokens: the token family of a reused refresh
// token or authorization code (C-H1). An edge deletes the tokens it holds
// with these hashes, so a revoked token stops working there at once rather
// than at its expiry. Without the event (an edge that was disconnected) the
// next configuration snapshot, which no longer carries the tokens, does the
// same.
const OAuthTokensRevokedTopic = "oauth.tokens.revoked"

// OAuthTokensRevoked is the payload of an OAuthTokensRevokedTopic event:
// the revoked access tokens' SHA-256, lower case hex, as edges store them.
// An edge only ever deletes tokens on it, never adds or extends any.
type OAuthTokensRevoked struct {
	Hashes []string `json:"hashes"`
}

// ErrOAuthTokensRevokedBadHash is returned for a payload with a hash that
// is not a hex SHA-256.
var ErrOAuthTokensRevokedBadHash = errors.New("oauth.tokens.revoked event with a hash that is not a SHA-256")

// ParseOAuthTokensRevoked decodes an OAuthTokensRevokedTopic payload. A
// payload with no hashes, or with one that is not 64 hex characters, is
// refused.
func ParseOAuthTokensRevoked(payload json.RawMessage) (OAuthTokensRevoked, error) {
	var r OAuthTokensRevoked
	if err := json.Unmarshal(payload, &r); err != nil {
		return OAuthTokensRevoked{}, fmt.Errorf("decode oauth.tokens.revoked event: %w", err)
	}
	if len(r.Hashes) == 0 {
		return OAuthTokensRevoked{}, errors.New("oauth.tokens.revoked event without hashes")
	}
	for _, h := range r.Hashes {
		if b, err := hex.DecodeString(h); err != nil || len(b) != 32 {
			return OAuthTokensRevoked{}, ErrOAuthTokensRevokedBadHash
		}
	}
	return r, nil
}
