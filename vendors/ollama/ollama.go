package ollamaVendor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/responses"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/embeddings"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms/ollama"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/schema"
	openaiVendor "github.com/TykTechnologies/midsommar/v2/vendors/openai"
	"github.com/TykTechnologies/midsommar/v2/vendors/vendorclient"
)

type Ollama struct{}

const (
	OllamaChatCompletionsEndpoint     = "/api/chat"
	OllamaGenerateCompletionsEndpoint = "/api/generate"
)

func New() models.LLMVendorProvider {
	return &Ollama{}
}

func (v *Ollama) GetTokenCounts(choice *llms.ContentChoice) (int, int, int) {
	promptTokens := helpers.KeyValueOrZero(choice.GenerationInfo, "PromptTokens")
	responseTokens := helpers.KeyValueOrZero(choice.GenerationInfo, "CompletionTokens")
	cacheWriteTokens := helpers.KeyValueOrZero(choice.GenerationInfo, "CacheCreationInputTokens")
	cacheReadTokens := helpers.KeyValueOrZero(choice.GenerationInfo, "CacheReadInputTokens")
	totalTokens := promptTokens + responseTokens + cacheWriteTokens + cacheReadTokens

	return totalTokens, promptTokens, responseTokens
}

func (v *Ollama) GetDriver(LLMConfig *models.LLM, settings *models.LLMSettings, mem schema.Memory, streamingFunc func(ctx context.Context, chunk []byte) error) (llms.Model, error) {
	llm, err := setupOllamaDriver(LLMConfig, settings)
	if err != nil {
		return nil, err
	}

	return llm, nil
}

func (v *Ollama) GetEmbedder(spec *models.EmbedderSpec) (*embeddings.EmbedderImpl, error) {
	var llm embeddings.EmbedderClient
	var err error

	// Guarded by the outbound policy, with the embedder's "Allow internal
	// host" exemption for its own endpoint.
	opts := []ollama.Option{ollama.WithHTTPClient(vendorclient.For(spec.AllowInternalHost, spec.Endpoint))}
	if spec.Endpoint != "" {
		opts = append(opts, ollama.WithServerURL(spec.Endpoint))
	}
	if spec.Model == "" {
		return nil, fmt.Errorf("missing embed model")
	}

	opts = append(opts, ollama.WithModel(spec.Model))
	llm, err = ollama.New(opts...)

	if err != nil {
		return nil, err
	}

	e, err := embeddings.NewEmbedder(llm)
	if err != nil {
		return nil, err
	}

	return e, nil
}

func (v *Ollama) AnalyzeResponse(llm *models.LLM, app *models.App, statusCode int, body []byte, r *http.Request) (*models.LLM, *models.App, models.ITokenResponse, error) {
	if usage, ok := nativeUsage(body); ok {
		return llm, app, usage, nil
	}
	oai := openaiVendor.New()
	return oai.AnalyzeResponse(llm, app, statusCode, body, r)
}

func (v *Ollama) AnalyzeStreamingResponse(llm *models.LLM, app *models.App, statusCode int, resps []byte, r *http.Request, chunks [][]byte) (*models.LLM, *models.App, models.ITokenResponse, error) {
	if usage, ok := nativeUsage(resps); ok {
		return llm, app, usage, nil
	}
	oai := openaiVendor.New()
	return oai.AnalyzeStreamingResponse(llm, app, statusCode, resps, r, chunks)
}

// ollamaChunk is a native Ollama answer (/api/chat, /api/generate), whole or
// one line of its stream. The last one (done: true) carries the usage.
type ollamaChunk struct {
	Model           string `json:"model"`
	Done            *bool  `json:"done"`
	PromptEvalCount int    `json:"prompt_eval_count"`
	EvalCount       int    `json:"eval_count"`
	Message         struct {
		ToolCalls []json.RawMessage `json:"tool_calls"`
	} `json:"message"`
}

// nativeUsage reads the usage of a native Ollama answer: one JSON object, or
// a stream of them, one per line. ok is false for any other shape, such as
// an answer of Ollama's OpenAI-compatible API, which the OpenAI parser
// reads. A stream cut before its done chunk reports no counts.
func nativeUsage(body []byte) (*responses.GenericResponse, bool) {
	g := &responses.GenericResponse{Choices: 1}
	native := false
	add := func(c ollamaChunk) {
		native = true
		if c.Model != "" {
			g.Model = c.Model
		}
		g.ToolCalls += len(c.Message.ToolCalls)
		if *c.Done {
			g.PromptTokens = c.PromptEvalCount
			g.CompletionTokens = c.EvalCount
		}
	}
	var whole ollamaChunk
	if json.Unmarshal(body, &whole) == nil && whole.Done != nil {
		add(whole)
		return g, true
	}
	for _, line := range bytes.Split(body, []byte("\n")) {
		var c ollamaChunk
		if json.Unmarshal(bytes.TrimSpace(line), &c) == nil && c.Done != nil {
			add(c)
		}
	}
	return g, native
}

func (v *Ollama) ProxySetAuthHeader(r *http.Request, llm *models.LLM) error {
	r.Header.Set("Authorization", llm.APIKey)
	return nil
}

func (v *Ollama) ProxyScreenRequest(llm *models.LLM, r *http.Request, isStreamingChannel bool) error {
	oai := openaiVendor.New()
	return oai.ProxyScreenRequest(llm, r, isStreamingChannel)
}

func (v *Ollama) ProvidesEmbedder() bool {
	return true
}

func (v *Ollama) ProvidesChat() bool {
	return true
}

func (v *Ollama) DecisionEndpoint() string {
	return ""
}

func setupOllamaDriver(connDef *models.LLM, llmSettings *models.LLMSettings) (llms.Model, error) {
	// Guarded by the outbound policy, with the LLM's "Allow internal host"
	// exemption for its own endpoint.
	opts := []ollama.Option{ollama.WithHTTPClient(vendorclient.For(connDef.AllowInternalHost, connDef.APIEndpoint))}

	if connDef.APIEndpoint != "" {
		opts = append(opts, ollama.WithServerURL(connDef.APIEndpoint))
	}

	if llmSettings != nil {
		opts = append(opts, ollama.WithModel(llmSettings.ModelName))
	}

	llm, err := ollama.New(opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create ollama driver: %v", err)
	}

	return llm, nil
}
