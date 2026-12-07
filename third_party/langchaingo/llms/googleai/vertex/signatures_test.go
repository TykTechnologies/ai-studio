package vertex

// Tyk: tests for signatures.go.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pb "cloud.google.com/go/aiplatform/apiv1beta1/aiplatformpb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms/googleai"
)

// sigBytes is a thought signature as Vertex returns it (bytes; base64 on
// the REST API).
var sigBytes = []byte("\x01signed-reasoning\xff")

// toolTurn runs a Studio Chat-like tool loop on v: turn 1 asks, the model
// calls f; turn 2 sends the call back with its result. It returns the tool
// call the model made.
func toolTurn(t *testing.T, v llms.Model, model string, stream bool) llms.ToolCall {
	t.Helper()
	opts := []llms.CallOption{llms.WithModel(model)}
	if stream {
		opts = append(opts, llms.WithStreamingFunc(func(context.Context, []byte) error { return nil }))
	}
	ask := llms.TextParts(llms.ChatMessageTypeHuman, "weather?")
	resp, err := v.GenerateContent(context.Background(), []llms.MessageContent{ask}, opts...)
	require.NoError(t, err)
	require.Len(t, resp.Choices[0].ToolCalls, 1)
	call := resp.Choices[0].ToolCalls[0]
	assert.JSONEq(t, `{"city":"Paris"}`, call.FunctionCall.Arguments, "the reserved key never reaches the caller")

	_, err = v.GenerateContent(context.Background(), []llms.MessageContent{
		ask,
		{Role: llms.ChatMessageTypeAI, Parts: []llms.ContentPart{call}},
		{Role: llms.ChatMessageTypeTool, Parts: []llms.ContentPart{llms.ToolCallResponse{ToolCallID: call.ID, Name: "f", Content: "sunny"}}},
	}, opts...)
	require.NoError(t, err)
	return call
}

// fakePrediction is a v1beta1 PredictionService: the first request gets a
// signed function call, later ones text. It records the requests.
type fakePrediction struct {
	pb.UnimplementedPredictionServiceServer
	mu   sync.Mutex
	reqs []*pb.GenerateContentRequest
}

func (f *fakePrediction) answer(req *pb.GenerateContentRequest) *pb.GenerateContentResponse {
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	n := len(f.reqs)
	f.mu.Unlock()
	part := &pb.Part{Data: &pb.Part_Text{Text: "sunny in Paris"}}
	if n == 1 {
		args, _ := structpb.NewStruct(map[string]any{"city": "Paris"})
		part = &pb.Part{Data: &pb.Part_FunctionCall{FunctionCall: &pb.FunctionCall{Name: "f", Args: args}}, ThoughtSignature: sigBytes}
	}
	return &pb.GenerateContentResponse{Candidates: []*pb.Candidate{{Content: &pb.Content{Role: "model", Parts: []*pb.Part{part}}, FinishReason: pb.Candidate_STOP}}}
}

func (f *fakePrediction) GenerateContent(_ context.Context, req *pb.GenerateContentRequest) (*pb.GenerateContentResponse, error) {
	return f.answer(req), nil
}

func (f *fakePrediction) StreamGenerateContent(req *pb.GenerateContentRequest, s pb.PredictionService_StreamGenerateContentServer) error {
	return s.Send(f.answer(req))
}

// newGRPCVertex returns a Vertex client with thought signatures on, talking
// gRPC to f over an in-memory connection.
func newGRPCVertex(t *testing.T, f *fakePrediction) llms.Model {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	pb.RegisterPredictionServiceServer(srv, f)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	v, err := New(context.Background(),
		googleai.WithCloudProject("p"), googleai.WithCloudLocation("global"), googleai.WithThoughtSignatures(),
		func(o *googleai.Options) {
			o.ClientOptions = append(o.ClientOptions,
				option.WithEndpoint("passthrough:///bufnet"),
				option.WithoutAuthentication(),
				option.WithGRPCDialOption(grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) })),
				option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())),
				option.WithGRPCConnectionPool(1))
		})
	require.NoError(t, err)
	t.Cleanup(func() { _ = v.Close() })
	return v
}

// Over gRPC the signature Vertex returns travels in the tool call ID and is
// back on the model's functionCall part on the next turn, with the reserved
// args key removed, buffered and streamed.
func TestThoughtSignatures_GRPC(t *testing.T) {
	for _, stream := range []bool{false, true} {
		f := &fakePrediction{}
		v := newGRPCVertex(t, f)
		call := toolTurn(t, v, "gemini-3.5-flash", stream)

		sig, ok := googleai.DecodeSignatureID(call.ID)
		require.True(t, ok, "stream=%v: the ID carries the signature", stream)
		assert.Equal(t, base64.StdEncoding.EncodeToString(sigBytes), sig)

		require.Len(t, f.reqs, 2)
		var fc *pb.Part
		for _, c := range f.reqs[1].GetContents() {
			for _, p := range c.GetParts() {
				if p.GetFunctionCall() != nil {
					assert.Equal(t, "model", c.GetRole())
					fc = p
				}
			}
		}
		require.NotNil(t, fc, "stream=%v", stream)
		assert.Equal(t, sigBytes, fc.GetThoughtSignature(), "stream=%v", stream)
		assert.NotContains(t, fc.GetFunctionCall().GetArgs().GetFields(), googleai.ThoughtSignatureArg)
	}
}

