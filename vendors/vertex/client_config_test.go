package vertexVendor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms/googleai"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms/googleai/vertex"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
)

// appliedOptions applies opts and returns the client endpoints they set and
// whether they select REST.
func appliedOptions(opts []googleai.Option) (endpoints []string, rest bool) {
	o := googleai.DefaultOptions()
	for _, opt := range opts {
		opt(&o)
	}
	want := reflect.TypeOf(option.WithEndpoint(""))
	for _, co := range o.ClientOptions {
		if reflect.TypeOf(co) == want {
			endpoints = append(endpoints, reflect.ValueOf(co).String())
		}
	}
	return endpoints, o.REST
}

func TestClientConfig(t *testing.T) {
	for _, tc := range []struct {
		endpoint, project, location, host string
		rest                              bool
	}{
		{"my-proj:us-central1", "my-proj", "us-central1", "us-central1-aiplatform.googleapis.com:443", false},
		{"my-proj:us", "my-proj", "us", "aiplatform.us.rep.googleapis.com:443", false},
		{"my-proj:eu", "my-proj", "eu", "aiplatform.eu.rep.googleapis.com:443", false},
		{" my-proj:global ", "my-proj", "global", "aiplatform.googleapis.com:443", false},
		{"example.com:my-proj:europe-west4", "example.com:my-proj", "europe-west4", "europe-west4-aiplatform.googleapis.com:443", false},
		{"https://vertex.example/v1/projects/my-proj/locations/eu", "my-proj", "eu", "https://vertex.example", true},
		{"http://127.0.0.1:9/gw/vertex/projects/example.com:p/locations/global/", "example.com:p", "global", "http://127.0.0.1:9/gw/vertex", true},
	} {
		project, location, opts, err := clientConfig(tc.endpoint)
		require.NoError(t, err, tc.endpoint)
		assert.Equal(t, tc.project, project, tc.endpoint)
		assert.Equal(t, tc.location, location, tc.endpoint)
		endpoints, rest := appliedOptions(opts)
		assert.Equal(t, []string{tc.host}, endpoints, tc.endpoint)
		assert.Equal(t, tc.rest, rest, tc.endpoint)
	}
}

func TestClientConfig_Invalid(t *testing.T) {
	for endpoint, want := range map[string]error{
		"":                                  ErrInvalidEndpoint,
		"my-proj":                           ErrInvalidEndpoint,
		"a:b:c":                             ErrInvalidEndpoint,
		"https://vertex.example/projects/p": ErrInvalidEndpoint,
		"https://vertex.example":            ErrClientNoProjectLocation,
		"https://vertex.example/v1/":        ErrClientNoProjectLocation,
		"ftp://vertex.example/projects/p/locations/l": ErrInvalidEndpoint,
	} {
		_, _, _, err := clientConfig(endpoint)
		assert.ErrorIs(t, err, want, endpoint)
	}
	_, err := setupVertexDriver(&models.LLM{Vendor: models.VERTEX, APIEndpoint: "https://vertex.example"}, nil)
	assert.ErrorIs(t, err, ErrClientNoProjectLocation)
	_, err = setupVertexEmbedClient(&models.EmbedderSpec{Vendor: models.VERTEX, Endpoint: "https://vertex.example"})
	assert.ErrorIs(t, err, ErrClientNoProjectLocation)
}

// The SDKs put their default {location}-aiplatform.googleapis.com endpoint
// before the caller's options; the gRPC chat and embeddings clients must
// dial the host clientConfig names instead (none of these exist as
// {location}-aiplatform.googleapis.com).
func TestClientConfig_GRPCDialsConfiguredHost(t *testing.T) {
	for endpoint, want := range map[string]string{
		"p:eu":           "aiplatform.eu.rep.googleapis.com:443",
		"p:us":           "aiplatform.us.rep.googleapis.com:443",
		"p:global":       "aiplatform.googleapis.com:443",
		"p:europe-west4": "europe-west4-aiplatform.googleapis.com:443",
	} {
		project, location, opts, err := clientConfig(endpoint)
		require.NoError(t, err)

		var mu sync.Mutex
		var dialed []string
		dialer := grpc.WithContextDialer(func(_ context.Context, addr string) (net.Conn, error) {
			mu.Lock()
			dialed = append(dialed, addr)
			mu.Unlock()
			return nil, errors.New("test: no network")
		})
		opts = append(opts, googleai.WithCloudProject(project), googleai.WithCloudLocation(location), func(o *googleai.Options) {
			o.ClientOptions = append(o.ClientOptions, option.WithoutAuthentication(), option.WithGRPCDialOption(dialer), option.WithGRPCConnectionPool(1))
		})
		v, err := vertex.New(context.Background(), opts...)
		require.NoError(t, err, endpoint)

		ctx, cancel := context.WithTimeout(context.Background(), 2e9)
		_, chatErr := v.GenerateContent(ctx, []llms.MessageContent{llms.TextParts(llms.ChatMessageTypeHuman, "hi")}, llms.WithModel("gemini-2.5-flash"))
		_, embedErr := v.CreateEmbedding(ctx, []string{"hi"})
		cancel()
		require.Error(t, chatErr)
		require.Error(t, embedErr)
		_ = v.Close()

		mu.Lock()
		require.NotEmpty(t, dialed, endpoint)
		for _, addr := range dialed {
			assert.Equal(t, want, addr, endpoint)
		}
		mu.Unlock()
	}
}

