package cluster

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/TykTechnologies/midsommar/v2/pkg/tracing"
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
