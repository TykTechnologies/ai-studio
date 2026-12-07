package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/v2/pkg/tracing"
)

// setupEarlyLogging installs the trace hook on the global logger: a line
// logged with a traced context carries trace_id and span_id, one without
// carries neither.
func TestSetupEarlyLoggingInstallsTraceHook(t *testing.T) {
	prevLogger, prevLevel := log.Logger, zerolog.GlobalLevel()
	t.Cleanup(func() {
		log.Logger = prevLogger
		zerolog.SetGlobalLevel(prevLevel)
	})
	t.Setenv("LOG_LEVEL", "")
	t.Setenv("LOG_FORMAT", "")
	setupEarlyLogging(io.Discard)

	var buf bytes.Buffer
	l := log.Logger.Output(&buf) // keeps the hooks
	// A caller's traceparent, extracted as the proxy does (Init installs the
	// W3C propagator even with export off).
	if _, err := tracing.Init(context.Background(), tracing.Config{}); err != nil {
		t.Fatal(err)
	}
	ctx := tracing.ExtractIncoming(context.Background(), map[string][]string{
		"Traceparent": {"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"},
	})

	l.Info().Ctx(ctx).Msg("traced")
	l.Info().Msg("untraced")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 lines, got %q", buf.String())
	}
	var traced, untraced map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &traced); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &untraced); err != nil {
		t.Fatal(err)
	}
	if traced["trace_id"] != "4bf92f3577b34da6a3ce929d0e0e4736" || traced["span_id"] != "00f067aa0ba902b7" {
		t.Errorf("traced line = %v, want the caller's trace_id and span_id", traced)
	}
	if _, ok := untraced["trace_id"]; ok {
		t.Errorf("untraced line has trace_id: %v", untraced)
	}
	if _, ok := untraced["span_id"]; ok {
		t.Errorf("untraced line has span_id: %v", untraced)
	}
}
