package logger

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"go.opentelemetry.io/otel/trace"
)

func spanContext(t *testing.T) (context.Context, trace.SpanContext) {
	t.Helper()
	tid, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	sid, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: sid, TraceFlags: trace.FlagsSampled, Remote: true})
	return trace.ContextWithRemoteSpanContext(context.Background(), sc), sc
}

func fields(t *testing.T, line string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		t.Fatalf("not a JSON log line: %q", line)
	}
	return m
}

// Init installs the hook on Studio's logger and zerolog's global logger: a
// line logged with a traced context carries trace_id and span_id, and a line
// without one (no context, or a context with no valid span) carries neither.
func TestInitInstallsTraceHook(t *testing.T) {
	prevLog, prevGlobal, prevLevel := Log, log.Logger, zerolog.GlobalLevel()
	t.Cleanup(func() {
		Log, log.Logger = prevLog, prevGlobal
		zerolog.SetGlobalLevel(prevLevel)
		configured.Store(false)
	})
	Init("info")

	ctx, sc := spanContext(t)
	for name, l := range map[string]zerolog.Logger{"logger.Log": Log, "log.Logger": log.Logger} {
		var buf bytes.Buffer
		l = l.Output(&buf) // keeps the hooks Init installed
		l.Info().Ctx(ctx).Msg("traced")
		l.Info().Msg("no context")
		l.Info().Ctx(context.Background()).Msg("no span")

		lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
		if len(lines) != 3 {
			t.Fatalf("%s: want 3 lines, got %q", name, buf.String())
		}
		traced := fields(t, lines[0])
		if traced[FieldTraceID] != sc.TraceID().String() || traced[FieldSpanID] != sc.SpanID().String() {
			t.Errorf("%s: traced line = %v, want trace_id %s span_id %s", name, traced, sc.TraceID(), sc.SpanID())
		}
		for _, line := range lines[1:] {
			m := fields(t, line)
			if _, ok := m[FieldTraceID]; ok {
				t.Errorf("%s: untraced line has trace_id: %s", name, line)
			}
			if _, ok := m[FieldSpanID]; ok {
				t.Errorf("%s: untraced line has span_id: %s", name, line)
			}
		}
	}
}

// The hook is not forced onto a host's logger.
func TestUseLeavesTheHostLoggerAlone(t *testing.T) {
	prev := Log
	t.Cleanup(func() { Log = prev; configured.Store(false) })
	var buf bytes.Buffer
	Use(zerolog.New(&buf))
	ctx, _ := spanContext(t)
	Log.Info().Ctx(ctx).Msg("host line")
	if strings.Contains(buf.String(), FieldTraceID) {
		t.Errorf("Use added the trace hook to the host's logger: %s", buf.String())
	}
}
