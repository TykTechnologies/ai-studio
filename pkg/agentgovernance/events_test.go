package agentgovernance_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentgovernance"
	"github.com/TykTechnologies/midsommar/v2/pkg/cluster"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
)

// Only Studio raises these topics, and every replica gets them.
func TestTopicsAreReserved(t *testing.T) {
	for _, topic := range []string{agentgovernance.TopicIntegrityAlertOpened, agentgovernance.TopicBypassFindingOpened} {
		assert.True(t, eventbridge.IsAgentGovernanceTopic(topic), topic)
		assert.NotEmpty(t, eventbridge.PluginPublishRefusal(topic), topic)
		assert.True(t, cluster.RelayedByDefault(eventbridge.Event{Topic: topic, Dir: eventbridge.DirLocal}), topic)
		assert.False(t, cluster.RelayedByDefault(eventbridge.Event{Topic: topic, Dir: eventbridge.DirLocal, FromEdge: true}), topic)
	}
	assert.False(t, eventbridge.IsAgentGovernanceTopic("agent.governancex"))
	assert.Empty(t, eventbridge.PluginPublishRefusal("agent.other"))
}

// The payloads are frozen: a change here needs a new schema_version.
func TestPayloads(t *testing.T) {
	at := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	for want, ev := range map[string]any{
		`{"schema_version":1,"event_id":"e","topic":"agent.governance.integrity_alert.opened","occurred_at":"2026-12-29T08:00:00Z",
		  "alert_id":7,"kind":"tool_definition","agent_type":"codex","server":"jira","name":"search","flags":["bidi"],
		  "app_id":1,"user_id":2,"session_id":"s","url":"https://studio.example.com/x"}`: agentgovernance.IntegrityAlertV1{
			SchemaVersion: agentgovernance.SchemaVersion, EventID: "e", Topic: agentgovernance.TopicIntegrityAlertOpened, OccurredAt: at,
			AlertID: 7, Kind: "tool_definition", AgentType: "codex", Server: "jira", Name: "search", Flags: []string{"bidi"},
			AppID: 1, UserID: 2, SessionID: "s", URL: "https://studio.example.com/x"},
		`{"schema_version":2,"event_id":"e","topic":"agent.governance.integrity_alert.opened","occurred_at":"2026-12-29T08:00:00Z",
		  "alert_id":7,"kind":"tool_definition","namespace":"default","agent_type":"codex","server":"jira","name":"search","flags":["bidi"],
		  "app_id":1,"user_id":2,"session_id":"s","url":"https://studio.example.com/x"}`: agentgovernance.IntegrityAlertV2{
			SchemaVersion: agentgovernance.IntegrityAlertSchemaVersion, EventID: "e", Topic: agentgovernance.TopicIntegrityAlertOpened, OccurredAt: at,
			AlertID: 7, Kind: "tool_definition", Namespace: models.DefaultNamespace, AgentType: "codex", Server: "jira", Name: "search", Flags: []string{"bidi"},
			AppID: 1, UserID: 2, SessionID: "s", URL: "https://studio.example.com/x"},
		`{"schema_version":1,"event_id":"e","topic":"agent.governance.bypass_finding.opened","occurred_at":"2026-12-29T08:00:00Z",
		  "finding_id":9,"type":"not_on_gateway","vendor":"anthropic","agent_type":"claude_code","user_id":2,
		  "first_seen_at":"2026-12-29T08:00:00Z","last_seen_at":"2026-12-29T08:00:00Z","url":""}`: agentgovernance.BypassFindingV1{
			SchemaVersion: agentgovernance.SchemaVersion, EventID: "e", Topic: agentgovernance.TopicBypassFindingOpened, OccurredAt: at,
			FindingID: 9, Type: "not_on_gateway", Vendor: "anthropic", AgentType: "claude_code", UserID: 2, FirstSeenAt: at, LastSeenAt: at},
	} {
		got, err := json.Marshal(ev)
		require.NoError(t, err)
		assert.JSONEq(t, want, string(got))
	}
	for _, ev := range []any{agentgovernance.IntegrityAlertV1{}, agentgovernance.IntegrityAlertV2{}} {
		got, err := json.Marshal(ev)
		require.NoError(t, err)
		assert.NotContains(t, string(got), "flags", "left out when there are none")
	}
}
