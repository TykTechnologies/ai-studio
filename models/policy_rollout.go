package models

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// AgentPolicyGroupAssignment assigns a policy pack to an agent type for the
// members of a team (Enterprise, TAS-110). For someone in several teams the
// lowest Priority wins. It is a table of its own because older code would read
// a team's row in agent_policy_assignments as Studio-wide.
type AgentPolicyGroupAssignment struct {
	ID        uint      `json:"id" gorm:"primaryKey"`
	GroupID   uint      `json:"group_id" gorm:"not null;uniqueIndex:idx_agent_policy_group_team,priority:1"`
	AgentType string    `json:"agent_type" gorm:"size:64;not null;uniqueIndex:idx_agent_policy_group_team,priority:2;uniqueIndex:idx_agent_policy_group_priority,priority:1"`
	Priority  int       `json:"priority" gorm:"not null;uniqueIndex:idx_agent_policy_group_priority,priority:2"`
	PackID    string    `json:"pack_id" gorm:"size:255;not null;index"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TableName pins the table name.
func (AgentPolicyGroupAssignment) TableName() string { return "agent_policy_group_assignments" }

// Assignment is a in the form that all assignments have.
func (a AgentPolicyGroupAssignment) Assignment() AgentPolicyAssignment {
	return AgentPolicyAssignment{ID: a.ID, AgentType: a.AgentType, GroupID: &a.GroupID, Priority: a.Priority, PackID: a.PackID,
		CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt}
}

// States of a PolicyRollout.
const (
	PolicyRolloutActive    = "active"
	PolicyRolloutCompleted = "completed"
	PolicyRolloutCancelled = "cancelled"
)

// PolicyRollout gives some teams a version of a policy pack before it is the
// pack's current one (Enterprise, TAS-113). A pack has one active rollout at
// most; the database refuses a second.
type PolicyRollout struct {
	ID        uint       `json:"id" gorm:"primaryKey"`
	PackID    string     `json:"pack_id" gorm:"size:255;not null;index;uniqueIndex:idx_policy_rollouts_active,where:state = 'active'"`
	Version   string     `json:"version" gorm:"size:64;not null"`
	GroupIDs  []uint     `json:"group_ids" gorm:"column:group_ids;type:text;not null;serializer:json"`
	State     string     `json:"state" gorm:"size:16;not null"`
	CreatedBy uint       `json:"created_by" gorm:"not null;default:0"` // User.ID
	CreatedAt time.Time  `json:"created_at"`
	EndedBy   uint       `json:"ended_by" gorm:"not null;default:0"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
}

// TableName pins the table name.
func (PolicyRollout) TableName() string { return "policy_rollouts" }

// ActivePolicyRollouts are the rollouts of db that are active.
func ActivePolicyRollouts(db *gorm.DB) ([]PolicyRollout, error) {
	var out []PolicyRollout
	return out, db.Where("state = ?", PolicyRolloutActive).Order("id").Find(&out).Error
}

// policyVersion is a version of a pack. Without a checksum the version does not
// exist.
type policyVersion struct{ Version, Checksum string }

// setOn makes v the version of a, or a Invalid if there is no v.
func (v policyVersion) setOn(a *AgentPolicyAssignment) {
	a.PackVersion, a.Checksum, a.Invalid = v.Version, v.Checksum, v.Checksum == ""
}

// policyInForce is what the members of a pack's assignments get.
type policyInForce struct {
	current policyVersion
	// staged is the version of the active rollout, for the members of any of
	// teams, whichever assignment brings them the pack. Without a rollout there
	// are no teams.
	staged policyVersion
	teams  []uint
}

// policiesInForce reads the versions in force of each of the packs that exists.
// It is one statement, so that a rollout that ends meanwhile gives nobody a mix
// of before and after.
func policiesInForce(db *gorm.DB, packIDs []string) (map[string]policyInForce, error) {
	var rows []struct {
		ID, CurrentVersion, CurrentChecksum, StagedVersion, StagedChecksum string
		GroupIDs                                                           string `gorm:"column:group_ids"`
	}
	err := db.Table("policy_packs").
		Select("policy_packs.id, policy_packs.current_version, COALESCE(c.checksum, '') AS current_checksum,"+
			" COALESCE(r.version, '') AS staged_version, COALESCE(s.checksum, '') AS staged_checksum, COALESCE(r.group_ids, '[]') AS group_ids").
		Joins("LEFT JOIN policy_pack_versions c ON c.pack_id = policy_packs.id AND c.version = policy_packs.current_version").
		Joins("LEFT JOIN policy_rollouts r ON r.pack_id = policy_packs.id AND r.state = ?", PolicyRolloutActive).
		Joins("LEFT JOIN policy_pack_versions s ON s.pack_id = r.pack_id AND s.version = r.version").
		Where("policy_packs.id IN ?", packIDs).Find(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[string]policyInForce, len(rows))
	for _, r := range rows {
		p := policyInForce{current: policyVersion{r.CurrentVersion, r.CurrentChecksum}, staged: policyVersion{r.StagedVersion, r.StagedChecksum}}
		if err := json.Unmarshal([]byte(r.GroupIDs), &p.teams); err != nil {
			return nil, fmt.Errorf("the teams of the rollout of policy pack %q: %w", r.ID, err)
		}
		out[r.ID] = p
	}
	return out, nil
}
