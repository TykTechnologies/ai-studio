package models

import (
	"errors"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// PolicyPack is a managed policy for coding agents, published as immutable
// versions. ID is the identity contract's managed policy id
// (authidentity.ManagedPolicy.ID). AgentPolicyAssignment binds one version
// to a project, an agent type or both.
type PolicyPack struct {
	ID          string `json:"id" gorm:"primaryKey;type:varchar(255)"`
	Name        string `json:"name" gorm:"type:varchar(255);not null"`
	Description string `json:"description" gorm:"type:text;not null;default:''"`
	// CurrentVersion is the PolicyPackVersion.Version in force, "" before
	// the first one is published. A rollback sets it to an earlier version.
	CurrentVersion string    `json:"current_version" gorm:"type:varchar(64);not null;default:''"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// TableName pins the table name.
func (PolicyPack) TableName() string { return "policy_packs" }

// PolicyPackVersion is one published version of a PolicyPack. Content is the
// policy as canonical JSON and Checksum the hex SHA-256 of it. A version is
// never changed once published (BeforeUpdate).
type PolicyPackVersion struct {
	ID          uint      `json:"id" gorm:"primaryKey"`
	PackID      string    `json:"pack_id" gorm:"type:varchar(255);not null;uniqueIndex:idx_policy_pack_versions_pack_version,priority:1"`
	Version     string    `json:"version" gorm:"type:varchar(64);not null;uniqueIndex:idx_policy_pack_versions_pack_version,priority:2"`
	Content     string    `json:"content" gorm:"type:text;not null"`
	Checksum    string    `json:"checksum" gorm:"type:varchar(128);not null"`
	PublishedBy uint      `json:"published_by" gorm:"not null"` // User.ID
	PublishedAt time.Time `json:"published_at" gorm:"not null"`
}

// TableName pins the table name.
func (PolicyPackVersion) TableName() string { return "policy_pack_versions" }

// PolicyChecksums returns the checksum of the policy pack version each binding
// names, by pack id and version. A version that does not exist has none.
func PolicyChecksums(db *gorm.DB, bindings ...SignInBinding) (map[[2]string]string, error) {
	wanted := map[[2]string]bool{}
	var packs []string
	for _, b := range bindings {
		if b.PolicyID != "" && b.PolicyVersion != "" && !wanted[[2]string{b.PolicyID, b.PolicyVersion}] {
			wanted[[2]string{b.PolicyID, b.PolicyVersion}] = true
			packs = append(packs, b.PolicyID)
		}
	}
	out := make(map[[2]string]string, len(wanted))
	slices.Sort(packs)
	for some := range slices.Chunk(slices.Compact(packs), 500) {
		var rows []PolicyPackVersion
		if err := db.Select("pack_id", "version", "checksum").Where("pack_id IN ?", some).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, v := range rows {
			if k := [2]string{v.PackID, v.Version}; wanted[k] {
				out[k] = v.Checksum
			}
		}
	}
	return out, nil
}

// ErrPolicyPackVersionImmutable is returned for an update of a published
// policy pack version.
var ErrPolicyPackVersionImmutable = errors.New("a published policy pack version cannot be changed; publish a new version")

// BeforeUpdate refuses every update.
func (*PolicyPackVersion) BeforeUpdate(*gorm.DB) error { return ErrPolicyPackVersionImmutable }
