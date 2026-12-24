package models

import (
	"errors"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ErrAssertionReplayed is returned by ConsumeClientAssertionJTI for a jti
// already used by the same client.
var ErrAssertionReplayed = errors.New("client assertion already used")

// OAuthClientAssertionJTI records a used private_key_jwt client assertion
// (znqr.40) until it expires, so its jti is accepted once across every
// replica: the unique index refuses a second insert.
type OAuthClientAssertionJTI struct {
	ID        uint      `gorm:"primaryKey"`
	ClientID  string    `gorm:"type:varchar(255);not null;uniqueIndex:idx_oauth_assertion_jti"`
	JTI       string    `gorm:"column:jti;type:varchar(255);not null;uniqueIndex:idx_oauth_assertion_jti"`
	ExpiresAt time.Time `gorm:"not null;index"`
	CreatedAt time.Time
}

// MaxAssertionJTILength is the jti column: a longer jti is refused.
const MaxAssertionJTILength = 255

// assertionJTIGrace is how long a record outlives its assertion. A replica
// whose clock runs ahead must not delete a record while another replica
// still accepts the assertion.
const assertionJTIGrace = 10 * time.Minute

// ConsumeClientAssertionJTI marks jti used by clientID until expiresAt. It
// returns ErrAssertionReplayed when the client used it already. Records
// that expired more than assertionJTIGrace ago are deleted first, so the
// table holds only recent assertions.
func ConsumeClientAssertionJTI(db *gorm.DB, clientID, jti string, expiresAt, now time.Time) error {
	if err := db.Where("expires_at < ?", now.Add(-assertionJTIGrace)).Delete(&OAuthClientAssertionJTI{}).Error; err != nil {
		return err
	}
	res := db.Create(&OAuthClientAssertionJTI{ClientID: clientID, JTI: jti, ExpiresAt: expiresAt})
	if res.Error == nil {
		return nil
	}
	var n int64
	if err := db.Model(&OAuthClientAssertionJTI{}).Where("client_id = ? AND jti = ?", clientID, jti).Count(&n).Error; err == nil && n > 0 {
		return ErrAssertionReplayed
	}
	return res.Error
}
