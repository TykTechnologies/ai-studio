package models

import "time"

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
