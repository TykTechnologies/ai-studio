package models

import (
	"time"

	"github.com/TykTechnologies/midsommar/v2/models/extref"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Spend anomaly detection (TAS-64, services/spendanomaly). The leader rolls
// llm_chat_records up into hourly totals per scope, evaluates them against a
// baseline, and records anomalies with their events in a transactional
// outbox. Every table is written by the hub only.
//
// Amounts on these tables are in the metric's own unit: cost in the unit of
// LLMChatRecord.Cost (currency × 10000), tokens or requests otherwise. Cost
// is never added across currencies.

// Spend anomaly scope types. The org scope is the whole installation
// (scope_id 0).
const (
	SpendScopeApp  = "app"
	SpendScopeTeam = "team"
	SpendScopeLLM  = "llm"
	SpendScopeOrg  = "org"
)

// SpendRollupHour is one scope's usage in one UTC hour and currency,
// recomputed from llm_chat_records (SET, never +=) whenever the hour is
// dirty. Kept 35 days.
type SpendRollupHour struct {
	ScopeType string    `json:"scope_type" gorm:"primaryKey;size:16"`
	ScopeID   uint      `json:"scope_id" gorm:"primaryKey;autoIncrement:false"`
	Hour      time.Time `json:"hour" gorm:"primaryKey;index:idx_spend_rollup_hours_hour"`
	Currency  string    `json:"currency" gorm:"primaryKey;size:8"`

	// Cost is in LLMChatRecord.Cost units (currency × 10000).
	Cost             float64   `json:"cost" gorm:"not null;default:0"`
	PromptTokens     int64     `json:"prompt_tokens" gorm:"not null;default:0"`
	ResponseTokens   int64     `json:"response_tokens" gorm:"not null;default:0"`
	CacheReadTokens  int64     `json:"cache_read_tokens" gorm:"not null;default:0"`
	CacheWriteTokens int64     `json:"cache_write_tokens" gorm:"not null;default:0"`
	Requests         int64     `json:"requests" gorm:"not null;default:0"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// TableName is the table's name.
func (SpendRollupHour) TableName() string { return "spend_rollup_hours" }

// Spend anomaly exclusion reasons.
const (
	SpendExclusionAnomalous = "anomalous"
	SpendExclusionExpected  = "expected"
)

// SpendAnomalyExclusion keeps a window out of later baselines: it was
// anomalous, or an administrator marked it expected. Separate from the
// rollups so a rollup rebuild never clears it. It has no currency: the
// window is excluded for every currency of the scope.
type SpendAnomalyExclusion struct {
	ScopeType   string    `json:"scope_type" gorm:"primaryKey;size:16"`
	ScopeID     uint      `json:"scope_id" gorm:"primaryKey;autoIncrement:false"`
	Granularity string    `json:"granularity" gorm:"primaryKey;size:8"`
	WindowStart time.Time `json:"window_start" gorm:"primaryKey"`
	Reason      string    `json:"reason" gorm:"size:16;not null"`
	CreatedAt   time.Time `json:"created_at"`
}

// TableName is the table's name.
func (SpendAnomalyExclusion) TableName() string { return "spend_anomaly_exclusions" }

// SpendAnomalyStateID is the one row of spend_anomaly_state.
const SpendAnomalyStateID = 1

// SpendAnomalyState is the detector's progress (one row): the roller's
// cursor and backfill, and the last evaluated windows. Watermarks advance
// only in the transaction that commits the run's anomalies.
type SpendAnomalyState struct {
	ID uint `json:"id" gorm:"primaryKey;autoIncrement:false"`
	// RollCursorID is the last llm_chat_records id the roller has seen.
	RollCursorID uint `json:"roll_cursor_id" gorm:"not null;default:0"`
	// BackfillFrom is the oldest hour the backfill still has to roll
	// (it works newest first); BackfillDoneAt is set when it finishes.
	BackfillFrom   *time.Time `json:"backfill_from"`
	BackfillDoneAt *time.Time `json:"backfill_done_at"`
	// HourWatermark and DayWatermark are the starts of the last evaluated
	// hour and day.
	HourWatermark     *time.Time `json:"hour_watermark"`
	DayWatermark      *time.Time `json:"day_watermark"`
	LastEarlySignalAt *time.Time `json:"last_early_signal_at"`
	// EnabledSince is when detection was last switched on in the settings.
	EnabledSince *time.Time `json:"enabled_since"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// TableName keeps the table name singular: it holds one row.
func (SpendAnomalyState) TableName() string { return "spend_anomaly_state" }

// Spend anomaly types.
const (
	SpendAnomalyTypeHourly      = "hourly"
	SpendAnomalyTypeDaily       = "daily"
	SpendAnomalyTypeEarlySignal = "early_signal"
	SpendAnomalyTypeNewSpender  = "new_spender"
)

// Spend anomaly statuses. Open and acknowledged are the open statuses: at
// most one row per scope and currency has one (idx_spend_anomalies_open).
const (
	SpendAnomalyStatusOpen         = "open"
	SpendAnomalyStatusAcknowledged = "acknowledged"
	SpendAnomalyStatusExpected     = "expected"
	SpendAnomalyStatusResolved     = "resolved"
)

// Spend anomaly resolve reasons.
const (
	SpendResolveBackInBand       = "back_in_band"
	SpendResolveProjectionNotMet = "projection_not_met"
	SpendResolveManual           = "manual"
	SpendResolveScopeRemoved     = "scope_removed"
	SpendResolveEditionChanged   = "edition_changed"
)

// SpendAnomalyContributor is one of an anomaly's top contributors: a value
// of a dimension (model, app, llm, token_type, user, on_behalf_of,
// acting_agent, interaction_type, service_tier) with its baseline median
// and its actual amount in the window.
type SpendAnomalyContributor struct {
	Dimension string `json:"dimension"`
	Value     string `json:"value"`
	// Verification: see SpendAnomalyStoredContributor.
	Verification string  `json:"verification,omitempty"`
	Expected     float64 `json:"expected"`
	Actual       float64 `json:"actual"`
}

// SpendAnomalyStoredContributor is a contributor as the anomaly row and the
// API have it, where the dimension can also be project or agent_type. The
// cost.anomaly event has neither: its contract is SpendAnomalyContributor.
type SpendAnomalyStoredContributor struct {
	Dimension string `json:"dimension"`
	Value     string `json:"value"`
	// ID is the project's or the agent type's id; the other dimensions have
	// none.
	ID string `json:"id,omitempty"`
	// Verification is how the user of dimension on_behalf_of was
	// established: "verified", or "declared", "asserted" or "none" when any
	// call of theirs in the window was not verified. Empty for the other
	// dimensions, and when a call does not say (older records) and none is
	// known to be unverified.
	Verification string  `json:"verification,omitempty"`
	Expected     float64 `json:"expected"`
	Actual       float64 `json:"actual"`
}

// SpendAnomalyRelatedScope is a parent scope whose own candidate this
// anomaly explains (it was suppressed in its favour).
type SpendAnomalyRelatedScope struct {
	Type string `json:"type"`
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

// SpendAnomalyBudget is the scope's budget when the anomaly was evaluated.
// Limit is in currency units, as budgets are; both are nil without a budget.
type SpendAnomalyBudget struct {
	HasBudget bool     `json:"has_budget"`
	Limit     *float64 `json:"limit"`
	PctUsed   *float64 `json:"pct_used"`
}

// SpendAnomaly is one detected anomaly of a scope, in one currency and
// metric. The scope's name and external_id are snapshots, kept when the
// scope is deleted.
type SpendAnomaly struct {
	ID        uint      `json:"id" gorm:"primaryKey"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	ScopeType       string `json:"scope_type" gorm:"size:16;not null;uniqueIndex:idx_spend_anomalies_window,priority:1;uniqueIndex:idx_spend_anomalies_open,priority:1,where:status = 'open' OR status = 'acknowledged'"`
	ScopeID         uint   `json:"scope_id" gorm:"not null;uniqueIndex:idx_spend_anomalies_window,priority:2;uniqueIndex:idx_spend_anomalies_open,priority:2,where:status = 'open' OR status = 'acknowledged'"`
	ScopeName       string `json:"scope_name" gorm:"size:255;not null;default:''"`
	ScopeExternalID string `json:"scope_external_id" gorm:"size:253;not null;default:''"`

	Currency string `json:"currency" gorm:"size:8;not null;uniqueIndex:idx_spend_anomalies_window,priority:5;uniqueIndex:idx_spend_anomalies_open,priority:3,where:status = 'open' OR status = 'acknowledged'"`
	// Metric is cost, tokens or requests (detect.Metric).
	Metric string `json:"metric" gorm:"size:16;not null;default:cost"`
	// Type is hourly, daily, early_signal or new_spender.
	Type string `json:"type" gorm:"size:16;not null"`
	// Granularity is hour or day (detect.Granularity).
	Granularity string    `json:"granularity" gorm:"size:8;not null;uniqueIndex:idx_spend_anomalies_window,priority:3"`
	WindowStart time.Time `json:"window_start" gorm:"not null;uniqueIndex:idx_spend_anomalies_window,priority:4"`
	WindowEnd   time.Time `json:"window_end" gorm:"not null"`

	Status        string `json:"status" gorm:"size:16;not null;default:open;index:idx_spend_anomalies_status_opened,priority:1"`
	ResolveReason string `json:"resolve_reason" gorm:"size:32;not null;default:''"`
	Severity      string `json:"severity" gorm:"size:16;not null"`
	Confidence    string `json:"confidence" gorm:"size:16;not null"`

	// Amounts, in the metric's unit (see the package comment above).
	Expected  float64 `json:"expected" gorm:"not null;default:0"`
	BandUpper float64 `json:"band_upper" gorm:"not null;default:0"`
	Floor     float64 `json:"floor" gorm:"not null;default:0"`
	Actual    float64 `json:"actual" gorm:"not null;default:0"`
	Projected float64 `json:"projected" gorm:"not null;default:0"`
	// DeviationPct is nil for new activity on an idle scope (expected 0).
	DeviationPct      *float64 `json:"deviation_pct"`
	Excess            float64  `json:"excess" gorm:"not null;default:0"`
	LastAlertedExcess float64  `json:"last_alerted_excess" gorm:"not null;default:0"`

	// Driver is volume, size, mix or empty (detect.Driver).
	Driver        string                          `json:"driver" gorm:"size:16;not null;default:''"`
	Contributors  []SpendAnomalyStoredContributor `json:"contributors" gorm:"serializer:json"`
	RelatedScopes []SpendAnomalyRelatedScope      `json:"related_scopes" gorm:"serializer:json"`
	Budget        *SpendAnomalyBudget             `json:"budget" gorm:"serializer:json"`
	// Unpriced marks a token or request anomaly on a scope with no cost.
	Unpriced    bool `json:"unpriced" gorm:"not null;default:false"`
	InBandCount int  `json:"in_band_count" gorm:"not null;default:0"`

	OpenedAt        time.Time  `json:"opened_at" gorm:"not null;index:idx_spend_anomalies_status_opened,priority:2"`
	ResolvedAt      *time.Time `json:"resolved_at"`
	LastEvaluatedAt time.Time  `json:"last_evaluated_at"`

	// ActorID and ActionReason are the last administrator action (0 and ""
	// for the system).
	ActorID      uint   `json:"actor_id" gorm:"not null;default:0"`
	ActionReason string `json:"action_reason" gorm:"type:text"`
}

// TableName is the table's name.
func (SpendAnomaly) TableName() string { return "spend_anomalies" }

// SpendAnomalyOutbox is an event waiting to be published (or published, until
// pruned). It is written in the transaction that changes the anomaly, and the
// leader's publisher claims and publishes it; event_id is the bus event's ID,
// which consumers deduplicate on.
type SpendAnomalyOutbox struct {
	EventID   string    `json:"event_id" gorm:"primaryKey;size:36"`
	AnomalyID uint      `json:"anomaly_id" gorm:"not null;index"`
	Topic     string    `json:"topic" gorm:"size:64;not null"`
	Payload   string    `json:"payload" gorm:"type:text;not null"`
	CreatedAt time.Time `json:"created_at" gorm:"index:idx_spend_anomaly_outbox_pending,priority:2"`

	ClaimedBy    string     `json:"claimed_by" gorm:"size:255;not null;default:''"`
	ClaimedUntil *time.Time `json:"claimed_until"`
	PublishedAt  *time.Time `json:"published_at" gorm:"index:idx_spend_anomaly_outbox_pending,priority:1"`
	Attempts     int        `json:"attempts" gorm:"not null;default:0"`
	LastError    string     `json:"last_error" gorm:"type:text"`
}

// TableName keeps the table name singular, as an outbox.
func (SpendAnomalyOutbox) TableName() string { return "spend_anomaly_outbox" }

// SpendAnomalyMute stops evaluation of a scope from StartsAt to EndsAt (a
// scope muted for any part of a window is not evaluated). A cancelled mute
// keeps its row.
type SpendAnomalyMute struct {
	ID        uint      `json:"id" gorm:"primaryKey"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// ExternalRef: the caller-defined external_id and managed_by.
	ExternalRef

	ScopeType   string     `json:"scope_type" gorm:"size:16;not null;index:idx_spend_anomaly_mutes_scope,priority:1"`
	ScopeID     uint       `json:"scope_id" gorm:"not null;index:idx_spend_anomaly_mutes_scope,priority:2"`
	StartsAt    time.Time  `json:"starts_at" gorm:"not null"`
	EndsAt      time.Time  `json:"ends_at" gorm:"not null;index"`
	Reason      string     `json:"reason" gorm:"type:text;not null"`
	CreatedBy   uint       `json:"created_by" gorm:"not null;default:0"`
	CancelledAt *time.Time `json:"cancelled_at"`
}

// TableName is the table's name.
func (SpendAnomalyMute) TableName() string { return "spend_anomaly_mutes" }

// BeforeCreate validates external_id and managed_by.
func (m *SpendAnomalyMute) BeforeCreate(tx *gorm.DB) error { return extref.OnCreate(m.ExternalRef) }

// BeforeUpdate enforces the external_id rules.
func (m *SpendAnomalyMute) BeforeUpdate(tx *gorm.DB) error { return extref.OnUpdate(tx) }

// SpendAnomalySettingsID is the one row of spend_anomaly_settings.
const SpendAnomalySettingsID = 1

// SpendAnomalyFloorOverride replaces the scaled floors of one currency, in
// currency units (not × 10000). A nil value keeps the scaled floor.
type SpendAnomalyFloorOverride struct {
	Hourly *float64 `json:"hourly"`
	Daily  *float64 `json:"daily"`
}

// SpendAnomalySettings is the administrator's detection settings (one row).
// Enabled switches evaluation (rollups keep running); the
// SPEND_ANOMALIES_ENABLED environment flag switches the whole feature.
// A missing row means the defaults.
type SpendAnomalySettings struct {
	ID        uint      `json:"id" gorm:"primaryKey;autoIncrement:false"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// ExternalRef: the caller-defined external_id and managed_by.
	ExternalRef

	// Enabled has no column default, so a stored false is kept on create;
	// with no row at all detection is enabled (the defaults).
	Enabled bool `json:"enabled" gorm:"not null"`
	// Sensitivity is low, medium or high (detect.Sensitivity).
	Sensitivity string `json:"sensitivity" gorm:"size:8;not null;default:medium"`
	// FloorOverrides is keyed by currency.
	FloorOverrides map[string]SpendAnomalyFloorOverride `json:"floor_overrides" gorm:"serializer:json"`
}

// TableName keeps the table name plural, as rate_limit_settings.
func (SpendAnomalySettings) TableName() string { return "spend_anomaly_settings" }

// BeforeCreate validates external_id and managed_by.
func (s *SpendAnomalySettings) BeforeCreate(tx *gorm.DB) error { return extref.OnCreate(s.ExternalRef) }

// BeforeUpdate enforces the external_id rules.
func (s *SpendAnomalySettings) BeforeUpdate(tx *gorm.DB) error { return extref.OnUpdate(tx) }

// spendAnomalyExternalRefTables are the spend anomaly tables embedding
// ExternalRef. They are not in ExternalRefModels (whose kinds resolve
// external IDs among soft-deleted rows); their partial unique index on
// external_id is created here.
var spendAnomalyExternalRefTables = []string{"spend_anomaly_mutes", "spend_anomaly_settings"}

// ensureSpendAnomalyExternalIDIndexes creates the external_id indexes of
// spendAnomalyExternalRefTables (InitModels).
func ensureSpendAnomalyExternalIDIndexes(db *gorm.DB) error {
	for _, table := range spendAnomalyExternalRefTables {
		if err := ensureExternalIDIndex(db, table, false); err != nil {
			return err
		}
	}
	return nil
}
