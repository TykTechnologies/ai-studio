package models

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"time"
)

// Retention of llm_chat_records, proxy_logs and compliance_events (TAS-108).
// services/retention reads and saves the settings. Before chat records are
// purged, each of their UTC days is summarised in usage_daily, so that totals
// stay the same.

// RetentionDataset is a table with a retention period of its own.
type RetentionDataset string

const (
	RetentionChatRecords      RetentionDataset = "llm_chat_records"
	RetentionProxyLogs        RetentionDataset = "proxy_logs"
	RetentionComplianceEvents RetentionDataset = "compliance_events"
)

// RetentionDatasets are all data sets, in the order they are shown.
var RetentionDatasets = []RetentionDataset{RetentionChatRecords, RetentionProxyLogs, RetentionComplianceEvents}

// RetentionSetting is how long one data set is kept. Without a row, or with
// RetentionDays NULL, everything is kept.
type RetentionSetting struct {
	Dataset       RetentionDataset `gorm:"primaryKey;type:varchar(32)"`
	RetentionDays *int
	// ConfirmedAt is when an administrator confirmed the period; compliance
	// events have none without it. NULL when everything is kept.
	ConfirmedAt *time.Time
	UpdatedBy   *uint // User.ID
	UpdatedAt   time.Time
}

// TableName pins the table name.
func (RetentionSetting) TableName() string { return "retention_settings" }

// RetentionRun records one purge of a data set. In Community Edition, which
// has no audit trail, it is the only record of it.
type RetentionRun struct {
	ID      uint             `gorm:"primaryKey"`
	Dataset RetentionDataset `gorm:"type:varchar(32);not null;index:idx_retention_runs_dataset_started,priority:1"`
	// Cutoff is the time before which rows were removed.
	Cutoff      time.Time `gorm:"not null"`
	Method      string    `gorm:"type:varchar(16);not null"` // RetentionBatch, or RetentionLate
	RowsRemoved int64     `gorm:"not null;default:0"`
	StartedAt   time.Time `gorm:"not null;index:idx_retention_runs_dataset_started,priority:2"`
	DurationMS  int64     `gorm:"column:duration_ms;not null;default:0"`
	Outcome     string    `gorm:"type:varchar(16);not null"` // RetentionRunning, and so on
	Error       string    `gorm:"type:text;not null;default:''"`
}

const (
	// RetentionBatch: expired rows were deleted in batches.
	RetentionBatch = "batch"
	// RetentionLate: chat records that came after their day was sealed were
	// added to its summary and deleted. It happens without a period too.
	RetentionLate = "late"

	RetentionRunning = "running"
	RetentionDone    = "done"
	// RetentionStopped: there is more to do, which the next run goes on with.
	RetentionStopped = "stopped"
	RetentionFailed  = "failed"
	// RetentionInterrupted: Studio stopped while it was running. RowsRemoved is
	// right.
	RetentionInterrupted = "interrupted"
)

// TableName pins the table name.
func (RetentionRun) TableName() string { return "retention_runs" }

// RetentionStatus is what the last pass of the purge found, in one row: only the
// leader knows, and any replica may be asked. It is written while a data set has a
// period, or a day is sealed.
type RetentionStatus struct {
	ID    uint   `gorm:"primaryKey;autoIncrement:false"` // 1
	Node  string `gorm:"type:varchar(128);not null"`     // ClusterNode.NodeID
	State string `gorm:"type:varchar(16);not null"`      // RetentionRunning, RetentionIdle, RetentionWaiting or RetentionFailed
	// Step is what a running pass does with Dataset: RetentionSummarising or
	// RetentionDeleting. Both are empty between two data sets.
	Step    string           `gorm:"type:varchar(16);not null;default:''"`
	Dataset RetentionDataset `gorm:"type:varchar(32);not null;default:''"`
	// Reason is why it waits or failed.
	Reason string `gorm:"type:text;not null;default:''"`
	// WaitingUntil is when a wait ends by itself; NULL when something has to be
	// done first.
	WaitingUntil *time.Time
	CheckedAt    time.Time `gorm:"not null"` // by the database's clock
}

const (
	// RetentionIdle: the pass is over. What it did is in retention_runs.
	RetentionIdle = "idle"
	// RetentionWaiting: nothing is deleted until the reason is gone.
	RetentionWaiting = "waiting"

	// RetentionSummarising: the days of the chat records that expire are added up
	// (UsageDaily), before any of them is deleted.
	RetentionSummarising = "summarising"
	RetentionDeleting    = "deleting"
)

// TableName pins the table name.
func (RetentionStatus) TableName() string { return "retention_status" }

