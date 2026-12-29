package models

import "time"

// GovernanceOutbox is a coding-agent governance event (pkg/agentgovernance)
// waiting to be published, or published, until pruned. It is written in the
// transaction that changes its subject; EventID is the bus event's id, which
// consumers deduplicate on. It is shaped like SpendAnomalyOutbox, whose rows
// each belong to a spend anomaly.
type GovernanceOutbox struct {
	EventID   string    `json:"event_id" gorm:"primaryKey;size:36"`
	Topic     string    `json:"topic" gorm:"size:64;not null;index:idx_governance_outbox_subject,priority:1"`
	SubjectID uint      `json:"subject_id" gorm:"not null;index:idx_governance_outbox_subject,priority:2"` // the IntegrityAlert or BypassFinding
	Payload   string    `json:"payload" gorm:"type:text;not null"`
	CreatedAt time.Time `json:"created_at" gorm:"index:idx_governance_outbox_pending,priority:2"`

	ClaimedBy    string     `json:"claimed_by" gorm:"size:255;not null;default:''"`
	ClaimedUntil *time.Time `json:"claimed_until"`
	PublishedAt  *time.Time `json:"published_at" gorm:"index:idx_governance_outbox_pending,priority:1"`
	Attempts     int        `json:"attempts" gorm:"not null;default:0"`
	LastError    string     `json:"last_error" gorm:"type:text"`
}

// TableName pins the table name.
func (GovernanceOutbox) TableName() string { return "governance_outbox" }
