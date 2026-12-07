package otelsetup

import (
	"bytes"
	"encoding/json"
	"errors"
	stdlog "log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"go.opentelemetry.io/otel"

	"github.com/TykTechnologies/midsommar/v2/logger"
)

// captureLogs routes the logger package and the standard library log into
// buffers until the test ends. Not safe with t.Parallel.
func captureLogs(t *testing.T) (zl, std *bytes.Buffer) {
	t.Helper()
	zl, std = &bytes.Buffer{}, &bytes.Buffer{}
	prev := *logger.Current()
	logger.Use(zerolog.New(zl).Level(zerolog.InfoLevel))
	stdlog.SetOutput(std)
	t.Cleanup(func() {
		logger.Use(prev)
		stdlog.SetOutput(os.Stderr)
	})
	return zl, std
}

// warnings returns the warn-level lines in buf as JSON objects.
func warnings(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line is not JSON: %q", line)
		}
		if m["level"] == "warn" {
			out = append(out, m)
		}
	}
	return out
}

func TestFailureReporterWarnsOncePerIntervalWithCount(t *testing.T) {
	zl, _ := captureLogs(t)
	r := &FailureReporter{Interval: 200 * time.Millisecond, Msg: "periodic", FinalMsg: "final"}
	boom := errors.New("export failed")

	r.Fail(boom) // warns: 1
	r.Fail(boom)
	r.Fail(boom)
	if got := warnings(t, zl); len(got) != 1 || got[0]["failed_exports"] != 1.0 || got[0]["message"] != "periodic" {
		t.Fatalf("after three quick failures: %v, want one warning with failed_exports=1", got)
	}

	time.Sleep(250 * time.Millisecond)
	r.Fail(boom) // warns: the two counted since, plus this one
	r.Fail(boom)
	got := warnings(t, zl)
	if len(got) != 2 || got[1]["failed_exports"] != 3.0 || got[1]["error"] != "export failed" {
		t.Fatalf("after the interval: %v, want a second warning with failed_exports=3", got)
	}

	r.Flush()
	got = warnings(t, zl)
	if len(got) != 3 || got[2]["failed_exports"] != 1.0 || got[2]["message"] != "final" {
		t.Fatalf("after Flush: %v, want a final warning with failed_exports=1", got)
	}
	r.Flush()
	if n := len(warnings(t, zl)); n != 3 {
		t.Fatalf("Flush with nothing pending logged again (%d warnings)", n)
	}
}

// resetErrorHandler lets a test install the handler again.
func resetErrorHandler(t *testing.T) {
	t.Helper()
	reset := func() {
		errorHandlerOnce = sync.Once{}
		errorHandlerHost.Store(false)
		errorReporter.mu.Lock()
		errorReporter.failed, errorReporter.lastWarn = 0, time.Time{}
		errorReporter.mu.Unlock()
	}
	reset()
	t.Cleanup(reset)
}

// The installed handler logs through the logger package's current logger,
// which is the host's when it passed studio.Options.Logger (logger.Use, as
// captureLogs does here).
func TestErrorHandlerIsRateLimitedAndRedacted(t *testing.T) {
	resetErrorHandler(t)
	zl, std := captureLogs(t)
	InstallErrorHandler()

	for i := 0; i < 5; i++ {
		otel.Handle(errors.New(`queue full; Post "https://user:CANARY-PASS@collector:4318/v1/traces?tenant=CANARY-Q": refused`))
	}
	got := warnings(t, zl)
	if len(got) != 1 || got[0]["otel_errors"] != 1.0 {
		t.Fatalf("five errors in a row gave %v, want one warning with otel_errors=1", got)
	}
	if out := zl.String(); strings.Contains(out, "CANARY") || !strings.Contains(out, "https://collector:4318/v1/traces") {
		t.Errorf("handler output is not redacted: %s", out)
	}
	if std.Len() != 0 {
		t.Errorf("OTel errors reached the standard library log: %s", std.String())
	}
}

func TestErrorHandlerLeftToHost(t *testing.T) {
	resetErrorHandler(t)
	captureLogs(t)
	var hostGot []error
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { hostGot = append(hostGot, err) }))

	LeaveErrorHandlerToHost()
	InstallErrorHandler()
	otel.Handle(errors.New("host's error"))

	if len(hostGot) != 1 {
		t.Fatalf("the host's error handler got %d errors, want 1: InstallErrorHandler replaced it", len(hostGot))
	}
}

func TestRedact(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "x-scope-orgid=CANARY-ORG,x-custom=CANARY%20SPACED")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_HEADERS", "x-short=on")

	in := strings.Join([]string{
		`Post "https://alice:CANARY-PW@otlp.example.com:4318/v1/traces?tenant=CANARY-TENANT&x=1#CANARY-FRAG": dial tcp: refused`,
		`grpc dial otlp://bob@collector:4317?CANARY-BARE`,
		`headers: Authorization: Bearer CANARY-BEARER, x-api-key=CANARY-APIKEY; token=CANARY-TOKEN`,
		`quoted: token="CANARY QUOTED", Authorization: 'Bearer CANARY-SQ', {"api_key": "CANARY-JSON"}`,
		`escaped: token="abc\"CANARY-ESC" body: {\"token\":\"CANARY-ESCJSON\"}`,
		`unclosed: token="CANARY-UNCLOSED`,
		`header map: map[Authorization:[Bearer CANARY-HDRMAP]]`,
		`json array: "Authorization": ["Bearer CANARY-JSONARR"]`,
		`more: token="CANARY,with;sep"; password='CANARY-SQ2'; secret = "CANARY-SPACED"; token=""`,
		`keep: other="KEEP1", note='KEEP2', {"api_key": "CANARY-J2", "model": "KEEP3"}, status: "KEEP4"`,
		`echoed org CANARY-ORG and CANARY SPACED`,
		`exporter is on`,
	}, "\n")
	// Each line on its own, so a quoted match cannot run into the next case.
	var lines []string
	for _, line := range strings.Split(in, "\n") {
		lines = append(lines, Redact(line))
	}
	out := strings.Join(lines, "\n")

	if strings.Contains(out, "CANARY") || strings.Contains(out, "alice") || strings.Contains(out, "bob@") {
		t.Errorf("Redact left a credential:\n%s", out)
	}
	for _, keep := range []string{
		"https://otlp.example.com:4318/v1/traces",
		"otlp://collector:4317",
		"Authorization: [REDACTED]",
		"x-api-key=[REDACTED]",
		"dial tcp: refused",
		`other="KEEP1"`,
		`note='KEEP2'`,
		`"model": "KEEP3"`,
		`status: "KEEP4"`,
		"exporter is on", // a short header value ("on") is not replaced
	} {
		if !strings.Contains(out, keep) {
			t.Errorf("Redact output lacks %q:\n%s", keep, out)
		}
	}
}
