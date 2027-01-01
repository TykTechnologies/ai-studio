package scripting

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/guardrails/templates"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

// responsesInput is a Responses request as the proxy hands it to guardrails:
// a developer message is system text marked Developer.
func responsesInput(appID int64, msgs ...chatMsg) *ScriptInput {
	in := &ScriptInput{RawInput: "{}", Format: "openai_responses", VendorName: "openai", Context: app(appID)}
	for _, m := range msgs {
		var out llms.MessageContent
		var tool MessageTool
		switch m.Role {
		case "developer":
			out, tool.Developer = systemMsg(m.Content), true
		case "system":
			out = systemMsg(m.Content)
		default:
			out = userMsg(m.Content)
		}
		in.Messages, in.MessageTools = append(in.Messages, out), append(in.MessageTools, tool)
	}
	return in
}

// A tool call's goal is the user's message; a developer message is part of
// the system prompt there, whether it comes before or after the user's.
func TestGuardrailMessageRoles_Goal(t *testing.T) {
	for _, msgs := range [][]chatMsg{
		{{Role: "developer", Content: "rules"}, {Role: "user", Content: "book a flight"}},
		{{Role: "user", Content: "book a flight"}, {Role: "developer", Content: "rules"}},
	} {
		in := responsesInput(7, msgs...)
		in.Messages = append(in.Messages, llms.MessageContent{Role: llms.ChatMessageTypeAI, Parts: []llms.ContentPart{llms.TextPart(`{"to":"x"}`)}})
		in.MessageTools = append(in.MessageTools, MessageTool{Name: "pay", CallID: "fc_1", Call: true})
		p := exfilProvider(guardrails.Capabilities{ToolSegments: true, WantsGoal: true})
		f := toolCallFilter(t, p, guardrails.ActionLog, map[string]any{"tool_calls": map[string]any{"scan": true, "include_system": true}})
		runInput(t, f, in)
		var goal *guardrails.SegmentContext
		for _, s := range p.seen() {
			if s.Kind == guardrails.KindToolCall {
				goal = s.Context
			}
		}
		require.NotNil(t, goal)
		assert.Equal(t, guardrails.SegmentContext{UserGoal: "book a flight", System: "rules"}, *goal)
	}
}

// Trusted prompt templates place a Responses developer message with the
// system messages, as on Chat Completions (TestTemplates_DeveloperMessage).
func TestGuardrailMessageRoles_TemplatePlacement(t *testing.T) {
	sys := prReviewTemplate(1)
	sys.Placement = templates.Placement{Role: templates.RoleSystem, Message: templates.MessageFirst, Anchor: templates.AnchorBoth}
	withTemplates(t, &fakeTemplates{byApp: map[uint][]*templates.Template{1: {sys}}})
	run := func(msgs ...chatMsg) bool {
		f := injFilter(t, &injFake{}, map[string]any{"template_backstop": guardrails.BackstopOff})
		return runInput(t, f, responsesInput(1, msgs...)).Block
	}
	dev, user := chatMsg{Role: "developer", Content: reviewPrompt(tplDiff)}, chatMsg{Role: "user", Content: "go"}
	assert.False(t, run(dev, user), "a system template matches it")
	assert.True(t, run(chatMsg{Role: "system", Content: "You are terse."}, dev, user), "it is not the first system message")

	withTemplates(t, &fakeTemplates{byApp: map[uint][]*templates.Template{1: {prReviewTemplate(2)}}})
	assert.True(t, run(dev, user), "a user template does not match it")
}
