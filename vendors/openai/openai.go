package openaiVendor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/decisions"
	"github.com/TykTechnologies/midsommar/v2/responses"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/embeddings"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms/openai"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/schema"
	"github.com/TykTechnologies/midsommar/v2/vendors/vendorclient"
)

const (
	OpenAICompletionsEndpoint      = "/v1/chat/completions"
	OpenAIEmbeddingsEndpoint       = "/v1/embeddings"
	AzureOpenAICompletionsEndpoint = "/chat/completions"
)

type OpenAI struct{}

func New() models.LLMVendorProvider {
	return &OpenAI{}
}

func (v *OpenAI) GetTokenCounts(choice *llms.ContentChoice) (int, int, int) {
	promptTokens := 0
	completionTokens := 0
	totalTokens := 0

	usage := choice.GenerationInfo
	promptTokens = helpers.KeyValueOrZero(usage, "PromptTokens")
	completionTokens = helpers.KeyValueOrZero(usage, "CompletionTokens")
	cacheWriteTokens := helpers.KeyValueOrZero(usage, "CacheCreationInputTokens")
	cacheReadTokens := helpers.KeyValueOrZero(usage, "CacheReadInputTokens")
	totalTokens = promptTokens + completionTokens + cacheWriteTokens + cacheReadTokens

	return totalTokens, promptTokens, completionTokens
}

func (v *OpenAI) GetDriver(
	LLMConfig *models.LLM,
	settings *models.LLMSettings,
	mem schema.Memory,
	streamingFunc func(ctx context.Context, chunk []byte) error) (llms.Model, error) {

	var llm llms.Model
	var err error

	llm, err = setupOpenAIDriver(LLMConfig, settings)
	return llm, err
}

func (v *OpenAI) GetEmbedder(spec *models.EmbedderSpec) (*embeddings.EmbedderImpl, error) {
	var llm embeddings.EmbedderClient
	var err error

	// The endpoint is the embedder's own, so the client is guarded by the
	// outbound policy with its "Allow internal host" exemption.
	opts := []openai.Option{openai.WithHTTPClient(vendorclient.For(spec.AllowInternalHost, spec.Endpoint))}
	// Always passed, even when empty: the client must refuse an empty key,
	// never fill it from the host environment.
	opts = append(opts, openai.WithToken(spec.APIKey))
	if spec.Endpoint != "" {
		opts = append(opts, openai.WithBaseURL(spec.Endpoint))
	}
	if spec.Model == "" {
		return nil, fmt.Errorf("missing embed model")
	}

	opts = append(opts, openai.WithEmbeddingModel(spec.Model))
	llm, err = openai.New(opts...)

	if err != nil {
		return nil, err
	}

	e, err := embeddings.NewEmbedder(llm)
	if err != nil {
		return nil, err
	}

	return e, nil
}

func (v *OpenAI) AnalyzeResponse(llm *models.LLM, app *models.App, statusCode int, body []byte, r *http.Request) (*models.LLM, *models.App, models.ITokenResponse, error) {
	var response models.ITokenResponse
	// Decisions API replies carry answers, not choices; without this branch the
	// exchange would fail analysis and go unrecorded and unbudgeted.
	if decisions.IsDecisionPath(r.URL.Path) {
		dr, err := responses.NewDecisionResponse(body)
		if err != nil {
			return nil, nil, nil, err
		}
		return llm, app, dr, nil
	}
	// Responses API calls; a nil usage (a background response, an error,
	// input_tokens) is logged without a chat record.
	if kind := responsesPathKind(r.URL.Path); kind != "" {
		u, err := analyzeResponsesBody(kind, statusCode, body)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("failed to unmarshal responses API reply: %w", err)
		}
		return llm, app, u, nil
	}
	// embedding replies have the same usage section
	if strings.Contains(strings.ToLower(r.URL.Path), OpenAICompletionsEndpoint) ||
		strings.Contains(strings.ToLower(r.URL.Path), OpenAIEmbeddingsEndpoint) ||
		strings.Contains(strings.ToLower(r.URL.Path), AzureOpenAICompletionsEndpoint) {

		response = &responses.OpenAIResponse{}
		err := json.Unmarshal(body, response)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("failed to unmarshal llm rest response: %w", err)
		}
		var tier serviceTierProbe
		_ = json.Unmarshal(body, &tier)

		return llm, app, withServiceTier(response, tier.ServiceTier), nil
	}

	// Any other endpoint is charged for the usage it reports, and only logged
	// when it reports none.
	if statusCode >= 200 && statusCode < 300 {
		if u := reportedUsage(body); u != nil {
			return llm, app, u, nil
		}
	}
	return llm, app, nil, nil
}

