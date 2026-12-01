package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"go.opentelemetry.io/otel/trace"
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
	setupEarlyLogging()

	var buf bytes.Buffer
	l := log.Logger.Output(&buf) // keeps the hooks
	tid, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	sid, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	ctx := trace.ContextWithRemoteSpanContext(context.Background(),
		trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: sid, Remote: true}))

	l.Info().Ctx(ctx).Msg("traced")
	traced := buf.String()
	if !strings.Contains(traced, `"trace_id":"4bf92f3577b34da6a3ce929d0e0e4736"`) ||
		!strings.Contains(traced, `"span_id":"00f067aa0ba902b7"`) {
		t.Errorf("traced line lacks the trace fields: %s", traced)
	}
	buf.Reset()
	l.Info().Msg("untraced")
	if strings.Contains(buf.String(), "trace_id") || strings.Contains(buf.String(), "span_id") {
		t.Errorf("untraced line has trace fields: %s", buf.String())
	}
}
