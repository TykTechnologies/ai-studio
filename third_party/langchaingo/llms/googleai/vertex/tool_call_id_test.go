package vertex

// Tyk: tests for the tool call IDs convertCandidates sets.

import (
	"testing"

	"cloud.google.com/go/vertexai/genai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Gemini gives function calls no ID; each one gets its own, so a caller that
// pairs calls with results by ID (Studio Chat) runs them.
func TestConvertCandidates_ToolCallsGetIDs(t *testing.T) {
	resp, err := convertCandidates([]*genai.Candidate{{Content: &genai.Content{Role: "model", Parts: []genai.Part{
		genai.FunctionCall{Name: "f", Args: map[string]any{"x": 1.0}},
		genai.FunctionCall{Name: "g", Args: map[string]any{}},
	}}}}, nil)
	require.NoError(t, err)
	calls := resp.Choices[0].ToolCalls
	require.Len(t, calls, 2)
	for _, c := range calls {
		assert.Regexp(t, `^call_[0-9a-f]{16}$`, c.ID)
	}
	assert.NotEqual(t, calls[0].ID, calls[1].ID)
	assert.JSONEq(t, `{"x":1}`, calls[0].FunctionCall.Arguments)
}
