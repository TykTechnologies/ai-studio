package metrics

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	otelprometheus "go.opentelemetry.io/otel/exporters/prometheus"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/embedded"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// refusingProvider hands out meters that refuse the instruments refuse
// selects, returning a nil instrument and an error, as a broken or
// misconfigured meter might.
type refusingProvider struct {
	embedded.MeterProvider
	inner  otelmetric.MeterProvider
	refuse func(name string) bool
}

func (p refusingProvider) Meter(name string, opts ...otelmetric.MeterOption) otelmetric.Meter {
	return refusingMeter{Meter: p.inner.Meter(name, opts...), refuse: p.refuse}
}

type refusingMeter struct {
	otelmetric.Meter
	refuse func(name string) bool
}

func refuseOr[T any](m refusingMeter, name string, create func() (T, error)) (T, error) {
	if m.refuse(name) {
		var zero T
		return zero, errors.New("refused by test meter")
	}
	return create()
}

func (m refusingMeter) Int64Counter(n string, o ...otelmetric.Int64CounterOption) (otelmetric.Int64Counter, error) {
	return refuseOr(m, n, func() (otelmetric.Int64Counter, error) { return m.Meter.Int64Counter(n, o...) })
}

func (m refusingMeter) Float64Counter(n string, o ...otelmetric.Float64CounterOption) (otelmetric.Float64Counter, error) {
	return refuseOr(m, n, func() (otelmetric.Float64Counter, error) { return m.Meter.Float64Counter(n, o...) })
}

func (m refusingMeter) Int64UpDownCounter(n string, o ...otelmetric.Int64UpDownCounterOption) (otelmetric.Int64UpDownCounter, error) {
	return refuseOr(m, n, func() (otelmetric.Int64UpDownCounter, error) { return m.Meter.Int64UpDownCounter(n, o...) })
}

func (m refusingMeter) Int64Histogram(n string, o ...otelmetric.Int64HistogramOption) (otelmetric.Int64Histogram, error) {
	return refuseOr(m, n, func() (otelmetric.Int64Histogram, error) { return m.Meter.Int64Histogram(n, o...) })
}

func (m refusingMeter) Float64Histogram(n string, o ...otelmetric.Float64HistogramOption) (otelmetric.Float64Histogram, error) {
	return refuseOr(m, n, func() (otelmetric.Float64Histogram, error) { return m.Meter.Float64Histogram(n, o...) })
}

func (m refusingMeter) Int64ObservableGauge(n string, o ...otelmetric.Int64ObservableGaugeOption) (otelmetric.Int64ObservableGauge, error) {
	return refuseOr(m, n, func() (otelmetric.Int64ObservableGauge, error) { return m.Meter.Int64ObservableGauge(n, o...) })
}

func (m refusingMeter) Int64ObservableCounter(n string, o ...otelmetric.Int64ObservableCounterOption) (otelmetric.Int64ObservableCounter, error) {
	return refuseOr(m, n, func() (otelmetric.Int64ObservableCounter, error) { return m.Meter.Int64ObservableCounter(n, o...) })
}

func (m refusingMeter) Float64ObservableGauge(n string, o ...otelmetric.Float64ObservableGaugeOption) (otelmetric.Float64ObservableGauge, error) {
	return refuseOr(m, n, func() (otelmetric.Float64ObservableGauge, error) { return m.Meter.Float64ObservableGauge(n, o...) })
}

// captureLog sends the global zerolog logger to a buffer for the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = old })
	return &buf
}

func collectNames(t *testing.T, reader sdkmetric.Reader) map[string]bool {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			names[m.Name] = true
		}
	}
	return names
}

