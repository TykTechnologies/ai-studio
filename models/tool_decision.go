package models

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// ToolDecision is what a tool rule decided about one tool call of a coding
// agent, on the developer's machine (Enterprise, TAS-109). It never holds the
// command, a path or the arguments. Insert-only; on Postgres in daily
// partitions (pkg/partition, by Day), which it needs before it takes rows.
type ToolDecision struct {
	// DecisionID is a random id the client makes. DecidedAt is the client's
	// time and the partition key, so a decision sent again, also after
	// midnight, is the same row. Store with SaveToolDecisions.
	DecisionID string    `json:"decision_id" gorm:"primaryKey;size:64"`
	DecidedAt  time.Time `json:"decided_at" gorm:"primaryKey;not null;index:idx_tool_decisions_decided;index:idx_tool_decisions_user,priority:2;index:idx_tool_decisions_session,priority:2;index:idx_tool_decisions_outcome,priority:2"`
	ReceivedAt time.Time `json:"received_at" gorm:"not null"`

	// Who, from the token and never from the client's data. 0 is none.
	AppID     uint   `json:"app_id" gorm:"not null;default:0"`
	UserID    uint   `json:"user_id" gorm:"not null;index:idx_tool_decisions_user,priority:1"`
	ProjectID *uint  `json:"project_id,omitempty"`
	AgentType string `json:"agent_type" gorm:"size:64;not null"`
	// SessionID is what the client says, "" when it does not.
	SessionID string `json:"session_id" gorm:"size:255;not null;default:'';index:idx_tool_decisions_session,priority:1"`
	// ToolCallID is the model's id of the tool call, and TurnID the turn of the
	// session it was in; "" when the client does not say.
	ToolCallID string `json:"tool_call_id,omitempty" gorm:"size:255;not null;default:''"`
	TurnID     string `json:"turn_id,omitempty" gorm:"size:255;not null;default:''"`

	ToolKind  string `json:"tool_kind" gorm:"size:16;not null"` // permission.Kind
	MCPServer string `json:"mcp_server" gorm:"column:mcp_server;size:255;not null;default:''"`
	Tool      string `json:"tool" gorm:"size:255;not null;default:''"`

	// The rule that matched, PackID@PackVersion#RuleID; "" when none did.
	PackID      string `json:"pack_id" gorm:"size:255;not null;default:''"`
	PackVersion string `json:"pack_version" gorm:"size:64;not null;default:''"`
	RuleID      string `json:"rule_id" gorm:"size:255;not null;default:''"`
	// Outcome is allow, deny or ask, "" for no opinion. With Mode log_only it
	// is what the rule would have done.
	Outcome string `json:"outcome" gorm:"size:16;not null;default:'';index:idx_tool_decisions_outcome,priority:1"`
	Mode    string `json:"mode" gorm:"size:16;not null;default:''"`
	// Gap says why the current rules were not used, "" when they were.
	Gap string `json:"gap" gorm:"size:64;not null;default:''"`
}

// TableName pins the table name.
func (ToolDecision) TableName() string { return "tool_decisions" }

// ToolDecisionSettings is the one row (ID 1) of settings of tool decisions.
type ToolDecisionSettings struct {
	ID            uint `gorm:"primaryKey;autoIncrement:false"`
	RetentionDays int  `gorm:"not null"`
	UpdatedAt     time.Time
}

// TableName pins the table name.
func (ToolDecisionSettings) TableName() string { return "tool_decision_settings" }

// DefaultToolDecisionRetentionDays is how long tool decisions are kept
// without a setting.
const DefaultToolDecisionRetentionDays = 30

// maxToolDecisionAhead is how far a client's clock may run ahead.
const maxToolDecisionAhead = 24 * time.Hour

// ToolDecisionRetentionDays is how many days tool decisions are kept.
func ToolDecisionRetentionDays(db *gorm.DB) (int, error) {
	var stored []ToolDecisionSettings
	if err := db.Where("id = ?", 1).Find(&stored).Error; err != nil {
		return 0, err
	}
	if len(stored) == 0 || stored[0].RetentionDays < 1 {
		return DefaultToolDecisionRetentionDays, nil
	}
	return stored[0].RetentionDays, nil
}

// ToolDecisionResult counts what became of a batch. The rest of it was
// stored before.
type ToolDecisionResult struct {
	Stored int
	// Expired are older than the retention.
	Expired int
	// Unpartitioned are not stored although they are within the retention: they
	// are of an earlier day that has no partition, as Studio was not running.
	Unpartitioned int
	// Refused are too far ahead of now.
	Refused int
}

// SaveToolDecisions stores the decisions that are not stored yet, received at
// now. It changes them: times become UTC, to the microsecond. The caller has
// checked the length of their values. On an error nothing is stored, also when
// today has no partition: the client sends the batch again.
func SaveToolDecisions(db *gorm.DB, decisions []*ToolDecision, now time.Time) (ToolDecisionResult, error) {
	retention, err := ToolDecisionRetentionDays(db)
	if err != nil {
		return ToolDecisionResult{}, err
	}
	var result ToolDecisionResult
	oldest, latest := now.AddDate(0, 0, -retention), now.Add(maxToolDecisionAhead)
	today := now.UTC().Truncate(24 * time.Hour)
	var keep []*ToolDecision
	for _, d := range decisions {
		// What Postgres keeps, so that both databases find it again.
		d.DecidedAt, d.ReceivedAt = d.DecidedAt.UTC().Truncate(time.Microsecond), now.UTC().Truncate(time.Microsecond)
		switch {
		case d.DecidedAt.After(latest):
			result.Refused++
		case d.DecidedAt.Before(oldest):
			result.Expired++
		default:
			keep = append(keep, d)
		}
	}
	// In the order of their keys, so that a batch sent twice at a time does not
	// wait for itself in a circle.
	slices.SortFunc(keep, func(a, b *ToolDecision) int {
		return cmp.Or(a.DecidedAt.Compare(b.DecidedAt), strings.Compare(a.DecisionID, b.DecisionID))
	})
	err = db.Transaction(func(tx *gorm.DB) error {
		for len(keep) > 0 {
			date := keep[0].DecidedAt.Truncate(24 * time.Hour)
			n := slices.IndexFunc(keep, func(d *ToolDecision) bool { return !d.DecidedAt.Before(date.AddDate(0, 0, 1)) })
			if n < 0 {
				n = len(keep)
			}
			day := keep[:n]
			keep = keep[n:]
			var stored int64
			// In a savepoint, as one day can be without a partition.
			err := tx.Transaction(func(sp *gorm.DB) error {
				res := sp.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(day, 200)
				stored = res.RowsAffected
				return res.Error
			})
			switch {
			case err == nil:
				result.Stored += int(stored)
			case noPartition(err) && date.Before(today):
				result.Unpartitioned += len(day)
			default:
				return err
			}
		}
		return nil
	})
	if err != nil {
		return ToolDecisionResult{}, err
	}
	return result, nil
}

// migrateToolDecisions creates tool_decisions, on Postgres partitioned by day
// from the start: an existing table cannot be turned into a partitioned one.
func migrateToolDecisions(db *gorm.DB) error {
	if db.Dialector.Name() == "postgres" {
		db = db.Set("gorm:table_options", "PARTITION BY RANGE (decided_at)")
	}
	return db.AutoMigrate(&ToolDecision{})
}
