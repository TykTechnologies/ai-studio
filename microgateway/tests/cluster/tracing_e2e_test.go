package cluster

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	edgegrpc "github.com/TykTechnologies/midsommar/microgateway/internal/grpc"
	"github.com/TykTechnologies/midsommar/microgateway/internal/server"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/pkg/tracing"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
)

const (
	validateTokenRPC = "microgateway.ConfigurationSyncService/ValidateToken"
	registerEdgeRPC  = "microgateway.ConfigurationSyncService/RegisterEdge"
)

// Hub<->edge RPCs are traced end to end. Each edge RPC has a client span on
// the edge and a server span on the hub, in one trace, with the hub span a
// child of the edge's. A background RPC (RegisterEdge) starts its own trace,
// and the hub joins it. The SubscribeToChanges stream, which lives as long as
// the connection, has no span. The spans come from the provider and
// propagator installed with tracing.Use (an embedder's) after the handlers
// were built.
func TestE2E_HubEdgeRPCsShareOneTrace(t *testing.T) {
	forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
		recorder := tracetest.NewSpanRecorder()
		tracing.Use(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)), propagation.TraceContext{})
		t.Cleanup(func() { tracing.Use(nil, nil) })

		r := startReplica(t, sdb, "node-a")
		e := startEdge(t, "edge-trace", "", newForwarder(t, r.addr))
		waitOwner(t, r.db, "edge-trace", "node-a")

		// An on-demand token validation, as a request's token cache miss
		// makes it.
		resp, err := e.client.ValidateTokenOnDemand("not-a-token")
		require.NoError(t, err)
		assert.False(t, resp.Valid)

		pair := func(name string) (client, server sdktrace.ReadOnlySpan) {
			t.Helper()
			require.Eventually(t, func() bool {
				client, server = nil, nil
				for _, s := range recorder.Ended() {
					if s.Name() != name {
						continue
					}
					switch s.SpanKind() {
					case trace.SpanKindClient:
						client = s
					case trace.SpanKindServer:
						server = s
					}
				}
				return client != nil && server != nil
			}, 5*time.Second, 20*time.Millisecond, "no client and server span for %s", name)
			return client, server
		}

		for _, name := range []string{validateTokenRPC, registerEdgeRPC} {
			client, server := pair(name)
			assert.Equal(t, client.SpanContext().TraceID(), server.SpanContext().TraceID(), "%s: edge and hub spans in different traces", name)
			assert.Equal(t, client.SpanContext().SpanID(), server.Parent().SpanID(), "%s: the hub span is not a child of the edge's client span", name)
			assert.True(t, server.Parent().IsRemote(), "%s: the hub span's parent did not come over the wire", name)
		}
		// Background RPC: its own trace, which the hub joins.
		reg, _ := pair(registerEdgeRPC)
		assert.False(t, reg.Parent().IsValid(), "RegisterEdge should start its own trace")

		for _, s := range recorder.Started() {
			assert.False(t, strings.Contains(s.Name(), "SubscribeToChanges"), "the SubscribeToChanges stream has a span: %s", s.Name())
		}
	})
}

