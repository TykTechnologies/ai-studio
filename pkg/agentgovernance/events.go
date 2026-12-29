// Package agentgovernance has the events of coding-agent governance (TAS-98):
// their topics and versioned payloads. Payloads carry ids, names and flags,
// never content, a path or an email address.
package agentgovernance

import (
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
)

// SchemaVersion is the version of the payloads. A changed field is a new
// version and a new struct.
const SchemaVersion = 1

// The topics. Only Studio raises them.
const (
	TopicIntegrityAlertOpened = eventbridge.AgentGovernanceTopicPrefix + "integrity_alert.opened"
	TopicBypassFindingOpened  = eventbridge.AgentGovernanceTopicPrefix + "bypass_finding.opened"
)

// IntegrityAlertV1 is the payload of TopicIntegrityAlertOpened: a tool
// definition or instruction file needs an administrator's look
// (models.IntegrityAlert).
type IntegrityAlertV1 struct {
	SchemaVersion int       `json:"schema_version"`
	EventID       string    `json:"event_id"`
	Topic         string    `json:"topic"`
	OccurredAt    time.Time `json:"occurred_at"`

	AlertID   uint     `json:"alert_id"`
	Kind      string   `json:"kind"` // models.IntegrityKind
	AgentType string   `json:"agent_type"`
	Server    string   `json:"server"` // the tool's MCP server, "" for none
	Name      string   `json:"name"`   // the tool, or the file's base name
	Flags     []string `json:"flags,omitempty"`

	// The first session that had it. UserID 0 is unknown.
	AppID     uint   `json:"app_id"`
	UserID    uint   `json:"user_id"`
	SessionID string `json:"session_id"`

	URL string `json:"url"` // the admin page, "" without a site URL
}

// BypassFindingV1 is the payload of TopicBypassFindingOpened: a coding agent
// seems to be used around the gateway or its policy (models.BypassFinding).
type BypassFindingV1 struct {
	SchemaVersion int       `json:"schema_version"`
	EventID       string    `json:"event_id"`
	Topic         string    `json:"topic"`
	OccurredAt    time.Time `json:"occurred_at"`

	FindingID   uint      `json:"finding_id"`
	Type        string    `json:"type"` // models.BypassType
	Vendor      string    `json:"vendor"`
	AgentType   string    `json:"agent_type"`
	UserID      uint      `json:"user_id"` // 0 when no Studio user was matched
	FirstSeenAt time.Time `json:"first_seen_at"`
	LastSeenAt  time.Time `json:"last_seen_at"`

	URL string `json:"url"` // the admin page, "" without a site URL
}
