package server

import (
	"context"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/classify"
	"github.com/TykTechnologies/midsommar/v2/pkg/decisions"
	"github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/interfaces"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

// countingControl stands in for the control server's pulse endpoint.
type countingControl struct {
	pb.ConfigurationSyncServiceClient
	mu     sync.Mutex
	events int
	ledger int
}

func (c *countingControl) SendAnalyticsPulse(ctx context.Context, pulse *pb.AnalyticsPulse, _ ...grpc.CallOption) (*pb.AnalyticsPulseResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events += len(pulse.AnalyticsEvents)
	c.ledger += len(pulse.LedgerCalls)
	return &pb.AnalyticsPulseResponse{Success: true}, nil
}

func (c *countingControl) received() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.events
}

// fakeEdge is the part of the edge client the pulse uses.
type fakeEdge struct{ control *countingControl }

func (e fakeEdge) GetGRPCClient() pb.ConfigurationSyncServiceClient { return e.control }
func (e fakeEdge) GetEdgeID() string                                { return "edge" }
func (e fakeEdge) GetEdgeNamespace() string                         { return "" }

// A request still being served when shutdown starts records its analytics
// when it finishes. Shutdown used to stop the plugins before draining the
// HTTP server, so those records never reached the pulse, and the pulse's
// buffer was never sent anyway.
func TestShutdown_PulsesRequestsServedDuringDrain(t *testing.T) {
	control := &countingControl{}
	pm := plugins.NewPluginManager(nil)
	pm.SetEdgeClient(fakeEdge{control})
	require.NoError(t, pm.LoadDeferredBuiltinPlugins([]plugins.DataCollectionPluginConfig{{
		Name: "analytics_pulse", Enabled: true, HookTypes: []string{"analytics"},
		Config: map[string]interface{}{"interval_seconds": 3600, "timeout_seconds": 2},
	}}))

	entered := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		time.Sleep(200 * time.Millisecond)
		_ = pm.ExecuteDataCollectionPlugins("analytics", &interfaces.AnalyticsData{
			AppID: 1, RequestID: "draining", Timestamp: time.Now(), StatusCode: 200,
		})
		w.WriteHeader(http.StatusOK)
	})

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s := &Server{server: &http.Server{Handler: handler}, pluginManager: pm}
	go s.server.Serve(lis)

	respErr := make(chan error, 1)
	go func() {
		resp, err := http.Get("http://" + lis.Addr().String() + "/")
		if err == nil {
			resp.Body.Close()
		}
		respErr <- err
	}()
	<-entered

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, s.Shutdown(ctx))
	require.NoError(t, <-respErr, "the request in flight is served")

	assert.Equal(t, 1, control.received(), "the request served during the drain must be pulsed")
}

// The context ledger still reads a call when shutdown starts. Its rows go out
// with the pulse plugin's last batch, so the plugin stops after the recorder.
func TestShutdown_SendsTheLedgerCallsStillRead(t *testing.T) {
	control := &countingControl{}
	pm := plugins.NewPluginManager(nil)
	pm.SetEdgeClient(fakeEdge{control})
	require.NoError(t, pm.LoadDeferredBuiltinPlugins([]plugins.DataCollectionPluginConfig{{
		Name: "analytics_pulse", Enabled: true, HookTypes: []string{"analytics"},
		Config: map[string]interface{}{"interval_seconds": 3600, "timeout_seconds": 2},
	}}))
	ledger := capture.New(pm.BufferLedgerEntry, capture.Options{})
	require.True(t, pm.EnableContextLedger(ledger.On))
	key, err := contextledger.NewKey(1, make([]byte, contextledger.KeySize))
	require.NoError(t, err)
	services.StartContextLedger(ledger, nil)
	t.Cleanup(func() { services.StartContextLedger(nil, nil) })
	ledger.SetKey(key, 1, nil)

	ledger.Record(&capture.Call{
		Row:     models.LedgerCall{SessionID: "s", RequestID: "r", WireFormat: contextledger.FormatAnthropic, CalledAt: time.Now(), UncachedTokens: 5},
		Request: []byte(`{"messages":[{"role":"user","content":"hi"}]}`),
		Response: func() ([]contextledger.Block, error) {
			time.Sleep(200 * time.Millisecond)
			return nil, nil
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, (&Server{server: &http.Server{}, pluginManager: pm}).Shutdown(ctx))
	control.mu.Lock()
	defer control.mu.Unlock()
	assert.Equal(t, 1, control.ledger)
}

// A call whose blocks the classifier is still asked about goes out with that
// batch too.
func TestShutdown_SendsTheLedgerCallsBeingClassified(t *testing.T) {
	control := &countingControl{}
	pm := plugins.NewPluginManager(nil)
	pm.SetEdgeClient(fakeEdge{control})
	require.NoError(t, pm.LoadDeferredBuiltinPlugins([]plugins.DataCollectionPluginConfig{{
		Name: "analytics_pulse", Enabled: true, HookTypes: []string{"analytics"},
		Config: map[string]interface{}{"interval_seconds": 3600, "timeout_seconds": 2},
	}}))
	asked := make(chan struct{})
	classifier := classify.New(pm, func(context.Context, uint, *decisions.Request) (*decisions.Response, error) {
		close(asked)
		time.Sleep(200 * time.Millisecond)
		return nil, nil
	})
	ledger := capture.New(classifier.Take, capture.Options{})
	require.True(t, pm.EnableContextLedger(ledger.On))
	services.StartContextLedger(ledger, classifier)
	t.Cleanup(func() { services.StartContextLedger(nil, nil) })
	key, err := contextledger.NewKey(1, make([]byte, contextledger.KeySize))
	require.NoError(t, err)
	ledger.SetKey(key, 1, nil)
	classifier.SetConfig(&classify.Config{LLMID: 5, Model: "m", Sample: 1, ReadableLLMs: map[uint]bool{1: true}, TaxonomyVersionID: 1, Categories: []contextledger.Category{
		{ID: contextledger.CategoryUserInput, Key: "user_input", Name: "User input"}, {ID: 1000, Key: "specs", Name: "Specs", Parent: contextledger.CategoryUserInput}}})

	ledger.Record(&capture.Call{
		Row:      models.LedgerCall{SessionID: "s", RequestID: "r", LLMID: 1, WireFormat: contextledger.FormatAnthropic, CalledAt: time.Now(), UncachedTokens: 5},
		Request:  []byte(`{"messages":[{"role":"user","content":"hi"}]}`),
		Response: func() ([]contextledger.Block, error) { return nil, nil },
	})
	<-asked
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, (&Server{server: &http.Server{}, pluginManager: pm}).Shutdown(ctx))
	control.mu.Lock()
	defer control.mu.Unlock()
	assert.Equal(t, 1, control.ledger)
}