// UsageDaily sums the chat records of one UTC day that have the same
// dimensions. Its columns have the names they have in llm_chat_records, so a
// query can read either.
type UsageDaily struct {
	Day time.Time `gorm:"primaryKey;type:date;index:idx_usage_daily_app_day,priority:2;index:idx_usage_daily_project_day,priority:2"`
	// DimensionHash is UsageDimensions.Hash: the dimensions can be NULL, which
	// a primary key can't hold.
	DimensionHash string `gorm:"primaryKey;type:varchar(64)"`
	UsageDimensions

	Requests                 int64 `gorm:"not null;default:0"`
	PromptTokens             int64 `gorm:"not null;default:0"`
	ResponseTokens           int64 `gorm:"not null;default:0"`
	TotalTokens              int64 `gorm:"not null;default:0"`
	CacheWritePromptTokens   int64 `gorm:"not null;default:0"`
	CacheWrite1hPromptTokens int64 `gorm:"column:cache_write_1h_prompt_tokens;not null;default:0"` // part of CacheWritePromptTokens
	CacheReadPromptTokens    int64 `gorm:"not null;default:0"`

	// Cost is in the unit of LLMChatRecord.Cost. The four after it are its
	// parts at the prices of the day the summary was made: later price changes
	// don't alter them.
	Cost           float64 `gorm:"not null;default:0"`
	PromptCost     float64 `gorm:"not null;default:0"`
	ResponseCost   float64 `gorm:"not null;default:0"`
	CacheWriteCost float64 `gorm:"not null;default:0"`
	CacheReadCost  float64 `gorm:"not null;default:0"`

	Choices           int64 `gorm:"not null;default:0"`
	DecisionQuestions int64 `gorm:"not null;default:0"`
	DecisionRefusals  int64 `gorm:"not null;default:0"`
	// AnsweredRequests are the requests with a choice or a refusal, and
	// AnsweredQuestions the DecisionQuestions of those: reports count only
	// them, and the sums above can't tell them apart.
	AnsweredRequests  int64 `gorm:"not null;default:0"`
	AnsweredQuestions int64 `gorm:"not null;default:0"`

	FirstAt time.Time `gorm:"not null"`
	LastAt  time.Time `gorm:"not null"`
}

// TableName pins the table name.
func (UsageDaily) TableName() string { return "usage_daily" }

// UsageDimensions are what UsageDaily keeps apart. As in llm_chat_records, NULL
// and empty are different values.
type UsageDimensions struct {
	AppID           *uint `gorm:"index:idx_usage_daily_app_day,priority:1"`
	LLMID           *uint
	UserID          *uint
	TeamID          *uint
	ProjectID       *uint   `gorm:"index:idx_usage_daily_project_day,priority:1"`
	BudgetCode      *string `gorm:"type:text"`
	Vendor          *string `gorm:"type:text"`
	Name            *string `gorm:"type:text"` // the model
	Currency        *string `gorm:"type:text"`
	InteractionType *string `gorm:"type:text"`
	RequestKind     *string `gorm:"type:text"`
	ServiceTier     *string `gorm:"type:text"`
	AgentID         *uint
	IdentityUserID  *uint
	AgentTypeID     *string `gorm:"type:text"`
	AgentTypeSource *string `gorm:"type:text"`
}

// Hash identifies the dimensions within a day. Stored rows are found by it, so
// what it returns for given values must never change.
func (d *UsageDimensions) Hash() string {
	var b []byte
	// "-" for NULL, else the length first: no two lists of values are written
	// the same.
	text := func(s *string) {
		if s == nil {
			b = append(b, '-')
			return
		}
		b = strconv.AppendInt(b, int64(len(*s)), 10)
		b = append(b, ':')
		b = append(b, *s...)
	}
	id := func(n *uint) {
		if n == nil {
			text(nil)
			return
		}
		s := strconv.FormatUint(uint64(*n), 10)
		text(&s)
	}
	id(d.AppID)
	id(d.LLMID)
	id(d.UserID)
	id(d.TeamID)
	id(d.ProjectID)
	text(d.BudgetCode)
	text(d.Vendor)
	text(d.Name)
	text(d.Currency)
	text(d.InteractionType)
	text(d.RequestKind)
	text(d.ServiceTier)
	id(d.AgentID)
	id(d.IdentityUserID)
	text(d.AgentTypeID)
	text(d.AgentTypeSource)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// UsageDailyState marks a UTC day as summarised in UsageDaily.
type UsageDailyState struct {
	Day time.Time `gorm:"primaryKey;type:date"`
	// ThroughID is the highest id of the chat records the summary was made
	// from. A record of the day with a higher one came later.
	ThroughID uint      `gorm:"not null"`
	SealedAt  time.Time `gorm:"not null"`
	// Records is how many records the summary was made from, and Purged how many
	// of them have been deleted since. The others are still in llm_chat_records.
	// UsageDaily.Requests can't tell: late records are added to it.
	Records int64 `gorm:"not null;default:0"`
	Purged  int64 `gorm:"not null;default:0"`
}

// TableName pins the table name.
func (UsageDailyState) TableName() string { return "usage_daily_state" }
