// Package spendanomaly detects spend anomalies on the hub (TAS-64): the
// roller keeps hourly rollups per scope, the scheduler evaluates them with
// package detect, and the lifecycle records anomalies and their
// cost.anomaly.* events through a transactional outbox. Everything else
// (notifications, audit, webhooks, plugins) subscribes to the events.
//
// This file is the contract the parts are built to: the shared types, the
// event payload (EventV1, schema/cost_anomaly_v1.json) and the interfaces
// between the parts.
package spendanomaly

import (
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
)

// The statistics types, owned by package detect.
type (
	Sensitivity = detect.Sensitivity
	Severity    = detect.Severity
	Confidence  = detect.Confidence
	Driver      = detect.Driver
	Granularity = detect.Granularity
	Metric      = detect.Metric
	Floors      = detect.Floors
	Verdict     = detect.Verdict
)

// ScopeType is what an anomaly is about. Values are the models.SpendScope*
// constants.
type ScopeType string

const (
	ScopeApp  ScopeType = models.SpendScopeApp
	ScopeTeam ScopeType = models.SpendScopeTeam
	ScopeLLM  ScopeType = models.SpendScopeLLM
	// ScopeOrg is the whole installation (scope id 0).
	ScopeOrg ScopeType = models.SpendScopeOrg
)

// AnomalyType is the rule that raised an anomaly.
type AnomalyType string

const (
	TypeHourly      AnomalyType = models.SpendAnomalyTypeHourly
	TypeDaily       AnomalyType = models.SpendAnomalyTypeDaily
	TypeEarlySignal AnomalyType = models.SpendAnomalyTypeEarlySignal
	TypeNewSpender  AnomalyType = models.SpendAnomalyTypeNewSpender
)

// Status of an anomaly.
type Status string

const (
	StatusOpen         Status = models.SpendAnomalyStatusOpen
	StatusAcknowledged Status = models.SpendAnomalyStatusAcknowledged
	StatusExpected     Status = models.SpendAnomalyStatusExpected
	StatusResolved     Status = models.SpendAnomalyStatusResolved
)

// ResolveReason says why an anomaly was resolved.
type ResolveReason string

const (
	ResolveBackInBand       ResolveReason = models.SpendResolveBackInBand
	ResolveProjectionNotMet ResolveReason = models.SpendResolveProjectionNotMet
	ResolveManual           ResolveReason = models.SpendResolveManual
	ResolveScopeRemoved     ResolveReason = models.SpendResolveScopeRemoved
	ResolveEditionChanged   ResolveReason = models.SpendResolveEditionChanged
)

// Action is what changed an anomaly's status outside detection: an
// administrator or owner action, or a mute created over it.
type Action string

const (
	ActionAcknowledged Action = "acknowledged"
	ActionExpected     Action = "expected"
	ActionResolved     Action = "resolved"
	ActionMuted        Action = "muted"
)

// Edition is the build the event was raised in.
type Edition string

const (
	EditionCommunity  Edition = "community"
	EditionEnterprise Edition = "enterprise"
)

// The event topics, all under TopicPrefix. The lifecycle (S2) reserves the
// prefix, so plugins and edges cannot publish under it, and has the cluster
// relay it to every replica.
const (
	TopicPrefix        = "cost.anomaly."
	TopicOpened        = TopicPrefix + "opened"
	TopicEscalated     = TopicPrefix + "escalated"
	TopicStatusChanged = TopicPrefix + "status_changed"
	TopicResolved      = TopicPrefix + "resolved"
)

// Topics are every cost.anomaly.* topic, in lifecycle order.
var Topics = []string{TopicOpened, TopicEscalated, TopicStatusChanged, TopicResolved}

// Scope identifies a scope. Name and ExternalID are snapshots taken when the
// anomaly is evaluated.
type Scope struct {
	Type       ScopeType
	ID         uint
	Name       string
	ExternalID string
}

// Key is a scope's identity without its snapshots.
type Key struct {
	Type ScopeType
	ID   uint
}

// Key returns the scope's key.
func (s Scope) Key() Key { return Key{Type: s.Type, ID: s.ID} }

// Window is an evaluated UTC window: [Start, End).
type Window struct {
	Granularity Granularity
	Start       time.Time
	End         time.Time
}

