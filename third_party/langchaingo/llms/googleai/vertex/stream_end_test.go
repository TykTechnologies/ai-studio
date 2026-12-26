package vertex

// Tyk: a stream that is cut off is an error, never a complete answer (TAS-137).

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	pb "cloud.google.com/go/aiplatform/apiv1beta1/aiplatformpb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms/googleai"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/testing/llmtest"
)

// streamingPrediction hands each streaming call to serve.
type streamingPrediction struct {
	pb.UnimplementedPredictionServiceServer
	serve func(pb.PredictionService_StreamGenerateContentServer) error
}

func (p *streamingPrediction) StreamGenerateContent(_ *pb.GenerateContentRequest, s pb.PredictionService_StreamGenerateContentServer) error {
	return p.serve(s)
}

func textChunk(text string, reason pb.Candidate_FinishReason) *pb.GenerateContentResponse {
	c := &pb.Candidate{FinishReason: reason}
	if text != "" {
		c.Content = &pb.Content{Role: "model", Parts: []*pb.Part{{Data: &pb.Part_Text{Text: text}}}}
	}
	return &pb.GenerateContentResponse{Candidates: []*pb.Candidate{c}}
}

// streamVertex streams one answer over gRPC on a local port.
func streamVertex(ctx context.Context, t *testing.T, fn func(context.Context, []byte) error,
	serve func(*grpc.Server, pb.PredictionService_StreamGenerateContentServer) error,
) (*llms.ContentResponse, error) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer()
	pb.RegisterPredictionServiceServer(srv, &streamingPrediction{serve: func(s pb.PredictionService_StreamGenerateContentServer) error {
		return serve(srv, s)
	}})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	v, err := New(context.Background(), googleai.WithCloudProject("p"), googleai.WithCloudLocation("global"),
		func(o *googleai.Options) {
			o.ClientOptions = append(o.ClientOptions,
				option.WithEndpoint(lis.Addr().String()),
				option.WithoutAuthentication(),
				option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())),
				option.WithGRPCConnectionPool(1))
		})
	require.NoError(t, err)
	t.Cleanup(func() { _ = v.Close() })
	return v.GenerateContent(ctx, []llms.MessageContent{llms.TextParts(llms.ChatMessageTypeHuman, "hi")},
		llms.WithModel("gemini-2.0-flash"), llms.WithStreamingFunc(fn))
}

func TestStream_CutOffGRPC(t *testing.T) {
	errCaller := errors.New("stopped by the caller")
	untilClientLeaves := func(released chan struct{}) func(*grpc.Server, pb.PredictionService_StreamGenerateContentServer) error {
		return func(_ *grpc.Server, s pb.PredictionService_StreamGenerateContentServer) error {
			_ = s.Send(textChunk("hello", pb.Candidate_FINISH_REASON_UNSPECIFIED))
			<-s.Context().Done()
			close(released)
			return s.Context().Err()
		}
	}
	requireReleased := func(t *testing.T, released chan struct{}) {
		t.Helper()
		select {
		case <-released:
		case <-time.After(10 * time.Second):
			t.Error("the driver left the stream open")
		}
	}

	t.Run("deadline", func(t *testing.T) {
		released := make(chan struct{})
		ctx := llmtest.NewExpiringContext()
		_, err := streamVertex(ctx, t, func(context.Context, []byte) error { ctx.Expire(); return nil }, untilClientLeaves(released))
		require.ErrorIs(t, err, context.DeadlineExceeded)
		requireReleased(t, released)
	})
	t.Run("caller stops the stream", func(t *testing.T) {
		released := make(chan struct{})
		_, err := streamVertex(context.Background(), t, func(context.Context, []byte) error { return errCaller }, untilClientLeaves(released))
		require.ErrorIs(t, err, errCaller)
		requireReleased(t, released)
	})
	t.Run("connection broken", func(t *testing.T) {
		got := make(chan struct{})
		_, err := streamVertex(context.Background(), t, func(context.Context, []byte) error { close(got); return nil },
			func(srv *grpc.Server, s pb.PredictionService_StreamGenerateContentServer) error {
				_ = s.Send(textChunk("hello", pb.Candidate_FINISH_REASON_UNSPECIFIED))
				<-got
				go srv.Stop()
				<-s.Context().Done()
				return nil
			})
		require.Error(t, err)
	})
	t.Run("clean close before the finish reason", func(t *testing.T) {
		_, err := streamVertex(context.Background(), t, func(context.Context, []byte) error { return nil },
			func(_ *grpc.Server, s pb.PredictionService_StreamGenerateContentServer) error {
				return s.Send(textChunk("hello", pb.Candidate_FINISH_REASON_UNSPECIFIED))
			})
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	})
	t.Run("a finish reason without content ends the answer", func(t *testing.T) {
		resp, err := streamVertex(context.Background(), t, func(context.Context, []byte) error { return nil },
			func(_ *grpc.Server, s pb.PredictionService_StreamGenerateContentServer) error {
				_ = s.Send(textChunk("hello", pb.Candidate_FINISH_REASON_UNSPECIFIED))
				return s.Send(textChunk("", pb.Candidate_MAX_TOKENS))
			})
		require.NoError(t, err)
		assert.Equal(t, "hello", resp.Choices[0].Content)
		assert.Equal(t, "FinishReasonMaxTokens", resp.Choices[0].StopReason)
	})
}

// Over REST a finish reason the SDK has no name for still ends the answer, and
// one it knows keeps its name.
func TestStream_FinishReasonsTheSDKDoesNotKnowREST(t *testing.T) {
	for reason, want := range map[string]string{
		"ADDED_NEXT_YEAR":    "FinishReasonOther",
		"PROHIBITED_CONTENT": "FinishReasonProhibitedContent",
	} {
		for name, content := range map[string]string{
			"with content":    `"content":{"role":"model","parts":[{"text":" world"}]},`,
			"without content": "",
		} {
			t.Run(reason+" "+name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`[{"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]}}]},{"candidates":[{` + content + `"finishReason":"` + reason + `"}]}]`))
				}))
				defer srv.Close()
				v, err := New(context.Background(), googleai.WithCloudProject("p"), googleai.WithCloudLocation("global"),
					googleai.WithThoughtSignatures(), googleai.WithRest(), func(o *googleai.Options) {
						o.ClientOptions = append(o.ClientOptions, option.WithEndpoint(srv.URL), option.WithoutAuthentication())
					})
				require.NoError(t, err)
				defer func() { _ = v.Close() }()
				resp, err := v.GenerateContent(context.Background(), []llms.MessageContent{llms.TextParts(llms.ChatMessageTypeHuman, "hi")},
					llms.WithModel("gemini-2.0-flash"), llms.WithStreamingFunc(func(context.Context, []byte) error { return nil }))
				require.NoError(t, err)
				assert.Contains(t, resp.Choices[0].Content, "hello")
				assert.Equal(t, want, resp.Choices[0].StopReason)
			})
		}
	}
}
