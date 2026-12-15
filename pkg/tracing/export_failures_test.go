package tracing

import (
	"bytes"
	"context"
	"encoding/json"
	stdlog "log"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/TykTechnologies/midsommar/v2/logger"
)

// An unreachable collector costs one structured warning per interval with a
// count, and a final count on shutdown; nothing reaches the standard library
// log, and the endpoint's query string is not logged.
func TestSpanExportFailuresAreRateLimitedWarnings(t *testing.T) {
	isolate(t)
	// The OTLP HTTP exporter retries a refused connection until the export
	// timeout (200ms below), so each failed export takes that long. The
	// interval must hold three of them with room to spare.
	const interval = 1500 * time.Millisecond
	prevInterval := exportReportInterval
	exportReportInterval = interval
	t.Cleanup(func() { exportReportInterval = prevInterval })

	zl, std := &bytes.Buffer{}, &bytes.Buffer{}
	prevLogger := *logger.Current()
	logger.Use(zerolog.New(zl).Level(zerolog.InfoLevel))
	stdlog.SetOutput(std)
	t.Cleanup(func() {
		logger.Use(prevLogger)
		stdlog.SetOutput(os.Stderr)
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close() // nothing listens there now
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "http://"+addr+"/v1/traces?tenant=CANARY-TENANT")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_TIMEOUT", "200")

	shutdown, err := Init(context.Background(), Config{ServiceName: "export-failures-test"})
	if err != nil {
		t.Fatal(err)
	}
	tp, ok := otel.GetTracerProvider().(*sdktrace.TracerProvider)
	if !ok {
		t.Fatalf("Init installed a %T, want the SDK provider", otel.GetTracerProvider())
	}
	export := func() {
		t.Helper()
		_, span := tp.Tracer("test").Start(context.Background(), "op")
		span.End()
		if err := tp.ForceFlush(context.Background()); err != nil {
			t.Errorf("a failed export reached the provider as %v; it should be a warning only", err)
		}
	}
	counts := func() []float64 {
		t.Helper()
		var out []float64
		for _, line := range strings.Split(strings.TrimSpace(zl.String()), "\n") {
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				continue // e.g. Init's info line is JSON too; anything else is not ours
			}
			if m["level"] == "warn" && strings.HasPrefix(m["message"].(string), "tracing: OTLP span export failed") {
				out = append(out, m["failed_exports"].(float64))
			}
		}
		return out
	}

	export() // first failure: warned at once
	export()
	export()
	if got := counts(); len(got) != 1 || got[0] != 1 {
		t.Fatalf("after three failed exports within the interval: warnings with counts %v, want [1]", got)
	}

	time.Sleep(interval + 100*time.Millisecond)
	export() // warned: the two counted since, plus this one
	export()
	if got := counts(); len(got) != 2 || got[1] != 3 {
		t.Fatalf("after the interval: warnings with counts %v, want [1 3]", got)
	}

	if err := shutdown(context.Background()); err != nil {
		t.Logf("shutdown: %v", err)
	}
	if got := counts(); len(got) != 3 || got[2] != 1 {
		t.Fatalf("after shutdown: warnings with counts %v, want [1 3 1]", got)
	}

	if strings.Contains(zl.String(), "CANARY") {
		t.Errorf("the endpoint's query string was logged:\n%s", zl.String())
	}
	if std.Len() != 0 {
		t.Errorf("OTel output reached the standard library log:\n%s", std.String())
	}
}
