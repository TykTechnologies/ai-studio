package googleai

// Tyk: a stream that is cut off is an error, never a complete answer (TAS-137).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/testing/llmtest"
)

func streamGemini(ctx context.Context, t *testing.T, url string, fn func(context.Context, []byte) error, turns ...string) (*llms.ContentResponse, error) {
	t.Helper()
	g, err := New(context.Background(), WithAPIKey("k"), func(o *Options) {
		o.ClientOptions = append(o.ClientOptions, option.WithEndpoint(url))
	})
	require.NoError(t, err)
	var msgs []llms.MessageContent
	for _, turn := range turns {
		msgs = append(msgs, llms.TextParts(llms.ChatMessageTypeHuman, turn))
	}
	return g.GenerateContent(ctx, msgs, llms.WithModel("gemini-2.0-flash"), llms.WithStreamingFunc(fn))
}

func TestStream_CutOff(t *testing.T) {
	// One message and several take different paths through the SDK.
	for name, turns := range map[string][]string{"single message": {"hi"}, "chat": {"hi", "again"}} {
		t.Run(name, func(t *testing.T) {
			llmtest.StreamCutOffs(t, llmtest.CutOffStream{
				ContentType: "application/json",
				Partial:     `[{"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]}}]}`,
				Call: func(ctx context.Context, url string, fn func(context.Context, []byte) error) error {
					_, err := streamGemini(ctx, t, url, fn, turns...)
					return err
				},
			})
		})
	}
}

func TestStream_ChunksWithoutContent(t *testing.T) {
	const (
		hello   = `{"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]}}]}`
		world   = `{"candidates":[{"content":{"role":"model","parts":[{"text":" world"}]},"finishReason":1}]}`
		empty   = `{"candidates":[{"index":0}],"usageMetadata":{"promptTokenCount":3,"totalTokenCount":3}}`
		stopped = `{"candidates":[{"finishReason":2}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1,"totalTokenCount":4}}`
	)
	for name, tc := range map[string]struct{ body, wantText, wantReason string }{
		"it carries the finish reason":       {"[" + hello + "," + stopped + "]", "hello", "FinishReasonMaxTokens"},
		"it is in the middle of the answer":  {"[" + hello + "," + empty + "," + world + "]", "hello world", "FinishReasonStop"},
		"it comes after the finish reason":   {"[" + hello + "," + world + "," + empty + "]", "hello world", "FinishReasonStop"},
		"a complete array, no finish reason": {"[" + hello + "," + empty + "]", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			resp, err := streamGemini(context.Background(), t, srv.URL, func(context.Context, []byte) error { return nil }, "hi")
			if tc.wantReason == "" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantText, resp.Choices[0].Content)
			assert.Equal(t, tc.wantReason, resp.Choices[0].StopReason)
			assert.EqualValues(t, 3, resp.Choices[0].GenerationInfo["PromptTokens"])
		})
	}
}

// Vertex can report the deadline it was sent just before our own clock does.
func TestStreamError_DeadlineReportedByTheServer(t *testing.T) {
	err := StreamError(context.Background(), status.Error(codes.DeadlineExceeded, "Deadline Exceeded"))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NotErrorIs(t, StreamError(context.Background(), status.Error(codes.Unavailable, "down")), context.DeadlineExceeded)
}
