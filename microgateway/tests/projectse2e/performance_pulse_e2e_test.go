package projectse2e

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"google.golang.org/grpc"

	edgegrpc "github.com/TykTechnologies/midsommar/microgateway/internal/grpc"
	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/mockllm"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// heldPulses is the edge's control client with its analytics pulses held
// back. The edge and the hub share this process's analytics handler, which
// is the edge's while it serves traffic; the held pulses are sent to the hub
// over the edge's gRPC connection once the handler is the hub's.
type heldPulses struct {
	edge *edgegrpc.SimpleEdgeClient
	mu   sync.Mutex
	held []*pb.AnalyticsPulse
}

func (h *heldPulses) GetGRPCClient() pb.ConfigurationSyncServiceClient {
	return heldClient{h.edge.GetGRPCClient(), h}
}
func (h *heldPulses) GetEdgeID() string        { return h.edge.GetEdgeID() }
func (h *heldPulses) GetEdgeNamespace() string { return h.edge.GetEdgeNamespace() }

func (h *heldPulses) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.held)
}

// release sends the held pulses to the hub.
func (h *heldPulses) release(t *testing.T) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range h.held {
		resp, err := h.edge.GetGRPCClient().SendAnalyticsPulse(context.Background(), p)
		require.NoError(t, err)
		require.True(t, resp.Success, resp.Message)
	}
}

type heldClient struct {
	pb.ConfigurationSyncServiceClient
	h *heldPulses
}

func (c heldClient) SendAnalyticsPulse(_ context.Context, in *pb.AnalyticsPulse, _ ...grpc.CallOption) (*pb.AnalyticsPulseResponse, error) {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	c.h.held = append(c.h.held, in)
	return &pb.AnalyticsPulseResponse{Success: true, ProcessedRecords: uint64(in.TotalRecords)}, nil
}

// TAS-135 LP4: a streaming request through a Microgateway reaches the hub's
// llm_chat_records with its landmarks and gateway phase times, and its
// proxy log with the attempt's requested model and the gateway refusal
// marker; a non-streaming one has its provider time but no stream
// landmarks.
func TestE2E_EdgePerformanceTimingsReachTheHub(t *testing.T) {
	s := startStudio(t, studioDB(t))
	p := mockllm.DefaultProfile()
	p.TTFT, p.TokensPerSecond, p.OutputTokens, p.Model = 20*time.Millisecond, 200, 8, model
	up := httptest.NewServer(mockllm.NewServer(p))
	t.Cleanup(up.Close)

	llm := &models.LLM{Name: "Perf", Vendor: models.OPENAI, Active: true, APIEndpoint: up.URL + "/v1", APIKey: "upstream-key",
		DefaultModel: model, AllowInternalHost: true}
	require.NoError(t, s.db.Create(llm).Error)
	const key = "perf-e2e-key"
	cred := &models.Credential{KeyID: "perf-key-id", Secret: key, Active: true}
	require.NoError(t, s.db.Create(cred).Error)
	app := &models.App{Name: "perf", IsActive: true, CredentialID: cred.ID, LLMs: []models.LLM{*llm}}
	require.NoError(t, s.db.Create(app).Error)

	e := startHubEdge(t, "edge-perf", s.addr)
	s.push(t, e.id)
	// The analytics pulse, as cmd/microgateway loads it once connected; one
	// record fills its buffer, so each request is sent at once.
	pulses := &heldPulses{edge: e.client}
	e.sc.PluginManager.SetEdgeClient(pulses)
	require.NoError(t, e.sc.PluginManager.LoadDeferredBuiltinPlugins([]plugins.DataCollectionPluginConfig{{
		Name: "analytics_pulse", Enabled: true, HookTypes: []string{"analytics"},
		Config: map[string]interface{}{"interval_seconds": 3600, "max_buffer_size": 1, "timeout_seconds": 5},
	}}))

	path := func(kind string) string {
		return "/llm/" + kind + "/" + models.LLMRouteSlug(llm.Name) + "/v1/chat/completions"
	}
	code, body := e.post(t, key, path("stream"), `{"model":"`+model+`","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	require.Equal(t, http.StatusOK, code, body)
	require.Eventually(t, func() bool { return pulses.count() == 1 }, 10*time.Second, 20*time.Millisecond, "the stream's pulse")
	code, body = e.post(t, key, path("rest"), `{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`)
	require.Equal(t, http.StatusOK, code, body)
	require.Eventually(t, func() bool { return pulses.count() == 2 }, 10*time.Second, 20*time.Millisecond, "the REST call's pulse")

	require.NoError(t, analytics.Migrate(s.db))
	analytics.ResetHandler()
	analytics.InitDefault(context.Background(), s.db)
	t.Cleanup(analytics.ResetHandler)
	pulses.release(t)
	recs := hubRecords(t, s, app.ID, 2)
	stream, rest := recs[0], recs[1]

	if assert.NotNil(t, stream.Streaming) {
		assert.True(t, *stream.Streaming)
	}
	for name, v := range map[string]*int64{"ttft_ms": stream.TTFTMS, "first_answer_ms": stream.FirstAnswerMS,
		"provider_ttft_ms": stream.ProviderTTFTMS, "provider_ms": stream.ProviderMS, "generation_ms": stream.GenerationMS,
		"overhead_auth_ms": stream.OverheadAuthMS, "overhead_filters_ms": stream.OverheadFiltersMS,
		"overhead_response_ms": stream.OverheadResponseMS} {
		assert.NotNil(t, v, "streaming: %s reaches the hub", name)
	}
	if stream.ProviderTTFTMS != nil {
		assert.GreaterOrEqual(t, *stream.ProviderTTFTMS, int64(15), "the upstream's first token took ~20ms")
	}

	if assert.NotNil(t, rest.Streaming) {
		assert.False(t, *rest.Streaming)
	}
	assert.NotNil(t, rest.ProviderMS)
	assert.Nil(t, rest.TTFTMS, "no stream landmarks without a stream")
	assert.Nil(t, rest.GenerationMS)

	var logs []models.ProxyLog
	require.NoError(t, s.db.Where("app_id = ?", app.ID).Order("id").Find(&logs).Error)
	require.Len(t, logs, 2)
	for _, l := range logs {
		if assert.NotNil(t, l.RequestedModel) {
			assert.Equal(t, model, *l.RequestedModel)
		}
		if assert.NotNil(t, l.GatewayRefused) {
			assert.False(t, *l.GatewayRefused, "the provider answered")
		}
		assert.Nil(t, l.RouterID, "not addressed to a router")
	}
}

// hubRecords waits until the hub holds n chat records of appID and returns
// them, oldest first.
func hubRecords(t *testing.T, s *studio, appID uint, n int) []models.LLMChatRecord {
	t.Helper()
	var recs []models.LLMChatRecord
	require.Eventually(t, func() bool {
		recs = nil
		return s.db.Where("app_id = ?", appID).Order("id").Find(&recs).Error == nil && len(recs) == n
	}, 15*time.Second, 50*time.Millisecond, "the hub never got %d chat records", n)
	return recs
}
