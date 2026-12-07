package palmclient

import (
	"google.golang.org/api/option"
)

const (
	embeddingModelName = "text-embedding-005"
	TextModelName      = "text-bison"
	ChatModelName      = "chat-bison"
)

// Options are the Palm client options
type Options struct {
	EmbeddingModelName string
	TextModelName      string
	ChatModelName      string
	ClientOptions      []option.ClientOption
	// Tyk: REST selects the REST transport (see WithREST).
	REST bool
}

// Option is an option
type Option func(*Options)

// WithEmbeddingModelName sets the default embedding model
func WithEmbeddingModelName(modelName string) Option {
	return func(o *Options) {
		if modelName != "" {
			o.EmbeddingModelName = modelName
		}
	}
}

// WithTextModelName sets the default text model
func WithTextModelName(modelName string) Option {
	return func(o *Options) {
		if modelName != "" {
			o.TextModelName = modelName
		}
	}
}

// WithChatModelName sets the default chat model
func WithChatModelName(modelName string) Option {
	return func(o *Options) {
		if modelName != "" {
			o.ChatModelName = modelName
		}
	}
}

// WithClientOptions sets the client options for the Google API client
func WithClientOptions(opts ...option.ClientOption) Option {
	return func(o *Options) {
		o.ClientOptions = append(o.ClientOptions, opts...)
	}
}

// WithREST makes the client use REST instead of gRPC, for an endpoint gRPC
// cannot reach (an http URL, a base URL with a path prefix); the endpoint
// is then a base URL given with WithClientOptions(option.WithEndpoint(...)).
//
// Tyk: added. The aiplatform v1 PredictionClient is gRPC-only, so REST uses
// the v1beta1 REST client, the API version the Vertex chat SDK (genai) also
// sends over REST.
func WithREST() Option {
	return func(o *Options) {
		o.REST = true
	}
}

func defaultOptions() Options {
	return Options{
		EmbeddingModelName: embeddingModelName,
		TextModelName:      TextModelName,
		ChatModelName:      ChatModelName,
	}
}