// recordEverything calls every recorder of the package once.
func recordEverything(ctx context.Context) {
	RecordRequest(ctx, "app1", "openai", "gpt-4", 200)
	RecordTokens(ctx, "openai", "gpt-4", "prompt", 100)
	RecordCost(ctx, "openai", "gpt-4", "app1", 0.05)
	RecordDecisionQuestions(ctx, "openai", "gpt-4", 1, 1)
	RecordToolCall(ctx, "search", "app1")
	RecordPolicyBlock(ctx, "content_filter", "filter")
	RecordFailover(ctx, "a", "b", "status_500")
	RecordComplianceEvent(ctx, "pii", "high", "f")
	RecordGuardrail(ctx, "p", "clean", "block", "input", 0.1)
	RecordGuardrailSegments(ctx, "p", "input", "scanned", 1)
	RecordGuardrailCache(ctx, "p", "hit")
	RecordGuardrailAbandoned(ctx, "p")
	RecordGuardrailShadowDropped(ctx, "p", "queue_full")
	RecordGuardrailTemplate(ctx, "p", "hit")
	RecordGuardrailTemplateExempt(ctx, "p", 0.2)
	RecordGuardrailError(ctx, "p", "open")
	RecordGoroutinePanic(ctx, "g")
	RecordAgentHeaderInvalid(ctx, "codex", "thread-id")
	RecordAgentSessionsNotRecorded(ctx, 1)
	RecordAgentTypesNotListed(ctx, 1)
	RecordAgentTypeCallsDropped(ctx, 1)
	RecordLedgerCall("recorded")
	RecordAgentTokens(ctx, "codex", "main", "openai", "prompt", 1)
	ObserveRequestDuration(ctx, "openai", "gpt-4", true, 1.5, http.StatusOK)
	ObserveToolDuration(ctx, "search", 0.3)
	ObserveTimeToFirstToken(ctx, "openai", "gpt-4", 0.2)
	ObserveTimePerOutputToken(ctx, "openai", "gpt-4", 1, 10)
	IncrementInflight(ctx, "openai")
	DecrementInflight(ctx, "openai")
	RecordNativeRequest(ctx, "anthropic", "op", 200, 0.1)
	RecordNativeResultsBytes(ctx, "anthropic", "op", 10)
	RecordNativeReconcile(ctx, "anthropic", "batch", "settled")
	AddDBWritesHeld(ctx, 1)
	RecordDBUnavailableResponse(ctx)
	RecordDBWriteHold(ctx, "succeeded", 1, 0.5)
	RecordTracingCaptureDropped(ctx, "span", 1)
	RecordTracingExportAttributeDropped(ctx, "unregistered_tyk")
	RecordAgentSessionClosed(ctx, 1, 2)
	RecordAgentTurnClosed(ctx, 1, 1, 1)
	RecordAgentCost(ctx, 1, "USD", 10)
	RecordCorrelationLink(ctx, "exact", "r")
	RecordExportFailure(ctx, "e")
	RecordCoverage(1, true)
	RecordPartitionCreated(ctx, "t")
	RecordPartitionDropped(ctx, "t")
	RecordPartitionFailure(ctx, "t", "drop")
}

// A meter that refuses one instrument costs that instrument only: a warning
// is logged, the refused instrument records nothing without panicking, and
// the other instruments keep recording.
func TestRefusedInstrumentIsANoop(t *testing.T) {
	logs := captureLog(t)
	refused := map[string]bool{
		"aistudio_llm_requests_total": true, // sync instrument
		"aistudio_db_writable":        true, // observable instrument
		"tyk_agent_cost":              true, // agent instrument set
	}
	reader := sdkmetric.NewManualReader()
	InitWithProvider(refusingProvider{
		inner:  sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
		refuse: func(name string) bool { return refused[name] },
	})
	t.Cleanup(func() { Init() })
	SetDatabaseState(func() (bool, int64) { return true, 0 })
	t.Cleanup(func() { SetDatabaseState(nil) })

	recordEverything(context.Background())

	names := collectNames(t, reader)
	for name := range refused {
		if names[name] {
			t.Errorf("%s was refused but reported", name)
		}
		if !strings.Contains(logs.String(), `"instrument":"`+name+`"`) {
			t.Errorf("no warning logged for %s; log: %s", name, logs.String())
		}
	}
	for _, name := range []string{"aistudio_llm_cost_total", "gen_ai.client.token.usage", "aistudio_db_failovers_total", "tyk_agent_session_duration"} {
		if !names[name] {
			t.Errorf("%s not reported; the other instruments must keep recording", name)
		}
	}
	if !strings.Contains(logs.String(), `"level":"warn"`) {
		t.Errorf("refusal not logged as a warning: %s", logs.String())
	}
}

// Even a meter that refuses every instrument leaves every recorder safe.
func TestEveryInstrumentRefusedRecordsNothing(t *testing.T) {
	captureLog(t)
	reader := sdkmetric.NewManualReader()
	InitWithProvider(refusingProvider{
		inner:  sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
		refuse: func(string) bool { return true },
	})
	t.Cleanup(func() { Init() })

	recordEverything(context.Background())

	if names := collectNames(t, reader); len(names) != 0 {
		t.Errorf("refused instruments reported: %v", names)
	}
}

// A Prometheus exporter error is returned (InitE) or logged (Init), never a
// panic; metrics stay off and every recorder is a no-op.
func TestPrometheusExporterErrorDoesNotPanic(t *testing.T) {
	logs := captureLog(t)
	newPrometheusExporter = func(...otelprometheus.Option) (*otelprometheus.Exporter, error) {
		return nil, errors.New("exporter broken")
	}
	t.Cleanup(func() {
		newPrometheusExporter = otelprometheus.New
		Init()
	})

	h, _, err := InitE()
	if err == nil || !strings.Contains(err.Error(), "exporter broken") {
		t.Fatalf("InitE error = %v, want the exporter error", err)
	}
	if h != nil || Handler() != nil {
		t.Error("no handler should be served when the exporter failed")
	}
	if Register() == nil {
		t.Error("Register should fail without a Prometheus registry")
	}
	recordEverything(context.Background())

	if h := Init(); h != nil {
		t.Error("Init should return a nil handler when the exporter failed")
	}
	if !strings.Contains(logs.String(), "exporter broken") || !strings.Contains(logs.String(), `"level":"error"`) {
		t.Errorf("Init did not log the exporter error: %s", logs.String())
	}
}
