package models

// RequestClass is what a harness makes a call for, as it says itself.
type RequestClass string

const (
	RequestClassMain       RequestClass = "main"
	RequestClassSubagent   RequestClass = "subagent"
	RequestClassCompaction RequestClass = "compaction"
	RequestClassAuxiliary  RequestClass = "auxiliary"
)

// Autonomy is how closely a person follows an agent's session. It is derived
// from what the harness exposes. It never grants or raises a limit; may stop
// a session earlier (SessionCap).
type Autonomy string

const (
	AutonomyInteractive Autonomy = "interactive"
	AutonomySupervised  Autonomy = "supervised"
	AutonomyAutonomous  Autonomy = "autonomous"
	AutonomyUnknown     Autonomy = "unknown"
)

// AgentTypeMismatch flags a call whose agent type its project does not
// expect (Project.ExpectedAgentTypes). How far the type can be trusted is
// the record's agent_type_source.
type AgentTypeMismatch string

const (
	AgentTypeMismatchUnexpected AgentTypeMismatch = "unexpected" // not one of the expected types
	AgentTypeMismatchUnknown    AgentTypeMismatch = "unknown"    // no agent type
)

// AgentVersionFlag flags a call from an agent version the catalog does not
// accept (CatalogAgentType).
type AgentVersionFlag string

const (
	AgentVersionBelowMin AgentVersionFlag = "below_min"
	AgentVersionBlocked  AgentVersionFlag = "blocked"
)

// AgentCall is the coding-agent part of an LLMChatRecord, next to the agent
// type, managed policy and session id of its AnalyticsIdentity. It is
// embedded, so its columns sit on the table. Every column is nullable, and
// empty or NULL when unknown.
type AgentCall struct {
	// TurnID is the user prompt the call belongs to, only when the harness
	// names it. ParentSessionID is the session that started this one.
	TurnID          string       `gorm:"size:255"`
	ParentSessionID string       `gorm:"size:255"`
	RequestClass    RequestClass `gorm:"size:16"`
	Autonomy        Autonomy     `gorm:"size:16"`
	// ReasoningTokens is how many of ResponseTokens were spent on reasoning;
	// NULL when the vendor did not say. An async batch has the sum over the
	// results that did.
	ReasoningTokens *int
	// ManagedPolicyChecksum completes the identity's managed policy. It is
	// kept on chat records only: drift from the published policy is read
	// from LLM calls, not from proxy logs or tool calls.
	ManagedPolicyChecksum string            `gorm:"size:128"`
	AgentTypeMismatch     AgentTypeMismatch `gorm:"size:16"`
	AgentVersionFlag      AgentVersionFlag  `gorm:"size:16"`
	// SessionBinding is where the record's session id came from, for its
	// work unit (SessionBatch). It is not stored on the record.
	SessionBinding WorkUnitBinding `gorm:"-" json:"-"`
	// Client is the client that sent the call when no agent type is known
	// (agentident.Client.String), for the agent type catalog. It is not
	// stored on the record.
	Client string `gorm:"-" json:"-"`
}

// Known reports whether c is one of the values above; an edge's values are
// untrusted.
func (c RequestClass) Known() bool {
	switch c {
	case RequestClassMain, RequestClassSubagent, RequestClassCompaction, RequestClassAuxiliary:
		return true
	}
	return false
}

// Known reports whether a is one of the values above.
func (a Autonomy) Known() bool {
	switch a {
	case AutonomyInteractive, AutonomySupervised, AutonomyAutonomous, AutonomyUnknown:
		return true
	}
	return false
}

// Known reports whether m is one of the values above.
func (m AgentTypeMismatch) Known() bool {
	return m == AgentTypeMismatchUnexpected || m == AgentTypeMismatchUnknown
}