// A request served by the edge whose key misses the token cache asks the
// hub (ValidateToken) inside the request's trace: the edge's client span is
// a descendant of the request's span (the inbound traceparent's trace, under
// the gateway's hop span), and the hub's server span is the client span's
// child in that trace. The assembled microgateway serves the request: real
// server, hub-spoke service container, proxy authentication path.
func TestE2E_TokenCacheMissJoinsTheRequestTrace(t *testing.T) {
	forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
		recorder := tracetest.NewSpanRecorder()
		tracing.Use(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)), propagation.TraceContext{})
		t.Cleanup(func() { tracing.Use(nil, nil) })

		r := startReplica(t, sdb, "node-a")
		fwd := newForwarder(t, r.addr)
		baseURL := startEdgeGateway(t, "edge-request-trace", fwd)
		waitOwner(t, r.db, "edge-request-trace", "node-a")

		const inboundTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
		req, err := http.NewRequest(http.MethodPost, baseURL+"/ai/mock-openai/v1/chat/completions",
			strings.NewReader(`{"model":"gpt-4","messages":[{"role":"user","content":"hi"}]}`))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer not-a-known-key-not-a-known-key")
		req.Header.Set("traceparent", "00-"+inboundTrace+"-00f067aa0ba902b7-01")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		resp.Body.Close()
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "the hub does not know the key")

		var client, server sdktrace.ReadOnlySpan
		require.Eventually(t, func() bool {
			client, server = nil, nil
			for _, s := range recorder.Ended() {
				if s.Name() != validateTokenRPC {
					continue
				}
				switch s.SpanKind() {
				case trace.SpanKindClient:
					client = s
				case trace.SpanKindServer:
					server = s
				}
			}
			return client != nil && server != nil
		}, 5*time.Second, 20*time.Millisecond, "no ValidateToken client and server span")

		assert.Equal(t, inboundTrace, client.SpanContext().TraceID().String(), "the edge's ValidateToken span is not in the request's trace")
		assert.Equal(t, inboundTrace, server.SpanContext().TraceID().String(), "the hub's ValidateToken span is not in the request's trace")
		assert.Equal(t, client.SpanContext().SpanID(), server.Parent().SpanID(), "the hub span is not a child of the edge's client span")

		// The client span's parent is a gateway span of this request (the
		// hop span or one of its phase spans), not the remote caller.
		require.True(t, client.Parent().IsValid() && !client.Parent().IsRemote(), "the client span has no local parent")
		var parent sdktrace.ReadOnlySpan
		for _, s := range recorder.Ended() {
			if s.SpanContext().SpanID() == client.Parent().SpanID() {
				parent = s
			}
		}
		require.NotNil(t, parent, "the client span's parent was not recorded")
		assert.Equal(t, inboundTrace, parent.SpanContext().TraceID().String())
	})
}

// startEdgeGateway starts an assembled edge microgateway connected to the
// hub through fwd, validating keys on demand with a token cache, and
// returns its base URL.
func startEdgeGateway(t *testing.T, id string, fwd *forwarder) string {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), id+".db")+"?_busy_timeout=5000"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	t.Cleanup(func() { _ = database.Close(db) })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())

	cfg := &config.Config{
		Server:        config.ServerConfig{Host: "127.0.0.1", Port: port, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second},
		Database:      config.DatabaseConfig{Type: "sqlite"},
		Cache:         config.CacheConfig{Enabled: true, MaxSize: 100, TTL: 5 * time.Minute},
		Security:      config.SecurityConfig{EncryptionKey: encryptionKey, JWTSecret: "test-secret-key"},
		Observability: config.ObservabilityConfig{LogLevel: "error", LogFormat: "json"},
		HubSpoke: config.HubSpokeConfig{
			Mode: "edge", EdgeID: id, ControlEndpoint: fwd.addr(), ClientToken: authToken, AllowInsecure: true,
			ReconnectInterval: 100 * time.Millisecond, HeartbeatInterval: 300 * time.Millisecond, SyncTimeout: 5 * time.Second,
			TokenCacheEnabled: true, TokenCacheTTL: 5 * time.Minute, TokenCacheMaxSize: 100, TokenCacheCleanupInt: time.Minute,
		},
	}
	client := edgegrpc.NewSimpleEdgeClient(cfg, "e2e", "hash", "now")
	require.NoError(t, client.Start())
	t.Cleanup(func() { _ = client.Stop() })

	container, err := services.NewHubSpokeServiceContainer(db, cfg)
	require.NoError(t, err)
	hybrid, ok := container.GatewayService.(*services.HybridGatewayService)
	require.True(t, ok, "an edge validates keys through the hybrid gateway service")
	hybrid.SetEdgeClient(client)

	srv, err := server.New(cfg, container.ServiceContainer, "test", "test", "test")
	require.NoError(t, err)
	go func() {
		if err := srv.Start(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Logf("edge server exited: %v", err)
		}
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	require.Eventually(t, func() bool {
		resp, err := http.Get(baseURL + "/health")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 10*time.Second, 100*time.Millisecond, "the edge gateway never became healthy")
	return baseURL
}
