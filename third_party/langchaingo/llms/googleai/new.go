// package googleai implements a langchaingo provider for Google AI LLMs.
// See https://ai.google.dev/ for more details.
package googleai

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/callbacks"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/google/generative-ai-go/genai"
)

// ErrMissingAPIKey is returned by New when no API key or credentials are
// given. Tyk: the client never falls back to the environment.
var ErrMissingAPIKey = errors.New("googleai: missing the API key")

// GoogleAI is a type that represents a Google AI API client.
type GoogleAI struct {
	CallbacksHandler callbacks.Handler
	client           *genai.Client
	opts             Options
	model            string // Track current model for reasoning detection
}

var (
	_ llms.Model          = &GoogleAI{}
	_ llms.ReasoningModel = &GoogleAI{}
)

// New creates a new GoogleAI client.
func New(ctx context.Context, opts ...Option) (*GoogleAI, error) {
	clientOptions := DefaultOptions()
	for _, opt := range opts {
		opt(&clientOptions)
	}
	if !clientOptions.EnsureAuthPresent() {
		return nil, ErrMissingAPIKey
	}

	gi := &GoogleAI{
		opts:  clientOptions,
		model: clientOptions.DefaultModel, // Store the default model
	}

	if clientOptions.ThoughtSignatures {
		// Tyk: carry Gemini 3 thought signatures (WithThoughtSignatures).
		o, err := SignatureHTTPClientOption(ctx, clientOptions.ClientOptions, nil)
		if err != nil {
			return gi, err
		}
		clientOptions.ClientOptions = append(clientOptions.ClientOptions, o)
		gi.opts = clientOptions
	} else if clientOptions.APIKey && !clientOptions.OwnHTTPClient {
		// Tyk: an API key client (embeddings) builds its HTTP client too, so
		// the key goes in a header and never in the URL its errors quote
		// (restHTTPClientOption).
		o, err := restHTTPClientOption(ctx, http.DefaultTransport, clientOptions.ClientOptions)
		if err != nil {
			return gi, err
		}
		clientOptions.ClientOptions = append(clientOptions.ClientOptions, o)
		gi.opts = clientOptions
	}

	client, err := genai.NewClient(ctx, withoutCacheConn(clientOptions.ClientOptions)...) // Tyk: see withoutCacheConn.
	if err != nil {
		return gi, err
	}

	gi.client = client
	return gi, nil
}

// Close closes the underlying genai client.
// This should be called when the GoogleAI instance is no longer needed
// to prevent memory leaks from the underlying gRPC connections.
func (g *GoogleAI) Close() error {
	if g.client != nil {
		return g.client.Close()
	}
	return nil
}

// SupportsReasoning implements the ReasoningModel interface.
// Returns true if the current model supports reasoning/thinking tokens.
func (g *GoogleAI) SupportsReasoning() bool {
	// Check the current model (may have been overridden by WithModel option)
	model := g.model
	if model == "" {
		model = g.opts.DefaultModel
	}

	// Gemini 2.0 models support reasoning/thinking capabilities
	if strings.Contains(model, "gemini-2.0") {
		return true
	}

	// Future Gemini 3+ models expected to support reasoning
	if strings.Contains(model, "gemini-3") || strings.Contains(model, "gemini-4") {
		return true
	}

	// Gemini Experimental models may have reasoning capabilities
	if strings.Contains(model, "gemini-exp") && strings.Contains(model, "thinking") {
		return true
	}

	return false
}
