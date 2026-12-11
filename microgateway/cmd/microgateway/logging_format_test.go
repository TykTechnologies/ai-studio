package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/pkg/tracing"
)

// restoreLogging puts back the zerolog globals and the logger package's
// logger that the logging setup changes. No t.Parallel in these tests: they
// swap the global logger.
func restoreLogging(t *testing.T) {
	t.Helper()
	prevLogger, prevLevel, prevTimeFormat := log.Logger, zerolog.GlobalLevel(), zerolog.TimeFieldFormat
	prevStudioLog := logger.Log.Logger()
	t.Cleanup(func() {
		log.Logger = prevLogger
		zerolog.SetGlobalLevel(prevLevel)
		zerolog.TimeFieldFormat = prevTimeFormat
		logger.Use(prevStudioLog)
	})
}

// tracedContext carries a caller's traceparent, extracted as the proxy does.
func tracedContext(t *testing.T) context.Context {
	t.Helper()
	if _, err := tracing.Init(context.Background(), tracing.Config{}); err != nil {
		t.Fatal(err)
	}
	return tracing.ExtractIncoming(context.Background(), map[string][]string{
		"Traceparent": {"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"},
	})
}

// jsonLines parses every line of out as one JSON object.
func jsonLines(t *testing.T, out string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("line is not one JSON object: %q: %v", line, err)
		}
		lines = append(lines, m)
	}
	return lines
}

// LOG_FORMAT=json: each line is one JSON object with level, time and
// message, trace_id/span_id on traced lines, and LOG_LEVEL filters.
func TestSetupLoggingJSON(t *testing.T) {
	restoreLogging(t)
	var buf bytes.Buffer
	setupLogging(config.ObservabilityConfig{LogFormat: "json", LogLevel: "info"}, &buf)
	ctx := tracedContext(t)

	log.Debug().Msg("below level")
	log.Info().Ctx(ctx).Str("k", "v").Msg("traced")
	log.Warn().Msg("untraced")

	lines := jsonLines(t, buf.String())
	if len(lines) != 2 {
		t.Fatalf("want 2 lines (debug filtered at info), got %q", buf.String())
	}
	traced, untraced := lines[0], lines[1]
	if traced["level"] != "info" || traced["message"] != "traced" || traced["k"] != "v" {
		t.Errorf("traced line = %v", traced)
	}
	if traced["trace_id"] != "4bf92f3577b34da6a3ce929d0e0e4736" || traced["span_id"] != "00f067aa0ba902b7" {
		t.Errorf("traced line = %v, want the caller's trace_id and span_id", traced)
	}
	if untraced["level"] != "warn" || untraced["message"] != "untraced" {
		t.Errorf("untraced line = %v", untraced)
	}
	if _, ok := untraced["trace_id"]; ok {
		t.Errorf("untraced line has trace_id: %v", untraced)
	}
	for _, l := range lines {
		ts, ok := l["time"].(string)
		if !ok {
			t.Fatalf("line has no string time: %v", l)
		}
		if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
			t.Errorf("time %q is not RFC3339Nano: %v", ts, err)
		}
	}
}

// LOG_FORMAT=text: console output, not JSON, and LOG_LEVEL filters.
func TestSetupLoggingText(t *testing.T) {
	restoreLogging(t)
	var buf bytes.Buffer
	setupLogging(config.ObservabilityConfig{LogFormat: "text", LogLevel: "debug"}, &buf)

	log.Trace().Msg("below level")
	log.Debug().Msg("console line")

	out := buf.String()
	if strings.Count(strings.TrimSpace(out), "\n") != 0 {
		t.Fatalf("want 1 line (trace filtered at debug), got %q", out)
	}
	if !strings.Contains(out, "DBG") || !strings.Contains(out, "console line") {
		t.Errorf("want a console DBG line, got %q", out)
	}
	if json.Valid(bytes.TrimSpace(buf.Bytes())) {
		t.Errorf("text format printed JSON: %q", out)
	}
}

