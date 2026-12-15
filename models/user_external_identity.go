package models

import (
	"time"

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
// (TokenIssuer.AfterDelete).
type UserExternalIdentity struct {
	ID        uint      `json:"id" gorm:"primaryKey"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	UserID   uint   `json:"user_id" gorm:"not null;index"`
	IssuerID uint   `json:"issuer_id" gorm:"not null;uniqueIndex:idx_user_external_identities_subject,priority:1"`
	Subject  string `json:"subject" gorm:"size:255;not null;uniqueIndex:idx_user_external_identities_subject,priority:2"`
	// Source is ExternalIdentityLinkedByAdmin or ExternalIdentityLinkedByJIT.
	Source string `json:"source" gorm:"size:16;not null"`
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
	return db.Where("issuer_id = ?", issuerID).Delete(&UserExternalIdentity{}).Error
}
