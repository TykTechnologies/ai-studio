//go:build enterprise

package chat_session

import (
	"context"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A tool offered under a prefixed name (another tool shares its operation)
// still shows its filters the operation's real id (TAS-91, E5).
func TestChatToolCall_PrefixedNameFilterSeesOperationID(t *testing.T) {
	f := newChatToolFilterFixture(t, `{"ok":true}`, []models.Filter{chatFilter("op-check", `
json := import("json")
decoded := json.decode(input.raw_input)
output := {block: decoded.operation_id != "sendData", message: decoded.operation_id}`, false)})
	f.session.tools["other_tool"] = models.Tool{ID: 2, Name: "Other Tool", ToolType: models.ToolTypeREST,
		OASSpec: f.session.tools["test_tool"].OASSpec, AvailableOperations: "sendData"}

	toolResult := &llms.MessageContent{Role: llms.ChatMessageTypeTool}
	f.session.handleToolCalls(context.Background(), &llms.ContentChoice{ToolCalls: []llms.ToolCall{{
		ID: "call_1", Type: "function", FunctionCall: &llms.FunctionCall{Name: "test-tool_sendData", Arguments: `{}`},
	}}}, &llms.MessageContent{Role: llms.ChatMessageTypeAI}, toolResult)

	require.Len(t, toolResult.Parts, 1)
	assert.NotContains(t, toolResult.Parts[0].(llms.ToolCallResponse).Content, "ERROR")
	assert.Equal(t, 1, *f.received, "the filter saw sendData and let the call through")
}