// Lines logged while config loads already use LOG_FORMAT and LOG_LEVEL from
// the environment.
func TestSetupEarlyLoggingJSONFromEnv(t *testing.T) {
	restoreLogging(t)
	t.Setenv("LOG_FORMAT", "json")
	t.Setenv("LOG_LEVEL", "warn")
	var buf bytes.Buffer
	setupEarlyLogging(&buf)

	log.Info().Msg("below level")
	log.Warn().Msg("early")

	lines := jsonLines(t, buf.String())
	if len(lines) != 1 || lines[0]["level"] != "warn" || lines[0]["message"] != "early" {
		t.Fatalf("want one warn JSON line, got %q", buf.String())
	}
}

// Studio packages log through the logger package: setupLogging installs the
// edge logger there at the configured level and format (TAS-68).
func TestSetupLoggingInstallsStudioLogger(t *testing.T) {
	restoreLogging(t)

	var buf bytes.Buffer
	setupLogging(config.ObservabilityConfig{LogFormat: "json", LogLevel: "info"}, &buf)
	if logger.GetLevel() != zerolog.InfoLevel || logger.IsDebugEnabled() {
		t.Fatalf("info edge: logger level = %v, IsDebugEnabled = %v", logger.GetLevel(), logger.IsDebugEnabled())
	}
	logger.Debug("studio debug")
	logger.Error("studio error")
	lines := jsonLines(t, buf.String())
	if len(lines) != 1 || lines[0]["level"] != "error" || lines[0]["message"] != "studio error" {
		t.Fatalf("info edge: want only the studio error line as JSON, got %q", buf.String())
	}

	buf.Reset()
	setupLogging(config.ObservabilityConfig{LogFormat: "text", LogLevel: "debug"}, &buf)
	if logger.GetLevel() != zerolog.DebugLevel || !logger.IsDebugEnabled() {
		t.Fatalf("debug edge: logger level = %v, IsDebugEnabled = %v", logger.GetLevel(), logger.IsDebugEnabled())
	}
	logger.Log.Trace().Msg("studio trace")
	logger.Debug("studio debug")
	out := buf.String()
	if strings.Count(strings.TrimSpace(out), "\n") != 0 || !strings.Contains(out, "DBG") || !strings.Contains(out, "studio debug") {
		t.Fatalf("debug edge: want one console DBG studio line, got %q", out)
	}
}

// Studio-package lines logged while config loads are kept, at the early
// LOG_LEVEL.
func TestSetupEarlyLoggingInstallsStudioLogger(t *testing.T) {
	restoreLogging(t)
	t.Setenv("LOG_FORMAT", "json")
	t.Setenv("LOG_LEVEL", "warn")
	var buf bytes.Buffer
	setupEarlyLogging(&buf)

	logger.Info("studio info")
	logger.Warn("studio warn")
	lines := jsonLines(t, buf.String())
	if len(lines) != 1 || lines[0]["level"] != "warn" || lines[0]["message"] != "studio warn" {
		t.Fatalf("want one warn studio line, got %q", buf.String())
	}
}

// With LOG_LEVEL unset, early logging is at LOG_LEVEL's default, info, for
// the edge's own lines and Studio's alike.
func TestSetupEarlyLoggingDefaultsToInfo(t *testing.T) {
	restoreLogging(t)
	t.Setenv("LOG_FORMAT", "json")
	t.Setenv("LOG_LEVEL", "")
	var buf bytes.Buffer
	setupEarlyLogging(&buf)

	if zerolog.GlobalLevel() != zerolog.InfoLevel || logger.GetLevel() != zerolog.InfoLevel || logger.IsDebugEnabled() {
		t.Fatalf("global level = %v, logger level = %v, IsDebugEnabled = %v; want info, info, false",
			zerolog.GlobalLevel(), logger.GetLevel(), logger.IsDebugEnabled())
	}
	log.Debug().Msg("edge debug")
	logger.Debug("studio debug")
	log.Info().Msg("edge info")
	lines := jsonLines(t, buf.String())
	if len(lines) != 1 || lines[0]["message"] != "edge info" {
		t.Fatalf("want only the info line, got %q", buf.String())
	}
}
