// package vertex implements a langchaingo provider for Google Vertex AI LLMs,
// including the new Gemini models.
// See https://cloud.google.com/vertex-ai for more details.
package vertex

import (
	"context"
	"errors"

	"cloud.google.com/go/vertexai/genai"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/callbacks"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms/googleai"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms/googleai/internal/palmclient"
)

// Vertex is a type that represents a Vertex AI API client.
//
// Right now, the Vertex Gemini SDK doesn't support embeddings; therefore,
// for embeddings we also hold a palmclient.
type Vertex struct {
	CallbacksHandler callbacks.Handler
	client           *genai.Client
	opts             googleai.Options
	palmClient       *palmclient.PaLMClient
}

var _ llms.Model = &Vertex{}

// New creates a new Vertex client.
func New(ctx context.Context, opts ...googleai.Option) (*Vertex, error) {
	clientOptions := googleai.DefaultOptions()
	for _, opt := range opts {
		opt(&clientOptions)
	}

	if clientOptions.ThoughtSignatures {
		// Tyk: carry Gemini 3 thought signatures (WithThoughtSignatures):
		// gRPC interceptors, or an HTTP client for REST.
		o, err := signatureOptions(ctx, clientOptions.ClientOptions)
		if err != nil {
			return nil, err
		}
		clientOptions.ClientOptions = append(clientOptions.ClientOptions, o...)
	}

	client, err := genai.NewClient(
		ctx,
		clientOptions.CloudProject,
		clientOptions.CloudLocation,
		clientOptions.ClientOptions...)
	if err != nil {
		return nil, err
	}

	palmOpts := []palmclient.Option{
		palmclient.WithEmbeddingModelName(clientOptions.DefaultEmbeddingModel),
		palmclient.WithClientOptions(clientOptions.ClientOptions...),
	}
	if clientOptions.REST {
		// Tyk: embeddings follow the chat client onto REST (URL endpoints).
		palmOpts = append(palmOpts, palmclient.WithREST())
	}
	palmClient, err := palmclient.New(
		ctx,
		clientOptions.CloudProject,
		clientOptions.CloudLocation,
		palmOpts...)
	if err != nil {
		_ = client.Close() // Tyk: do not leave its connections behind.
		return nil, err
	}

	v := &Vertex{
		opts:       clientOptions,
		client:     client,
		palmClient: palmClient,
	}
	return v, nil
}

// Close closes the underlying genai and palm clients.
// This should be called when the Vertex instance is no longer needed
// to prevent memory leaks from the underlying gRPC connections.
func (v *Vertex) Close() error {
	var err error
	if v.client != nil {
		err = v.client.Close()
	}
	// Tyk: upstream's palm client has no Close; its connections stayed open.
	if v.palmClient != nil {
		err = errors.Join(err, v.palmClient.Close())
	}
	return err
}
