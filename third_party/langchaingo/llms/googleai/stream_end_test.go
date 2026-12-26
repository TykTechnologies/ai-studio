package googleai

// Tyk: a stream that is cut off is an error, never a complete answer (TAS-137).

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

// A finish reason the SDK has no name for still ends the answer. Studio Chat's
// client is used (WithThoughtSignatures); the proxy's goes through the same
// NewSignatureCarrier.
func TestStream_FinishReasonsTheSDKDoesNotKnow(t *testing.T) {
	for reason, want := range map[string]string{
		`"PROHIBITED_CONTENT"`:        "FinishReasonOther",
		`"UNEXPECTED_TOOL_CALL"`:      "FinishReasonOther",
		`"ADDED_NEXT_YEAR"`:           "FinishReasonOther",
		`"MAX_TOKENS"`:                "FinishReasonMaxTokens",
		`8`:                           "FinishReason(8)",
		`"FINISH_REASON_UNSPECIFIED"`: "",
		`0`:                           "",
	} {
		for name, content := range map[string]string{
			"with content":    `"content":{"role":"model","parts":[{"text":" world"}]},`,
			"without content": "",
		} {
			t.Run(reason+" "+name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`[{"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]}}]},{"candidates":[{` + content + `"finishReason":` + reason + `}]}]`))
				}))
				defer srv.Close()
				g, err := New(context.Background(), WithAPIKey("k"), WithThoughtSignatures(), func(o *Options) {
					o.ClientOptions = append(o.ClientOptions, option.WithEndpoint(srv.URL))
				})
				require.NoError(t, err)
				resp, err := g.GenerateContent(context.Background(), []llms.MessageContent{llms.TextParts(llms.ChatMessageTypeHuman, "hi")},
					llms.WithModel("gemini-2.0-flash"), llms.WithStreamingFunc(func(context.Context, []byte) error { return nil }))
				if want == "" {
					require.ErrorIs(t, err, io.ErrUnexpectedEOF)
					return
				}
				require.NoError(t, err)
				assert.Contains(t, resp.Choices[0].Content, "hello")
				assert.Equal(t, content != "", strings.HasSuffix(resp.Choices[0].Content, " world"))
				assert.Equal(t, want, resp.Choices[0].StopReason)
			})
		}
	}
}

func TestNameUnknownFinishReasons_KeepsTheRest(t *testing.T) {
	in := `{"candidates":[{"content":{"parts":[{"text":"\"finishReason\":\"SPII\""}]},"finishReason":"SPII","index":0}],"usageMetadata":{"totalTokenCount":9007199254740993}}`
	assert.JSONEq(t, strings.Replace(in, `"finishReason":"SPII"`, `"finishReason":"OTHER"`, 1), string(nameUnknownFinishReasons([]byte(in), nil)))
	for _, same := range []string{`{"candidates":[{"finishReason":"STOP"}]}`, `{"finishReason":"SPII"}`, `{"candidates":"finishReason"}`, `{"candidates":[{"finishReason":`} {
		assert.Equal(t, same, string(nameUnknownFinishReasons([]byte(same), nil)))
	}
}
