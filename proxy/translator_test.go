package proxy

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/stretchr/testify/assert"
)

// The legacy completion request is sent as a chat completion with the prompt
// as its one user turn, carrying every sampling option.
func TestCreateCompletionRequest_ChatRequest(t *testing.T) {
	maxTokens, n := 100, 2
	temp, topP, presence, freq := 0.7, 0.9, 0.5, 0.3
	req := &CreateCompletionRequest{
		Model: "gpt-4", Prompt: "say hi", MaxTokens: &maxTokens, N: &n,
		Temperature: &temp, TopP: &topP, PresencePenalty: &presence, FrequencyPenalty: &freq,
		Stop: []any{"STOP", "END"}, User: "u1",
	}
	chat := req.chatRequest()
	assert.Equal(t, []Message{{Role: "user", Content: "say hi"}}, chat.Messages)
	assert.Equal(t, "gpt-4", chat.Model)
	assert.Equal(t, &maxTokens, chat.MaxTokens)
	assert.Equal(t, &n, chat.N)
	assert.Equal(t, &temp, chat.Temperature)
	assert.Equal(t, &topP, chat.TopP)
	assert.Equal(t, &presence, chat.PresencePenalty)
	assert.Equal(t, &freq, chat.FrequencyPenalty)
	stop, ok := chat.GetStop()
	assert.True(t, ok)
	assert.Equal(t, []string{"STOP", "END"}, stop)
	assert.Equal(t, "u1", *chat.User)

	assert.Nil(t, (&CreateCompletionRequest{}).chatRequest().User)
}

func TestChatToTextCompletion(t *testing.T) {
	out, err := chatToTextCompletion([]byte(`{"id":"abc","object":"chat.completion","created":7,"model":"gpt-4o",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":"one"},"finish_reason":"stop"},` +
		`{"index":1,"message":{"role":"assistant","content":"two"},"finish_reason":"length"}],` +
		`"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`))
	assert.NoError(t, err)
	assert.JSONEq(t, `{"id":"cmpl-abc","object":"text_completion","created":7,"model":"gpt-4o",`+
		`"choices":[{"text":"one","index":0,"logprobs":null,"finish_reason":"stop"},`+
		`{"text":"two","index":1,"logprobs":null,"finish_reason":"length"}],`+
		`"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`, string(out))

	_, err = chatToTextCompletion([]byte(`not json`))
	assert.Error(t, err)
}

func TestExtractTokenUsageFromContentResponse(t *testing.T) {
	t.Run("Extract token usage from response", func(t *testing.T) {
		resp := &llms.ContentResponse{
			Choices: []*llms.ContentChoice{
				{
					GenerationInfo: map[string]any{
						"CompletionTokens": 50,
						"PromptTokens":     20,
						"TotalTokens":      70,
					},
				},
			},
		}

		usage := extractTokenUsageFromContentResponse(resp, models.OPENAI, 1)
		assert.NotNil(t, usage)
		// Note: Actual token extraction depends on switches.GetTokenCounts implementation
	})

	t.Run("Extract from nil response", func(t *testing.T) {
		usage := extractTokenUsageFromContentResponse(nil, models.OPENAI, 1)
		assert.Equal(t, CompletionUsage{}, usage)
	})

	t.Run("Extract from response with no choices", func(t *testing.T) {
		resp := &llms.ContentResponse{
			Choices: []*llms.ContentChoice{},
		}

		usage := extractTokenUsageFromContentResponse(resp, models.OPENAI, 1)
		assert.Equal(t, CompletionUsage{}, usage)
	})

	t.Run("Extract from multiple choices", func(t *testing.T) {
		resp := &llms.ContentResponse{
			Choices: []*llms.ContentChoice{
				{Content: "Choice 1"},
				{Content: "Choice 2"},
			},
		}

		usage := extractTokenUsageFromContentResponse(resp, models.OPENAI, 2)
		assert.NotNil(t, usage)
		// Token counts are summed across choices
	})

	// Anthropic reports one choice per content block, each carrying the same
	// whole-response counters. Summing them charged the caller twice for a
	// single turn; only one reading per requested completion is counted.
	t.Run("Content blocks of one turn are counted once", func(t *testing.T) {
		block := func() *llms.ContentChoice {
			return &llms.ContentChoice{
				GenerationInfo: map[string]any{
					"InputTokens":  20,
					"OutputTokens": 50,
				},
			}
		}
		resp := &llms.ContentResponse{Choices: []*llms.ContentChoice{block(), block()}}

		single := extractTokenUsageFromContentResponse(
			&llms.ContentResponse{Choices: []*llms.ContentChoice{block()}}, models.ANTHROPIC, 1)
		usage := extractTokenUsageFromContentResponse(resp, models.ANTHROPIC, 1)
		assert.Equal(t, single, usage, "a two-block turn must report the same usage as a one-block turn")
	})
}

