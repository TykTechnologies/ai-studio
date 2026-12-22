package proxy

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails/segments"
)

const toolSearchBody = `{"model":"m","tools":[{"type":"tool_search","execution":"client"}],"input":[
  {"role":"user","content":"look it up"},
  {"type":"tool_search_call","id":"tsc_1","call_id":"c1","status":"completed","execution":"client","arguments":{"query":"find SECRET","limit":5,"in":["a"]}},
  {"type":"tool_search_output","id":"tso_1","call_id":"c1","status":"completed","execution":"client","tools":[{"type":"namespace","name":"mcp__x","description":"d","tools":[{"type":"function","name":"lookup","description":"Looks up."}]}]}
]}`

// A tool search's arguments are screened as the model's call; the tools it
// found are no messages, like the tools of the request.
func TestResponsesExtractor_ToolSearch(t *testing.T) {
	assert.Equal(t, [][2]string{{"human", "look it up"}, {"ai", "a"}, {"ai", "find SECRET"}}, responsesView(t, toolSearchBody))

	_, slots, err := responsesSlots([]byte(toolSearchBody))
	require.NoError(t, err)
	assert.Equal(t, "tool_search", slots[2].tool.Name)
	assert.Equal(t, "c1", slots[2].tool.CallID)
	assert.True(t, slots[2].tool.Call)

	assert.NoError(t, segments.CheckToolPairing(segments.FormatOpenAIResponses, []byte(toolSearchBody)))
}

func TestResponsesReconstructor_ToolSearch(t *testing.T) {
	out, err := (&OpenAIResponsesMessageReconstructor{}).Reconstruct([]map[string]interface{}{
		{"role": "human", "content": "look it up"}, {"role": "ai", "content": "a"}, {"role": "ai", "content": "find [REDACTED]"},
	}, []byte(toolSearchBody))
	require.NoError(t, err)
	var before, after struct {
		Input []json.RawMessage `json:"input"`
	}
	require.NoError(t, json.Unmarshal([]byte(toolSearchBody), &before))
	require.NoError(t, json.Unmarshal(out, &after))
	assert.JSONEq(t, `{"type":"tool_search_call","id":"tsc_1","call_id":"c1","status":"completed","execution":"client","arguments":{"query":"find [REDACTED]","limit":5,"in":["a"]}}`, string(after.Input[1]))
	assert.JSONEq(t, string(before.Input[2]), string(after.Input[2]))
}
