package models

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/secrets"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// How a user's external identity was linked (UserExternalIdentity.Source).
const (
	// ExternalIdentityLinkedByAdmin: an administrator linked it.
	ExternalIdentityLinkedByAdmin = "admin"
	// ExternalIdentityLinkedByJIT: just-in-time provisioning created the
	// user for it on its first request.
	ExternalIdentityLinkedByJIT = "jit"
)

// UserExternalIdentity links a verified token subject to a Studio user
// (identity contract R12): the subject id the issuer's adapter yields (sub,
// or oid for Entra) under one token issuer. A subject resolves to at most
// one user (the unique index on issuer and subject); a user may hold
// subjects of several issuers. The email is never the key, and a client id
// is never linked. Rows go with their user (DeleteUser) and their issuer
// (TokenIssuer.AfterDelete), and an edit of the issuer's URL, subject claim
// or adapter drops them (TokenIssuer.AfterUpdate). IssuerKey pins the link
// to the issuer as it was when linked (TokenIssuer.LinkKey): a link whose
// key no longer matches the issuer's (a $SECRET/ issuer URL whose value
// changed) resolves to no user.
type UserExternalIdentity struct {
	ID        uint      `json:"id" gorm:"primaryKey"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	UserID   uint   `json:"user_id" gorm:"not null;index"`
	IssuerID uint   `json:"issuer_id" gorm:"not null;uniqueIndex:idx_user_external_identities_subject,priority:1"`
	Subject  string `json:"subject" gorm:"size:255;not null;uniqueIndex:idx_user_external_identities_subject,priority:2"`
	// Source is ExternalIdentityLinkedByAdmin or ExternalIdentityLinkedByJIT.
	Source string `json:"source" gorm:"size:16;not null"`
	// IssuerKey is the issuer's LinkKey when the link was made.
	IssuerKey string `json:"-" gorm:"size:64;not null;default:''"`
}

// TableName is the table's name.
func (UserExternalIdentity) TableName() string { return "user_external_identities" }

// FindExternalIdentity loads the link of an issuer's subject
// (gorm.ErrRecordNotFound when it has none).
func FindExternalIdentity(db *gorm.DB, issuerID uint, subject string) (*UserExternalIdentity, error) {
	var e UserExternalIdentity
	if err := db.Where("issuer_id = ? AND subject = ?", issuerID, subject).First(&e).Error; err != nil {
		return nil, err
	}
	return &e, nil
}

// ListUserExternalIdentities lists a user's links by issuer and subject.
func ListUserExternalIdentities(db *gorm.DB, userID uint) ([]UserExternalIdentity, error) {
	out := []UserExternalIdentity{}
	err := db.Where("user_id = ?", userID).Order("issuer_id, subject, id").Find(&out).Error
	return out, err
}

// DeleteUserExternalIdentities deletes all of a user's links.
func DeleteUserExternalIdentities(db *gorm.DB, userID uint) error {
	return db.Where("user_id = ?", userID).Delete(&UserExternalIdentity{}).Error
}

// DeleteIssuerExternalIdentities deletes all the links of an issuer's
// subjects.
func DeleteIssuerExternalIdentities(db *gorm.DB, issuerID uint) error {
	_, err := dropIssuerExternalIdentities(db, issuerID)
	return err
}

func dropIssuerExternalIdentities(db *gorm.DB, issuerID uint) (int64, error) {
	res := db.Where("issuer_id = ?", issuerID).Delete(&UserExternalIdentity{})
	return res.RowsAffected, res.Error
}

// LinkKey identifies what the issuer's subject ids mean: a SHA-256 of the
// resolved issuer URL (the iss its tokens are verified against), the
// subject claim and the adapter. A link made under another key names a
// subject of another issuer and resolves to no user. It is empty when the
// issuer URL does not resolve; such an issuer cannot be linked to.
func (i *TokenIssuer) LinkKey() string {
	return TokenIssuerLinkKey(secrets.ResolveRef(i.IssuerURL), i.SubjectClaim, i.Adapter)
}

// TokenIssuerLinkKey is TokenIssuer.LinkKey of an issuer whose URL is
// already resolved: an edge computes it from the issuer configuration it
// verifies tokens against (TokenIssuerConfig), to match the links it is
// sent. A blank subject claim or adapter is the default one.
func TokenIssuerLinkKey(issuerURL, subjectClaim, adapter string) string {
	iss := strings.TrimSpace(issuerURL)
	if iss == "" || secrets.IsReference(iss) {
		return ""
	}
	c := TokenIssuer{SubjectClaim: subjectClaim, Adapter: adapter}
	c.ApplyDefaults()
	sum := sha256.Sum256([]byte(iss + "\x00" + c.SubjectClaim + "\x00" + c.Adapter))
	return hex.EncodeToString(sum[:])
}

// MatchesLinkKey reports whether the link was made under the issuer's
// current key (TokenIssuer.LinkKey). An empty key never matches.
func (e *UserExternalIdentity) MatchesLinkKey(issuer *TokenIssuer) bool {
	key := issuer.LinkKey()
	return key != "" && e.IssuerKey == key
}
