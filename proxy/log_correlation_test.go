package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gosimple/slug"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard/netguardtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

// Studio's request-path log lines carry the request's trace: a request with
// an inbound traceparent logs, from inside the proxy hop, lines whose
// trace_id and span_id are those of the hop's span; a request with no trace
// logs lines with neither field. The logger is set up as logger.Init does it.
func TestProxyLogLinesCarryTheRequestTrace(t *testing.T) {
	netguardtest.AllowInternal(t)
	db, cancel := setupTest(t)
	defer tearDownTest(db, cancel)
	service := services.NewService(db)
	budgetService := budget.NewService(db, services.NewTestNotificationService(db))

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"completion":"ok"}`))
	}))
	defer upstream.Close()

	cred := &models.Credential{Secret: "log-correlation-cred", Active: true}
	require.NoError(t, db.Create(cred).Error)
	app := &models.App{Name: "Log correlation app", CredentialID: cred.ID}
	require.NoError(t, db.Create(app).Error)
	llm := &models.LLM{Name: "Log correlation LLM", APIKey: "sk-fake", APIEndpoint: upstream.URL,
		Vendor: models.MOCK_VENDOR, Active: true, DefaultModel: "m"}
	require.NoError(t, db.Create(llm).Error)
	require.NoError(t, app.AddLLM(db, llm))
	p := NewProxy(service, &Config{Port: 8080}, budgetService)
	require.NoError(t, p.loadResources())

	logged := &lockedBuffer{}
	prevLog, prevLevel := logger.Log.Logger(), zerolog.GlobalLevel()
	logger.Use(zerolog.New(logged).Hook(logger.TraceHook))
	zerolog.SetGlobalLevel(zerolog.DebugLevel)
	t.Cleanup(func() {
		logger.Use(prevLog)
		zerolog.SetGlobalLevel(prevLevel)
	})

	call := func(traceparent string) []map[string]any {
		t.Helper()
		logged.Reset()
		req := httptest.NewRequest("POST", "/llm/rest/"+slug.Make(llm.Name)+"/v1/chat/completions",
			strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", cred.Secret)
		if traceparent != "" {
			req.Header.Set("traceparent", traceparent)
		}
		req = req.WithContext(context.WithValue(req.Context(), "app", app))
		w := httptest.NewRecorder()
		p.createHandler().ServeHTTP(w, req)
		p.analyzers.Wait() // the request's analysis logs too
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())

		var lines []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
			var m map[string]any
			require.NoError(t, json.Unmarshal([]byte(line), &m), line)
			lines = append(lines, m)
		}
		// The upstream-host line is logged inside the hop's span.
		var hop bool
		for _, m := range lines {
			if msg, _ := m["message"].(string); strings.HasPrefix(msg, "LLM proxy upstream host") {
				hop = true
			}
		}
		require.True(t, hop, "the request logged no upstream-host line: %s", logged.String())
		return lines
	}

	t.Run("untraced request", func(t *testing.T) {
		previous := otel.GetTracerProvider()
		otel.SetTracerProvider(noop.NewTracerProvider())
		t.Cleanup(func() { otel.SetTracerProvider(previous) })
		for _, m := range call("") {
			require.NotContains(t, m, logger.FieldTraceID, "untraced line %v", m)
			require.NotContains(t, m, logger.FieldSpanID, "untraced line %v", m)
		}
	})
	t.Run("traced request", func(t *testing.T) {
		recorder := withSpanRecorder(t)
		const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
		lines := call("00-" + traceID + "-00f067aa0ba902b7-01")

		// The hop is the one SERVER span; its phase spans are its children.
		var servers []sdktrace.ReadOnlySpan
		for _, s := range recorder.Ended() {
			if s.SpanKind() == trace.SpanKindServer {
				servers = append(servers, s)
			}
		}
		require.Len(t, servers, 1, "one hop span")
		hop := servers[0].SpanContext()
		require.Equal(t, traceID, hop.TraceID().String())
		for _, m := range lines {
			if msg, _ := m["message"].(string); strings.HasPrefix(msg, "LLM proxy upstream host") {
				require.Equal(t, hop.TraceID().String(), m[logger.FieldTraceID], "trace_id of %v", m)
				require.Equal(t, hop.SpanID().String(), m[logger.FieldSpanID], "span_id of %v", m)
			}
		}
	})

}

// lockedBuffer is a bytes.Buffer safe for the analytics goroutine to log to
// while the request is still being served.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *lockedBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}