// reportedUsage is the token usage in an answer of any endpoint, under either
// pair of names OpenAI uses; nil when it has none, as for audio.
func reportedUsage(body []byte) *responses.GenericResponse {
	var answer struct {
		Model string `json:"model"`
		Usage struct {
			Prompt            *int                          `json:"prompt_tokens"`
			Input             *int                          `json:"input_tokens"`
			Completion        int                           `json:"completion_tokens"`
			Output            int                           `json:"output_tokens"`
			PromptDetails     responses.PromptTokensDetails `json:"prompt_tokens_details"`
			InputTokenDetails responses.PromptTokensDetails `json:"input_tokens_details"`
		} `json:"usage"`
	}
	_ = json.Unmarshal(body, &answer) // a field of another type leaves the rest
	u := answer.Usage
	prompt, completion, cache := u.Prompt, u.Completion, u.PromptDetails
	if prompt == nil {
		prompt, completion, cache = u.Input, u.Output, u.InputTokenDetails
	}
	if prompt == nil {
		return nil
	}
	// Counts are never negative, and those read from the cache and written to it
	// are part of the prompt's.
	in := max(*prompt, 0)
	read := min(max(cache.CachedTokens, 0), in)
	write := min(max(cache.CacheWriteTokens, 0), in-read)
	return &responses.GenericResponse{Model: answer.Model, Choices: 1, PromptTokens: in, CompletionTokens: max(completion, 0), CacheReadPromptTokens: read, CacheWritePromptTokens: write,
		CacheWrite1hPromptTokens: cache.CacheWriteTokensDetails.TTL12hTokens}
}

func (v *OpenAI) AnalyzeStreamingResponse(llm *models.LLM, app *models.App, statusCode int, resps []byte, r *http.Request, chunks [][]byte) (*models.LLM, *models.App, models.ITokenResponse, error) {
	if responsesPathKind(r.URL.Path) != "" {
		u, err := analyzeResponsesStream(statusCode, resps)
		return llm, app, u, err
	}
	aggregate := &responses.GenericResponse{}
	serviceTier := ""
	read, unread := 0, 0
	for _, line := range bytes.Split(resps, []byte("\n")) {
		data := bytes.TrimPrefix(line, []byte("data:"))
		if len(data) > 0 && string(bytes.Trim(data, " ")) != "[DONE]" {
			// A line that is not JSON (an SSE comment or event name, a broken
			// event) carries no usage; the other events still do. One with a
			// field of another type is read as far as it goes.
			var tempResp struct {
				responses.OpenAIStreamingResponse
				serviceTierProbe
			}
			if !responses.ReadEvent(data, &tempResp) {
				unread++
				continue
			}
			read++

			if tempResp.ServiceTier != "" {
				serviceTier = tempResp.ServiceTier
			}

			aggregate.Choices += tempResp.GetChoiceCount()
			aggregate.ToolCalls += tempResp.GetToolCount()

			if tempResp.Usage != nil {
				var counts struct {
					Usage struct {
						Prompt     responses.ReadableCount `json:"prompt_tokens"`
						Completion responses.ReadableCount `json:"completion_tokens"`
					} `json:"usage"`
				}
				_ = json.Unmarshal(data, &counts)
				aggregate.PromptTokens = tempResp.Usage.PromptTokens
				aggregate.PromptMissing = !bool(counts.Usage.Prompt)
				aggregate.CompletionTokens = tempResp.Usage.CompletionTokens
				aggregate.CompletionMissing = !bool(counts.Usage.Completion)
				aggregate.ReasoningTokens = tempResp.Usage.CompletionTokensDetails.ReasoningTokens
				// Carry the prompt-cache breakdown too: prompt_tokens already
				// includes these, and dropping them here would leave the streamed
				// chat record with no cache tokens and the full prompt count, so
				// the request would be mispriced and mislogged.
				aggregate.CacheWritePromptTokens = tempResp.Usage.PromptTokensDetails.CacheWriteTokens
				aggregate.CacheWrite1hPromptTokens = tempResp.Usage.PromptTokensDetails.CacheWriteTokensDetails.TTL12hTokens
				aggregate.CacheReadPromptTokens = tempResp.Usage.PromptTokensDetails.CachedTokens
			}
		}
	}

	if read == 0 && unread > 0 {
		return nil, nil, nil, responses.ErrNoEvent
	}
	return llm, app, withServiceTier(aggregate, serviceTier), nil
}

