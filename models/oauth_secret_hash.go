package models

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// OAuthSecretHashPrefix marks an OAuth access token or authorization code
// stored as its SHA-256 hash rather than the value itself.
const OAuthSecretHashPrefix = "sha256:"

// HashOAuthSecret is what access_tokens.token and auth_codes.code hold for
// a token or code: "sha256:" and the hex SHA-256 of the value. The values
// are 256-bit random strings, so a plain hash is enough to make a leaked
// database row useless, and the edge already looks tokens up by the same
// hex digest. It always hashes, even a value that looks hashed: a stored
// "sha256:..." presented as a token must not match its own row.
func HashOAuthSecret(value string) string {
	sum := sha256.Sum256([]byte(value))
	return OAuthSecretHashPrefix + hex.EncodeToString(sum[:])
}

// HashOAuthSecretsAtRest converts rows written before tokens and codes were
// stored hashed: every access token still holding its value is replaced by
// its hash, and every authorization code still holding its value is
// deleted (codes live minutes; the client signs in again). Rows already
// hashed are skipped, so it is safe to run on every start and on several
// replicas at once.
func HashOAuthSecretsAtRest(db *gorm.DB) error {
	if err := db.Unscoped().Where("code NOT LIKE ?", OAuthSecretHashPrefix+"%").
		Delete(&AuthCode{}).Error; err != nil {
		return err
	}

	type row struct {
		ID    uint
		Token string
	}
	for {
		var rows []row
		if err := db.Model(&AccessToken{}).Unscoped().Select("id", "token").
			Where("token NOT LIKE ?", OAuthSecretHashPrefix+"%").
			Order("id").Limit(500).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		for _, r := range rows {
			// Conditional on the old value: a replica that got there first
			// has already written the same hash.
			if err := db.Model(&AccessToken{}).Unscoped().
				Where("id = ? AND token = ?", r.ID, r.Token).
				UpdateColumn("token", HashOAuthSecret(r.Token)).Error; err != nil {
				return err
			}
		}
	}
}
