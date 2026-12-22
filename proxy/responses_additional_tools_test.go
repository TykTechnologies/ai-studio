package proxy

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// codexBody is the shape of a Codex CLI request: its tools are offered in an
// additional_tools input item, not in top-level tools.
const codexBody = `{"model":"m","input":[
  {"type":"additional_tools","id":"at_1","role":"developer","tools":[
    {"type":"namespace","name":"functions","description":"ns doc","tools":[
      {"type":"custom","name":"exec","description":"exec doc","format":{"type":"grammar","syntax":"lark","definition":"start: /x/"}},
      {"type":"function","name":"wait","description":"wait doc","parameters":{"type":"object","properties":{}}}]},
    {"type":"function","name":"f","description":"f doc","parameters":{}}]},
  {"type":"message","role":"developer","content":[{"type":"input_text","text":"dev rules"}]},
  {"type":"message","role":"user","content":[{"type":"input_text","text":"hello SECRET"}]}
]}`

// Tools offered in an additional_tools item are no messages, exactly like the
// same tools in top-level tools; the other items are screened as before.
func TestResponsesExtractor_AdditionalTools(t *testing.T) {
	want := [][2]string{{"system", "dev rules"}, {"human", "hello SECRET"}}
	assert.Equal(t, want, responsesView(t, codexBody))

	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(codexBody), &body))
	items := body["input"].([]any)
	body["tools"], body["input"] = items[0].(map[string]any)["tools"], items[1:]
	top, err := json.Marshal(body)
	require.NoError(t, err)
	assert.Equal(t, want, responsesView(t, string(top)), "top-level tools")
}

// A redaction elsewhere in the request leaves the item as the client sent it.
func TestResponsesReconstructor_AdditionalToolsUntouched(t *testing.T) {
	out, err := (&OpenAIResponsesMessageReconstructor{}).Reconstruct([]map[string]interface{}{
		{"role": "system", "content": "dev rules"},
		{"role": "human", "content": "hello [REDACTED]"},
	}, []byte(codexBody))
	require.NoError(t, err)
	var before, after struct {
		Input []json.RawMessage `json:"input"`
	}
	require.NoError(t, json.Unmarshal([]byte(codexBody), &before))
	require.NoError(t, json.Unmarshal(out, &after))
	require.Len(t, after.Input, 3)
	assert.JSONEq(t, string(before.Input[0]), string(after.Input[0]))
	assert.Contains(t, string(after.Input[2]), "hello [REDACTED]")
}

// Knowing the item does not open the door to an unknown one beside it.
func TestResponsesExtractor_UnknownItemBesideAdditionalTools(t *testing.T) {
	_, err := (&OpenAIResponsesMessageExtractor{}).ExtractMessages(nil,
		[]byte(`{"input":[{"type":"additional_tools","tools":[]},{"type":"additional_context","text":"x"}]}`))
	assert.ErrorContains(t, err, "additional_context")
}