// fakeVertexREST serves the Vertex REST API under a path prefix and records
// the paths and auth it saw.
type fakeVertexREST struct {
	srv   *httptest.Server
	mu    sync.Mutex
	paths []string
	auth  []string
}

func newFakeVertexREST(t *testing.T) *fakeVertexREST {
	t.Helper()
	f := &fakeVertexREST{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		var body any
		switch {
		case strings.HasSuffix(r.URL.Path, ":streamGenerateContent"):
			// REST streams are a JSON array of responses.
			body = []any{
				map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": "hel"}}}}}},
				map[string]any{
					"candidates":    []any{map[string]any{"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": "lo"}}}, "finishReason": 1}},
					"usageMetadata": map[string]any{"promptTokenCount": 1, "candidatesTokenCount": 1, "totalTokenCount": 2},
				},
			}
		case strings.HasSuffix(r.URL.Path, ":predict"):
			body = map[string]any{"predictions": []any{map[string]any{"embeddings": map[string]any{"values": []float64{0.25, 0.5}}}}}
		default:
			body = map[string]any{
				"candidates":    []any{map[string]any{"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": "hello"}}}, "finishReason": 1}},
				"usageMetadata": map[string]any{"promptTokenCount": 1, "candidatesTokenCount": 1, "totalTokenCount": 2},
			}
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// A URL endpoint is reached over REST, at its base (path prefix kept), with
// the project and location it names, for chat and embeddings alike.
func TestClientConfig_URLEndpointRESTRoundTrip(t *testing.T) {
	allowLocalEndpoints(t)
	captureWarnings(t)
	g := newFakeGoogle(t)
	f := newFakeVertexREST(t)
	key := mustJSON(t, serviceAccountJSON(t, g.srv.URL+"/token"))
	endpoint := f.srv.URL + "/gw/v1/projects/my-proj/locations/eu"

	// The chat's model comes from its LLM settings (Studio Chat passes no
	// per-call model).
	chat, err := setupVertexDriver(&models.LLM{ID: 50, Name: "chat", Vendor: models.VERTEX, APIEndpoint: endpoint, APIKey: key}, &models.LLMSettings{ModelName: "gemini-2.5-flash"})
	require.NoError(t, err)
	resp, err := chat.GenerateContent(context.Background(), []llms.MessageContent{llms.TextParts(llms.ChatMessageTypeHuman, "hi")})
	require.NoError(t, err)
	require.NotEmpty(t, resp.Choices)
	assert.Equal(t, "hello", resp.Choices[0].Content)

	// Studio Chat streams.
	var chunks []string
	resp, err = chat.GenerateContent(context.Background(), []llms.MessageContent{llms.TextParts(llms.ChatMessageTypeHuman, "hi")},
		llms.WithStreamingFunc(func(_ context.Context, chunk []byte) error {
			chunks = append(chunks, string(chunk))
			return nil
		}))
	require.NoError(t, err)
	require.NotEmpty(t, resp.Choices)
	assert.Equal(t, "hello", resp.Choices[0].Content)
	assert.Equal(t, []string{"hel", "lo"}, chunks)

	emb, err := setupVertexEmbedClient(&models.EmbedderSpec{EmbedderID: 51, Vendor: models.VERTEX, Endpoint: endpoint, Model: "text-embedding-005", APIKey: key})
	require.NoError(t, err)
	vecs, err := emb.CreateEmbedding(context.Background(), []string{"hi"})
	require.NoError(t, err)
	assert.Equal(t, [][]float32{{0.25, 0.5}}, vecs)

	f.mu.Lock()
	defer f.mu.Unlock()
	assert.Equal(t, []string{
		"/gw/v1beta1/projects/my-proj/locations/eu/publishers/google/models/gemini-2.5-flash:generateContent",
		"/gw/v1beta1/projects/my-proj/locations/eu/publishers/google/models/gemini-2.5-flash:streamGenerateContent",
		"/gw/v1beta1/projects/my-proj/locations/eu/publishers/google/models/text-embedding-005:predict",
	}, f.paths, "configured project and location (no us-central1), under the URL's path prefix")
	require.Len(t, f.auth, 3)
	for _, a := range f.auth {
		assert.Regexp(t, `^Bearer sa-\d+$`, a, "the credential chain's token")
	}
}
