package agentspan

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
)

func attrs(c *agentident.Call) map[string]string {
	out := map[string]string{}
	for _, kv := range Attributes(c) {
		out[string(kv.Key)] = kv.Value.AsString()
	}
	return out
}

func TestAttributes(t *testing.T) {
	assert.Empty(t, attrs(nil))
	assert.Empty(t, attrs(&agentident.Call{Agent: agentident.Goose, SessionID: "20261222_1", Autonomy: agentident.AutonomyUnknown}))
	assert.Equal(t, map[string]string{
		"tyk.turn.id":                    "t-1",
		"tyk.session.parent_external_id": "ses_parent01",
		"tyk.subagent.id":                "a_1",
		"tyk.request.class":              "subagent",
		"tyk.session.autonomy":           "autonomous",
	}, attrs(&agentident.Call{Agent: agentident.OpenCode, TurnID: "t-1", ParentSessionID: "ses_parent01", SubagentID: "a_1",
		RequestClass: agentident.ClassSubagent, Autonomy: agentident.AutonomyAutonomous}))
	assert.Equal(t, map[string]string{"tyk.session.autonomy": "supervised"}, attrs(&agentident.Call{Autonomy: agentident.AutonomySupervised}))
}

func TestAttributes_BadValuesAreLeftOut(t *testing.T) {
	for _, bad := range []string{"", strings.Repeat("a", 65), "fix the login bug", "a\nb", "é", "/home/me", "<x>"} {
		assert.Empty(t, attrs(&agentident.Call{TurnID: bad, ParentSessionID: bad, SubagentID: bad, RequestClass: bad, Autonomy: bad}), "%q", bad)
	}
	assert.Len(t, attrs(&agentident.Call{TurnID: strings.Repeat("a", 64)}), 1)
}
