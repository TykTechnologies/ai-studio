package models

import "time"

// AgentSpendDay is what a user's coding agents cost through gateways on one UTC
// day (Enterprise, TAS-116), counted from llm_chat_records in the background
// (services/developercosts), which would take too long for each request. It is for
// reports only: no budget and no anomaly detection reads it.
//
// The user is the one who was signed in or, for a key, the owner of the App; 0 is
// nobody. A deleted user's rows stay, as their chat records do.
type AgentSpendDay struct {
	Day      time.Time `json:"day" gorm:"primaryKey;type:date"`
	UserID   uint      `json:"user_id" gorm:"primaryKey;autoIncrement:false"`
	Currency string    `json:"currency" gorm:"primaryKey;size:8"` // see ShortCurrency
	Requests int64     `json:"requests" gorm:"not null;default:0"`
	Cost     float64   `json:"cost" gorm:"not null;default:0"` // in the unit of LLMChatRecord.Cost
}

// TableName pins the table name.
func (AgentSpendDay) TableName() string { return "agent_spend_days" }

// AgentSpendStateID is the one row of agent_spend_state.
const AgentSpendStateID = 1

// AgentSpendState is how far agent_spend_days is counted (one row).
type AgentSpendState struct {
	ID uint `json:"id" gorm:"primaryKey;autoIncrement:false"`
	// CursorID is the last chat record whose day was counted since.
	CursorID uint `json:"cursor_id" gorm:"not null;default:0"`
	// CountedFrom: this day and the later ones are counted. It goes back a day at
	// a time, and starts again when a price recalculation has changed the costs.
	CountedFrom *time.Time `json:"counted_from" gorm:"type:date"`
	// FilledAt is when it first went back all the way.
	FilledAt *time.Time `json:"filled_at"`
	// CountedAt is when new calls were last counted.
	CountedAt *time.Time `json:"counted_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// TableName keeps the table name singular: it holds one row.
func (AgentSpendState) TableName() string { return "agent_spend_state" }
