package api

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// A project's expected agent types are in its attributes both ways. An empty
// list in a PATCH is a change; an absent one is not. A Lead may not change them.
func TestProjectAttributes_AgentTypes(t *testing.T) {
	bind := func(body string) *ProjectAttributes {
		var in ProjectInputBody
		require.NoError(t, json.Unmarshal([]byte(`{"data":{"type":"projects","attributes":`+body+`}}`), &in))
		return &in.Data.Attributes
	}
	in := bind(`{"expected_agent_types":["codex"],"agent_type_mismatch_action":"refuse"}`)
	assert.Equal(t, []string{"codex"}, *in.ExpectedAgentTypes)
	assert.Equal(t, models.ProjectAgentTypeRefuse, *in.AgentTypeMismatchAction)
	assert.False(t, leadMayPatch(in))
	assert.False(t, leadMayPatch(bind(`{"agent_type_mismatch_action":"flag"}`)))
	cleared := bind(`{"expected_agent_types":[]}`)
	require.NotNil(t, cleared.ExpectedAgentTypes)
	assert.Empty(t, *cleared.ExpectedAgentTypes)
	assert.False(t, leadMayPatch(cleared))
	assert.Nil(t, bind(`{"default_member_allocation":5}`).ExpectedAgentTypes)

	out := serializeProject(&models.Project{ExpectedAgentTypes: []string{"codex"}, AgentTypeMismatchAction: "refuse"}).Attributes
	assert.Equal(t, []string{"codex"}, out.ExpectedAgentTypes)
	assert.Equal(t, "refuse", out.AgentTypeMismatchAction)
	b, err := json.Marshal(serializeProject(&models.Project{}))
	require.NoError(t, err)
	assert.Contains(t, string(b), `"expected_agent_types":[]`)
}
