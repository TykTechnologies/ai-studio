package models

import (
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// PolicyClient is what is known of the policy of one sign-in of a coding
// agent that gets its settings from Studio: which version its token was issued
// with, and which it was served. It is for the administrator's view only.
// Nothing decides access or a request's policy by it, and a failed write
// fails no sign-in and no fetch.
//
// It names a user, so it goes when the sign-in is revoked or expires, and
// with the user.
type PolicyClient struct {
	// FamilyID is the sign-in: AccessToken.FamilyID, RefreshToken.FamilyID.
	FamilyID  string `gorm:"primaryKey;type:varchar(36)"`
	UserID    uint   `gorm:"not null;index"`
	AgentType string `gorm:"type:varchar(64);not null"`
	ProjectID *uint  `gorm:"column:project_id"`

	// The policy the last token was issued with ("": none), and the first
	// of the tokens in a row that had it.
	AssignedPackID  string    `gorm:"type:varchar(255);not null;default:''"`
	AssignedVersion string    `gorm:"type:varchar(64);not null;default:''"`
	AssignedAt      time.Time `gorm:"not null"`
	TokenIssuedAt   time.Time `gorm:"not null"`
	TokenTTLSeconds int       `gorm:"column:token_ttl_seconds;not null"`

	// The policy the client was last served ("": told that there is none),
	// how, and when that was last confirmed, to policyConfirmInterval.
	// ServedAt nil is a client that never asked.
	ServedPackID  string `gorm:"type:varchar(255);not null;default:''"`
	ServedVersion string `gorm:"type:varchar(64);not null;default:''"`
	ServedVia     string `gorm:"type:varchar(32);not null;default:''"`
	ServedAt      *time.Time
	// ReportedETag is the If-None-Match of the client's last request. The
	// client says it, so it is only shown.
	ReportedETag string `gorm:"column:reported_etag;type:varchar(128);not null;default:''"`

	// BundleVersion is the policy version of the tool rules the client last
	// fetched, and LastUploadAt when it last sent decisions. NULL if never.
	BundleVersion *string `gorm:"type:varchar(64)"`
	LastUploadAt  *time.Time

	// ExpiresAt is when the sign-in ends unless it is renewed.
	ExpiresAt time.Time `gorm:"not null;index"`
}

// TableName pins the table name.
func (PolicyClient) TableName() string { return "policy_clients" }

// How a client is served its policy (PolicyClient.ServedVia).
const (
	PolicyViaManagedSettings = "managed_settings"
	PolicyViaPolicyHelper    = "policy_helper"
	PolicyViaConfigBundle    = "config_bundle"
)

// policyConfirmInterval is how often a fetch that changes nothing is
// written.
const policyConfirmInterval = 5 * time.Minute

const (
	// PolicyFetchInterval is how long a client in use can go without asking:
	// Claude Code asks every hour, and Codex keeps its copy for one.
	PolicyFetchInterval = time.Hour
	policyFetchGrace    = 15 * time.Minute
)

// PolicyFetchDeadline is how long after its policy changed a client in use, with
// tokens that live for ttl, can be without the new one.
func PolicyFetchDeadline(ttl time.Duration) time.Duration {
	return max(ttl, PolicyFetchInterval) + policyFetchGrace
}

// SavePolicyClientToken records that c's sign-in was issued a token, with
// the policy assigned then. What the client was served stays.
func SavePolicyClientToken(db *gorm.DB, c PolicyClient) error {
	c.AssignedAt, c.TokenIssuedAt, c.ExpiresAt = c.TokenIssuedAt.UTC(), c.TokenIssuedAt.UTC(), c.ExpiresAt.UTC()
	set := clause.AssignmentColumns([]string{"assigned_pack_id", "assigned_version", "token_issued_at", "token_ttl_seconds", "expires_at"})
	set = append(set, clause.Assignment{Column: clause.Column{Name: "assigned_at"}, Value: gorm.Expr(
		"CASE WHEN policy_clients.assigned_pack_id = excluded.assigned_pack_id AND policy_clients.assigned_version = excluded.assigned_version" +
			" THEN policy_clients.assigned_at ELSE excluded.assigned_at END")})
	return db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "family_id"}},
		DoUpdates: set,
		Where:     clause.Where{Exprs: []clause.Expression{gorm.Expr("policy_clients.token_issued_at <= excluded.token_issued_at")}},
	}).Create(&c).Error
}

