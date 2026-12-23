package spendanomaly

import (
	_ "embed"
	"time"
)

// SchemaVersion is the version of the cost.anomaly.* payload (EventV1). A
// change to EventV1's fields is a new version with a new schema file;
// TestEventV1MatchesSchema fails when the struct and the schema diverge.
const SchemaVersion = 1

// SchemaV1 is the JSON Schema (draft-07) of EventV1, embedded so consumers
// and tests validate against the published copy.
//
//go:embed schema/cost_anomaly_v1.json
var SchemaV1 []byte

// EventV1 is the payload of every cost.anomaly.* event (schema_version 1).
// It describes the anomaly after the change the topic names. It never
// carries prompt or response content or credentials.
//
// Cost amounts are in currency units (LLMChatRecord.Cost / 10000); token and
// request amounts are counts.
type EventV1 struct {
	SchemaVersion int       `json:"schema_version"`
	EventID       string    `json:"event_id"`
	AnomalyID     uint      `json:"anomaly_id"`
	Topic         string    `json:"topic"`
	OccurredAt    time.Time `json:"occurred_at"`

	Type   AnomalyType `json:"type"`
	Status Status      `json:"status"`
	// ResolveReason is set on cost.anomaly.resolved.
	ResolveReason ResolveReason `json:"resolve_reason,omitempty"`

	Scope  EventScope  `json:"scope"`
	Window EventWindow `json:"window"`

	Metric    Metric  `json:"metric"`
	Currency  string  `json:"currency"`
	Expected  float64 `json:"expected"`
	BandUpper float64 `json:"band_upper"`
	// Actual is the window's amount so far for an early signal.
	Actual float64 `json:"actual"`
	// Projected is the projected day total of an early signal.
	Projected *float64 `json:"projected,omitempty"`
	// DeviationPct is null when the scope was idle (NewActivity).
	DeviationPct *float64 `json:"deviation_pct"`
	NewActivity  bool     `json:"new_activity"`
	Excess       float64  `json:"excess"`

	Severity   Severity   `json:"severity"`
	Confidence Confidence `json:"confidence"`
	Driver     Driver     `json:"driver"`

	// Contributors are the top 3 by excess (empty until computed), without
	// the largest project and agent type: schema version 1 allows 3.
	Contributors []EventContributor `json:"contributors"`
	// RelatedScopes are parent scopes this anomaly explains.
	RelatedScopes []RelatedScope `json:"related_scopes"`
	Budget        Budget         `json:"budget"`

	// Change is set on cost.anomaly.status_changed, and on a resolve made
	// by an action: who changed the status and why.
	Change *EventChange `json:"change,omitempty"`

	Edition Edition `json:"edition"`
	// URL is the anomaly's page in the admin UI; empty when the site URL is
	// not a valid absolute URL.
	URL string `json:"url"`
}

// EventScope is the anomaly's scope, with its name and external_id as
// snapshots.
type EventScope struct {
	Type       ScopeType `json:"type"`
	ID         uint      `json:"id"`
	Name       string    `json:"name"`
	ExternalID string    `json:"external_id"`
}

// EventWindow is the evaluated window. EarlySignal marks a day window
// projected before it ended.
type EventWindow struct {
	Granularity Granularity `json:"granularity"`
	Start       time.Time   `json:"start"`
	End         time.Time   `json:"end"`
	EarlySignal bool        `json:"early_signal"`
}

// EventChange is an action on the anomaly. ActorID is 0 for the system.
// StartsAt and EndsAt are the mute's, for ActionMuted.
type EventChange struct {
	Action   Action     `json:"action"`
	ActorID  uint       `json:"actor_id"`
	Reason   string     `json:"reason"`
	StartsAt *time.Time `json:"starts_at,omitempty"`
	EndsAt   *time.Time `json:"ends_at,omitempty"`
}