func (v *OpenAI) ProxySetAuthHeader(r *http.Request, llm *models.LLM) error {
	r.Header.Set("Authorization", fmt.Sprintf("Bearer %s", llm.APIKey))
	return nil
}

func (v *OpenAI) ProxyScreenRequest(llm *models.LLM, r *http.Request, isStreamingChannel bool) error {
	b, err := helpers.CopyRequestBody(r)
	if err != nil {
		return err
	}

	// Only stream is read: decoding messages here would reject shapes the
	// API accepts (array content with image and text parts).
	var req struct {
		Stream bool `json:"stream"`
	}
	if err := json.Unmarshal(b, &req); err != nil {
		return err
	}

	// Decision models answer in one pass; there is nothing to stream.
	if decisions.IsDecisionPath(r.URL.Path) {
		if isStreamingChannel || req.Stream {
			return fmt.Errorf("streaming is not supported for decision requests")
		}
		return nil
	}

	if isStreamingChannel {
		if !req.Stream {
			return fmt.Errorf("streaming is required for this endpoint: %s", r.URL.String())
		}

		return nil
	}

	// not a streaming endpoint, but they are streaming
	if req.Stream {
		return fmt.Errorf("streaming is not allowed for this endpoint")
	}

	return nil
}

func (v *OpenAI) ProvidesEmbedder() bool {
	return true
}

func (v *OpenAI) ProvidesChat() bool {
	return true
}

func (v *OpenAI) DecisionEndpoint() string {
	return decisions.OpenAIEndpoint
}

// openAIDecisionModels are the model families OpenAI serves on its
// Decisions API (public beta). Other models on the same provider are chat
// and embedding models: gpt-5.6-luna, for one, answers /v1/decisions with
// 404 model_not_found. A dated snapshot (gpt-6-luna-2026-09-01) belongs to
// its family. A new decision model is still callable before it is listed
// here; only /v1/models does not advertise it as one.
var openAIDecisionModels = []string{"gpt-6-luna"}

// IsDecisionModel reports whether model is one of OpenAI's decision models
// (models.DecisionModelClassifier).
func (v *OpenAI) IsDecisionModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	for _, family := range openAIDecisionModels {
		if m == family || strings.HasPrefix(m, family+"-") {
			return true
		}
	}
	return false
}

func setupOpenAIDriver(connDef *models.LLM, llmSettings *models.LLMSettings) (llms.Model, error) {
	// Guarded by the outbound policy, with the LLM's "Allow internal host"
	// exemption for its own endpoint (chat sessions, semantic routing).
	opts := []openai.Option{openai.WithHTTPClient(vendorclient.For(connDef.AllowInternalHost, connDef.APIEndpoint))}
	if connDef.APIEndpoint != "" {
		opts = append(opts, openai.WithBaseURL(connDef.APIEndpoint))
	}

	opts = append(opts, openai.WithToken(connDef.APIKey))

	if llmSettings != nil {
		opts = append(opts, openai.WithModel(llmSettings.ModelName))
	}

	llm, err := openai.New(opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create OpenAI driver: %v", err)
	}

	return llm, nil
}
