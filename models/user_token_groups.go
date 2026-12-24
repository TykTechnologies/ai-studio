package models

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// UserTokenGroups is the last token a user's groups followed (identity
// contract R12, midsommar-clean-znqr.312): what its groups claim mapped to,
// its issuer and when it was issued. Edges get it with the user's token
// links. A token whose groups map to something else, or which another issuer
// signed, changes the user's groups unless it is older.
type UserTokenGroups struct {
	UserID uint `gorm:"primaryKey;autoIncrement:false"`
	// IssuerID is the token's issuer; 0 once another sign-in (SSO) has set
	// the user's groups: a token issued since then sets them again.
	IssuerID uint `gorm:"not null"`
	// Groups are the group ids the claim mapped to
	// (TokenIssuer.TokenUserGroups), before those that no longer exist, or
	// that no license seat allows, are left out.
	Groups []uint `gorm:"serializer:json;type:text;not null"`
	// IssuedAt is the token's iat, or the time of the other sign-in, in
	// Unix seconds.
	IssuedAt  int64 `gorm:"not null"`
	UpdatedAt time.Time
}

// TableName is the table's name.
func (UserTokenGroups) TableName() string { return "user_token_groups" }

// Same reports whether groups of issuer are the ones the user has already
// been given.
func (g *UserTokenGroups) Same(issuerID uint, groups []uint) bool {
	return g != nil && g.IssuerID != 0 && g.IssuerID == issuerID && slices.Equal(g.Groups, groups)
}

// FindUserTokenGroups returns the record of a user; nil when no token has
// set the user's groups.
func FindUserTokenGroups(db *gorm.DB, userID uint) (*UserTokenGroups, error) {
	var rows []UserTokenGroups
	if err := db.Where("user_id = ?", userID).Limit(1).Find(&rows).Error; err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

// RecordUserTokenGroups records g unless the user's record is of a newer
// token, and reports whether it did. It is one statement, which locks the
// row until db's transaction ends: of two tokens applied at the same time,
// on any replicas, the newer one's groups stay.
func RecordUserTokenGroups(db *gorm.DB, g UserTokenGroups) (bool, error) {
	if g.Groups == nil {
		g.Groups = []uint{}
	}
	res := db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"issuer_id", "groups", "issued_at", "updated_at"}),
		Where:     clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: "user_token_groups.issued_at <= excluded.issued_at"}}},
	}).Create(&g)
	return res.RowsAffected > 0, res.Error
}

// AdvanceUserTokenGroups notes that a token issued at issuedAt has the groups
// of g too, so an older one no longer changes them. It reports false, and
// changes nothing, when g is no longer the user's record.
func AdvanceUserTokenGroups(db *gorm.DB, g *UserTokenGroups, issuedAt int64) (bool, error) {
	groups, err := json.Marshal(g.Groups)
	if err != nil {
		return false, err
	}
	res := db.Model(&UserTokenGroups{}).
		Where("user_id = ? AND issuer_id = ? AND issued_at = ? AND issued_at < ?", g.UserID, g.IssuerID, g.IssuedAt, issuedAt).
		Where(clause.Eq{Column: clause.Column{Name: "groups"}, Value: string(groups)}).
		Update("issued_at", issuedAt)
	return res.RowsAffected > 0, res.Error
}

// tokenGroupsSkew is how far an identity provider's clock may be behind
// Studio's for a token issued right after an SSO login to count as newer.
const tokenGroupsSkew = 30 * time.Second

// clearUserTokenGroups notes that another sign-in sets the user's groups
// now, whether or not a token had set them: older tokens no longer change
// them, and a newer one does whatever groups it carries.
func clearUserTokenGroups(db *gorm.DB, userID uint) error {
	return db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "user_id"}},
		DoUpdates: append(clause.AssignmentColumns([]string{"issuer_id", "groups", "updated_at"}), clause.Assignment{
			Column: clause.Column{Name: "issued_at"},
			Value:  gorm.Expr("CASE WHEN user_token_groups.issued_at > excluded.issued_at THEN user_token_groups.issued_at ELSE excluded.issued_at END")}),
	}).Create(&UserTokenGroups{UserID: userID, Groups: []uint{}, IssuedAt: time.Now().Add(-tokenGroupsSkew).Unix()}).Error
}

// DeleteUserTokenGroups deletes a user's record.
func DeleteUserTokenGroups(db *gorm.DB, userID uint) error {
	return db.Where("user_id = ?", userID).Delete(&UserTokenGroups{}).Error
}