// RelatedScope and Budget are stored on the anomaly row as they are carried
// in the event. Contributor is the stored one, EventContributor the event's.
type (
	Contributor      = models.SpendAnomalyStoredContributor
	EventContributor = models.SpendAnomalyContributor
	RelatedScope     = models.SpendAnomalyRelatedScope
	Budget           = models.SpendAnomalyBudget
)

// Candidate is one breach found by a run, after grouping: a parent whose
// excess is explained by an anomalous App is not a candidate, and is listed
// in that App's RelatedScopes instead. So is one explained by an App muted
// for the window.
//
// A run has at most one candidate per scope, currency and window
// (CandidateKey): the anomaly tables are keyed without the metric, since a
// scope has one open anomaly per currency. When more than one metric
// breaches, the evaluator keeps the one MetricPrecedes ranks first (cost,
// then tokens, then requests); the others show in its driver and
// contributors, not as rows of their own.
type Candidate struct {
	Scope    Scope
	Currency string
	Metric   Metric
	Type     AnomalyType
	Window   Window
	// Unpriced: a token or request candidate of a scope with no cost.
	Unpriced bool
	Verdict  Verdict
	// Contributors are the top 3 by excess, then the largest project and
	// agent type. A window's App candidates past the contributor cap (a mass
	// event) carry an empty, non-nil list: not computed. They are not filled
	// later.
	Contributors  []Contributor
	RelatedScopes []RelatedScope
	Budget        *Budget
}

// CandidateKey is what a run has at most one candidate for.
type CandidateKey struct {
	Scope       Key
	Currency    string
	Granularity Granularity
	WindowStart time.Time
}

// Key returns the candidate's CandidateKey.
func (c Candidate) Key() CandidateKey {
	return CandidateKey{Scope: c.Scope.Key(), Currency: c.Currency, Granularity: c.Window.Granularity, WindowStart: c.Window.Start.UTC()}
}

// metricRank orders the metrics for MetricPrecedes; lower wins.
var metricRank = map[Metric]int{detect.MetricCost: 0, detect.MetricTokens: 1, detect.MetricRequests: 2}

// MetricPrecedes reports whether a candidate on metric a is kept over one on
// metric b for the same CandidateKey: cost over tokens over requests. Cost
// is only evaluated for priced scopes, so an unpriced scope breaching on
// both tokens and requests reports tokens. An unknown metric never
// precedes a known one.
func MetricPrecedes(a, b Metric) bool {
	ra, oka := metricRank[a]
	rb, okb := metricRank[b]
	switch {
	case !oka:
		return false
	case !okb:
		return true
	}
	return ra < rb
}

// InBand is a scope evaluated in a run and found within its band. The
// lifecycle counts it towards resolving the scope's open anomaly.
type InBand struct {
	Scope    Scope
	Currency string
	Metric   Metric
	Window   Window
	// Held: an hour of a day that is over its daily band (the completed
	// day's daily verdict or the day in progress's early-signal
	// projection). It counts towards resolving but does not resolve: the
	// anomaly resolves on the first in-band window after the day is back in
	// band (.126).
	Held bool
}

// RunKind is the schedule a run belongs to.
type RunKind string

const (
	RunHourly      RunKind = "hourly"
	RunDaily       RunKind = "daily"
	RunEarlySignal RunKind = "early_signal"
)

// RunResult is the outcome of evaluating one window of every active scope.
// Candidates hold at most one candidate per CandidateKey (see Candidate).
// Muted scopes appear in neither Candidates nor InBand. Lifecycle.Apply
// commits it, with the run's watermark (Window.Start for hourly and daily
// runs, At for early signal), in one transaction.
type RunResult struct {
	Kind RunKind
	// At is when the run evaluated (the clock, or the harness's ?at=).
	At     time.Time
	Window Window
	// Evaluated is how many scope and currency pairs were evaluated.
	Evaluated  int
	Candidates []Candidate
	// ContributorsSkipped is how many candidates were recorded without
	// contributors because the window was past the contributor cap.
	ContributorsSkipped int
	InBand              []InBand
	// Related are parents explained by an App that has an open anomaly
	// (EC-15) or is muted for the window (.124): each is added to the
	// App's open anomaly's related scopes, if it has one.
	Related []Relation
}

// Relation is a related scope to add to a scope's open anomaly.
type Relation struct {
	Scope    Key
	Currency string
	Related  RelatedScope
}