// SavePolicyClientServed records what c's client was served at c.ServedAt.
// If that is what it was served before, it is written once per
// policyConfirmInterval. The rest of c is for a sign-in without a row.
func SavePolicyClientServed(db *gorm.DB, c PolicyClient) error {
	at := c.ServedAt.UTC()
	c.ServedAt = &at
	update := func() (bool, error) {
		res := db.Model(&PolicyClient{}).
			Where("family_id = ?", c.FamilyID).
			Where("served_at IS NULL OR served_at < ? OR served_pack_id <> ? OR served_version <> ? OR served_via <> ? OR reported_etag <> ?",
				at.Add(-policyConfirmInterval), c.ServedPackID, c.ServedVersion, c.ServedVia, c.ReportedETag).
			Updates(map[string]any{"served_at": at, "served_pack_id": c.ServedPackID, "served_version": c.ServedVersion,
				"served_via": c.ServedVia, "reported_etag": c.ReportedETag})
		return res.RowsAffected > 0, res.Error
	}
	if done, err := update(); err != nil || done {
		return err
	}
	c.AssignedAt, c.TokenIssuedAt, c.ExpiresAt = c.TokenIssuedAt.UTC(), c.TokenIssuedAt.UTC(), c.ExpiresAt.UTC()
	res := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&c)
	if res.Error != nil || res.RowsAffected > 0 {
		return res.Error
	}
	// There is a row: nothing to write, or a token's row came after the update.
	_, err := update()
	return err
}

// SavePolicyClientBundle records that the client of sign-in familyID has the
// tool rules of a policy version, "" for none. A sign-in without a row is left
// out: it ended.
func SavePolicyClientBundle(db *gorm.DB, familyID, version string) error {
	return db.Model(&PolicyClient{}).Where("family_id = ? AND (bundle_version IS NULL OR bundle_version <> ?)", familyID, version).
		Update("bundle_version", version).Error
}

// SavePolicyClientUpload records that the client of sign-in familyID sent
// decisions at now, to policyConfirmInterval.
func SavePolicyClientUpload(db *gorm.DB, familyID string, now time.Time) error {
	now = now.UTC()
	return db.Model(&PolicyClient{}).Where("family_id = ? AND (last_upload_at IS NULL OR last_upload_at < ?)", familyID, now.Add(-policyConfirmInterval)).
		Update("last_upload_at", now).Error
}

// DeleteExpiredPolicyClients deletes the rows of the sign-ins that ended
// before now.
func DeleteExpiredPolicyClients(db *gorm.DB, now time.Time) error {
	return db.Where("expires_at < ?", now.UTC()).Delete(&PolicyClient{}).Error
}

// DeleteUserPolicyClients deletes the rows of a user, with the user.
func DeleteUserPolicyClients(db *gorm.DB, userID uint) error {
	return db.Where("user_id = ?", userID).Delete(&PolicyClient{}).Error
}

// AgentPolicies returns ResolveAgentPolicy for many targets, with the
// assignments, the rollouts and the teams of userIDs read once. Any other user counts as
// being in no team. An assignment without a published pack is returned with
// Invalid set, and none is nil.
func AgentPolicies(db *gorm.DB, userIDs []uint) (func(agentType string, projectID *uint, userID uint) *AgentPolicyAssignment, error) {
	var rows []AgentPolicyAssignment
	if err := db.Find(&rows).Error; err != nil {
		return nil, err
	}
	ofTeams, err := TeamPolicyAssignments(db)
	if err != nil {
		return nil, err
	}
	rows = append(rows, ofTeams...)
	packIDs := []string{}
	for _, r := range rows {
		packIDs = append(packIDs, r.PackID)
	}
	slices.Sort(packIDs)
	packs, err := policiesInForce(db, slices.Compact(packIDs))
	if err != nil {
		return nil, err
	}
	var asked []uint // the teams that make a difference
	for _, r := range ofTeams {
		asked = append(asked, *r.GroupID)
	}
	for _, p := range packs {
		asked = append(asked, p.teams...)
	}
	slices.Sort(asked)
	asked = slices.Compact(asked)
	teams := map[uint]map[uint]bool{}
	if len(asked) > 0 {
		userIDs = slices.Clone(userIDs)
		slices.Sort(userIDs)
		for ids := range slices.Chunk(slices.Compact(userIDs), 500) {
			var members []struct{ UserID, GroupID uint }
			if err := db.Table("user_groups").Select("user_id, group_id").
				Where("group_id IN ?", asked).
				Where("user_id IN ?", ids).Find(&members).Error; err != nil {
				return nil, err
			}
			for _, m := range members {
				if teams[m.UserID] == nil {
					teams[m.UserID] = map[uint]bool{}
				}
				teams[m.UserID][m.GroupID] = true
			}
		}
	}
	return func(agentType string, projectID *uint, userID uint) *AgentPolicyAssignment {
		if agentType == "" {
			return nil
		}
		a := applicablePolicy(rows, agentType, projectID, teams[userID])
		if a == nil {
			return nil
		}
		pack, out := packs[a.PackID], *a
		version := pack.current
		if slices.ContainsFunc(pack.teams, func(id uint) bool { return teams[userID][id] }) {
			version = pack.staged
		}
		version.setOn(&out)
		return &out
	}, nil
}