func TestRestoreSignaturesPB(t *testing.T) {
	call := func(args map[string]any) *pb.Part {
		s, err := structpb.NewStruct(args)
		require.NoError(t, err)
		return &pb.Part{Data: &pb.Part_FunctionCall{FunctionCall: &pb.FunctionCall{Name: "f", Args: s}}}
	}
	placeholder, err := base64.URLEncoding.DecodeString(googleai.PlaceholderThoughtSignature)
	require.NoError(t, err)

	for model, wantPlaceholder := range map[string]bool{
		"projects/p/locations/global/publishers/google/models/gemini-3.5-flash": true,
		"projects/p/locations/global/publishers/google/models/gemini-2.5-flash": false,
	} {
		signed := call(map[string]any{"x": 1.0, googleai.ThoughtSignatureArg: base64.StdEncoding.EncodeToString(sigBytes)})
		unsignedFirst, unsignedSecond := call(map[string]any{}), call(map[string]any{})
		bogus := call(map[string]any{googleai.ThoughtSignatureArg: 42.0})
		user := call(map[string]any{googleai.ThoughtSignatureArg: "c2ln"})
		req := &pb.GenerateContentRequest{Model: model, Contents: []*pb.Content{
			{Role: "model", Parts: []*pb.Part{signed}},
			{Role: "model", Parts: []*pb.Part{unsignedFirst, unsignedSecond}},
			{Role: "model", Parts: []*pb.Part{bogus}},
			{Role: "user", Parts: []*pb.Part{user}},
		}}
		restoreSignaturesPB(req)

		assert.Equal(t, sigBytes, signed.GetThoughtSignature(), "a real signature is restored for every model")
		assert.Equal(t, map[string]any{"x": 1.0}, signed.GetFunctionCall().GetArgs().AsMap())
		if wantPlaceholder {
			assert.Equal(t, placeholder, unsignedFirst.GetThoughtSignature(), model)
			assert.Equal(t, placeholder, bogus.GetThoughtSignature(), "an unusable value counts as none")
		} else {
			assert.Empty(t, unsignedFirst.GetThoughtSignature(), model)
			assert.Empty(t, bogus.GetThoughtSignature(), model)
		}
		assert.Empty(t, unsignedSecond.GetThoughtSignature(), "only a turn's first call gets the placeholder")
		assert.Empty(t, bogus.GetFunctionCall().GetArgs().GetFields())
		assert.Empty(t, user.GetThoughtSignature(), "never on a non-model part")
		assert.Empty(t, user.GetFunctionCall().GetArgs().GetFields(), "the reserved key is removed whatever the role")
	}
}

// Over REST (a URL endpoint) googleai.SignatureTransport does the same on the
// JSON, through the client's own HTTP client.
func TestThoughtSignatures_REST(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var req map[string]any
		require.NoError(t, json.Unmarshal(b, &req))
		mu.Lock()
		bodies = append(bodies, req)
		n := len(bodies)
		mu.Unlock()
		part := `{"text":"sunny in Paris"}`
		if n == 1 {
			part = `{"functionCall":{"name":"f","args":{"city":"Paris"}},"thoughtSignature":"` + base64.StdEncoding.EncodeToString(sigBytes) + `"}`
		}
		resp := `{"candidates":[{"content":{"role":"model","parts":[` + part + `]},"finishReason":1}]}`
		if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
			resp = "[" + resp + "]"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(resp))
	}))
	t.Cleanup(srv.Close)

	for _, stream := range []bool{false, true} {
		bodies = nil
		v, err := New(context.Background(),
			googleai.WithCloudProject("p"), googleai.WithCloudLocation("global"), googleai.WithThoughtSignatures(), googleai.WithRest(),
			func(o *googleai.Options) {
				o.ClientOptions = append(o.ClientOptions, option.WithEndpoint(srv.URL), option.WithoutAuthentication())
			})
		require.NoError(t, err)
		call := toolTurn(t, v, "gemini-3.5-flash", stream)
		_, ok := googleai.DecodeSignatureID(call.ID)
		require.True(t, ok, "stream=%v", stream)

		require.Len(t, bodies, 2)
		raw, _ := json.Marshal(bodies[1])
		assert.Contains(t, string(raw), `"thoughtSignature":"`+base64.StdEncoding.EncodeToString(sigBytes)+`"`, "stream=%v", stream)
		assert.NotContains(t, string(raw), googleai.ThoughtSignatureArg)
	}
}
