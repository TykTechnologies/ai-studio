package models

import "time"

// WorkUnitType is the kind of work a WorkUnit is.
type WorkUnitType string

const (
	WorkUnitSession WorkUnitType = "session" // one run of an agent
	WorkUnitTurn    WorkUnitType = "turn"    // one user prompt within a session
)

// WorkUnitBinding is how a work unit, and what it is attributed to, was
// established. An inferred binding never replaces an asserted or synced one.
type WorkUnitBinding string

const (
	WorkUnitInferred WorkUnitBinding = "inferred" // from the harness's own signals
	WorkUnitAsserted WorkUnitBinding = "asserted" // named by the caller (X-Tyk-Session-Id)
	WorkUnitSynced   WorkUnitBinding = "synced"   // from an external system
)

// WorkUnit is a typed, nestable piece of work that requests belong to, such
// as a coding agent's session.
//
// ExternalKey is the id the outside world knows it by; for a session it is
// the harness's session id, the session_id of its chat records. A client
// declares that id, nothing verifies it, and not every harness makes it
// unique (Goose counts per install and day), so it is unique only within
// the authenticated App and resolved user: a caller cannot join the session
// of another App or another resolved user by sending its id. For the same
// reason a parent always belongs to the same App and user.
//
// Within one App and user, the same id is the same session. So callers of
// one App with no resolved user (UserID 0) that send the same id share one,
// whoever they are: show a session with UserID 0 as one of an unknown user,
// not as one person's. One user running two Goose installs through one App
// can merge two sessions as well.
type WorkUnit struct {
	ID    uint         `json:"id" gorm:"primaryKey"`
	Type  WorkUnitType `json:"type" gorm:"type:varchar(32);not null;uniqueIndex:idx_work_units_external,priority:1;index:idx_work_units_type_started,priority:1"`
	AppID uint         `json:"app_id" gorm:"not null;uniqueIndex:idx_work_units_external,priority:2"` // 0 = no App (a synced unit)
	// UserID is the resolved user, the identity_user_id of the unit's chat
	// records (not their user_id, the App owner); 0 = none.
	UserID      uint   `json:"user_id" gorm:"not null;uniqueIndex:idx_work_units_external,priority:3;index:idx_work_units_user_started,priority:1"`
	ExternalKey string `json:"external_key" gorm:"type:varchar(255);not null;uniqueIndex:idx_work_units_external,priority:4"`

	ParentID      *uint           `json:"parent_id,omitempty" gorm:"index"`
	BindingSource WorkUnitBinding `json:"binding_source" gorm:"type:varchar(16);not null"`

	// AgentType is a CatalogAgentType.ID, "" when unknown.
	AgentType        string `json:"agent_type" gorm:"type:varchar(64);not null;default:'';index:idx_work_units_agent_type_started,priority:1"`
	AgentTypeVersion string `json:"agent_type_version" gorm:"type:varchar(255);not null;default:''"`
	ProjectID        *uint  `json:"project_id,omitempty" gorm:"index:idx_work_units_project_started,priority:1"`

	// StartedAt and EndedAt are the first and last call seen so far. Nothing
	// tells the gateway that a session is over. EndedAt is NULL for a session
	// known only as another one's parent.
	StartedAt time.Time  `json:"started_at" gorm:"not null;index:idx_work_units_type_started,priority:2;index:idx_work_units_agent_type_started,priority:2;index:idx_work_units_user_started,priority:2;index:idx_work_units_project_started,priority:2"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// TableName pins the table name.
func (WorkUnit) TableName() string { return "work_units" }
