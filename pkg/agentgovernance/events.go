// Package agentgovernance has the events of coding-agent governance (TAS-98):
// their topics and versioned payloads. Payloads carry ids, names and flags,
// never content, a path or an email address.
package agentgovernance

import (
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
)

// The versions of the payloads. A changed field is a new version and a new
// struct.
const (
	SchemaVersion               = 1
	IntegrityAlertSchemaVersion = 2 // IntegrityAlertV2
)

// The topics. Only Studio raises them.
const (
	TopicIntegrityAlertOpened = eventbridge.AgentGovernanceTopicPrefix + "integrity_alert.opened"
	TopicBypassFindingOpened  = eventbridge.AgentGovernanceTopicPrefix + "bypass_finding.opened"
)

// FlagTooMany is in Flags when an App had more new versions than it can open alerts
// for in a day (models.IntegrityAlertLimit). The event is then about AppID, Kind and
// Namespace: AlertID is 0, and there is no Name, Server, agent or session.
const FlagTooMany = "too_many_changes"

// IntegrityAlertV2 is the payload of TopicIntegrityAlertOpened: a tool
// definition or instruction file needs an administrator's look
// (models.IntegrityAlert). Version 1 had no namespace.
type IntegrityAlertV2 struct {
	SchemaVersion int       `json:"schema_version"` // IntegrityAlertSchemaVersion
	EventID       string    `json:"event_id"`
	Topic         string    `json:"topic"`
	OccurredAt    time.Time `json:"occurred_at"`

	AlertID uint   `json:"alert_id"`
	Kind    string `json:"kind"` // models.IntegrityKind
	// Namespace is the edge's, as models.CanonicalNamespace has it. Each has
	// its own alert of the same tool or file.
	Namespace string   `json:"namespace"`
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

// IntegrityAlertV1 is version 1 of IntegrityAlertV2, which was never sent.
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
