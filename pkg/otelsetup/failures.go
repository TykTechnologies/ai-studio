package otelsetup

import (
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"

	"github.com/TykTechnologies/midsommar/v2/logger"
)

// DefaultReportInterval is how often a FailureReporter warns while failures
// continue.
const DefaultReportInterval = time.Minute

// FailureReporter turns repeated OpenTelemetry failures into one warning per
// Interval with a count of the failures since the last one, through the
// logger package's current logger. An unreachable collector then costs a
// warning a minute rather than a line per failed batch. Error text is passed
// through Redact first. The zero value needs only Msg.
type FailureReporter struct {
	// Interval between warnings; zero means DefaultReportInterval.
	Interval time.Duration
	// Msg is the periodic warning.
	Msg string
	// FinalMsg is the warning Flush logs for failures not yet reported;
	// empty means Msg.
	FinalMsg string
	// CountField names the count field; empty means "failed_exports".
	CountField string

	mu       sync.Mutex
	lastWarn time.Time
	failed   int
}

// Fail counts err and warns if Interval has passed since the last warning.
func (r *FailureReporter) Fail(err error) {
	interval := r.Interval
	if interval <= 0 {
		interval = DefaultReportInterval
	}
	r.mu.Lock()
	r.failed++
	if time.Since(r.lastWarn) < interval {
		r.mu.Unlock()
		return
	}
	failed := r.failed
	r.failed, r.lastWarn = 0, time.Now()
	r.mu.Unlock()

	ev := logger.Current().Warn().Int(r.countField(), failed)
	if err != nil {
		ev = ev.Str("error", Redact(err.Error()))
	}
	ev.Msg(r.Msg)
}

// Flush warns with the count of failures not yet reported, if any.
func (r *FailureReporter) Flush() {
	r.mu.Lock()
	failed := r.failed
	r.failed = 0
	r.mu.Unlock()
	if failed == 0 {
		return
	}
	msg := r.FinalMsg
	if msg == "" {
		msg = r.Msg
	}
	logger.Current().Warn().Int(r.countField(), failed).Msg(msg)
}

func (r *FailureReporter) countField() string {
	if r.CountField == "" {
		return "failed_exports"
	}
	return r.CountField
}

// errorReporter rate-limits the OTel errors the global error handler gets.
var errorReporter = &FailureReporter{
	Msg:        "otel: OpenTelemetry error; further errors are counted until the next warning",
	CountField: "otel_errors",
}

var (
	errorHandlerOnce sync.Once
	errorHandlerHost atomic.Bool
)

// InstallErrorHandler sets the OpenTelemetry global error handler to one that
// warns through the logger package, redacted and at most once a minute with a
// count, instead of the SDK default, which prints every error through the
// standard library log. It runs once per process, and not at all after
// LeaveErrorHandlerToHost.
func InstallErrorHandler() {
	if errorHandlerHost.Load() {
		return
	}
	errorHandlerOnce.Do(func() {
		otel.SetErrorHandler(otel.ErrorHandlerFunc(errorReporter.Fail))
	})
}

// LeaveErrorHandlerToHost stops InstallErrorHandler from touching the
// OpenTelemetry globals: an embedding host that supplied its own tracer or
// meter provider, or its own logger, owns them.
func LeaveErrorHandlerToHost() { errorHandlerHost.Store(true) }

// urlPattern matches a URL in error text, up to a space or a quote.
var urlPattern = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.\-]*://[^\s"'<>]+`)

// credentialPairPattern matches a credential-looking "name: value" or
// "name=value" pair and its value: bare (token=abc), quoted with escapes
// (token="a\"b", 'x'), escaped JSON ({\"token\":\"abc\"}), unclosed
// (token="abc), after a "[" as Go prints an http.Header or JSON an array
// (map[Authorization:[Bearer abc]], "Authorization": ["Bearer abc"]), and
// with a Bearer or Basic scheme. Over-matching (max_tokens=5) is safe.
var credentialPairPattern = regexp.MustCompile(`(?i)([\w\-]*(?:authorization|api[\-_]?key|token|secret|password|cookie|x-honeycomb-team)[\w\-]*)(\\?["']?\s*[:=]\s*)\[?(?:\\"(?:[^\\]|\\[^"])*\\"|"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|(?:\\?["'])?(?:(?:bearer|basic)\s+)?[^\s,;"'\]\\]+)`)

// redacted replaces removed values.
const redacted = "[REDACTED]"

// Redact removes credentials from OpenTelemetry error text before it is
// logged: the userinfo, query string and fragment of any URL, the values of
// the OTEL_EXPORTER_OTLP_[TRACES_|METRICS_]HEADERS headers, and the value of
// any credential-looking name=value or "name: value" pair.
func Redact(s string) string {
	s = urlPattern.ReplaceAllStringFunc(s, redactURL)
	for _, v := range headerValues() {
		s = strings.ReplaceAll(s, v, redacted)
	}
	return credentialPairPattern.ReplaceAllString(s, "${1}${2}"+redacted)
}

func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		// Unparsable: keep the scheme only.
		scheme, _, _ := strings.Cut(raw, "://")
		return scheme + "://" + redacted
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	return u.String()
}

// minHeaderValueLen is the shortest configured header value Redact replaces:
// shorter ones (a "1" or "on") are not secrets and would garble the text.
const minHeaderValueLen = 4

// headerValues returns the values, raw and percent-decoded, of the headers in
// the OTEL_EXPORTER_OTLP_*HEADERS variables.
func headerValues() []string {
	var out []string
	for _, name := range []string{"OTEL_EXPORTER_OTLP_HEADERS", "OTEL_EXPORTER_OTLP_TRACES_HEADERS", "OTEL_EXPORTER_OTLP_METRICS_HEADERS"} {
		for _, pair := range strings.Split(os.Getenv(name), ",") {
			_, v, ok := strings.Cut(pair, "=")
			if !ok {
				continue
			}
			v = strings.TrimSpace(v)
			vals := []string{v}
			if dec, err := url.PathUnescape(v); err == nil && dec != v {
				vals = append(vals, dec)
			}
			for _, val := range vals {
				if len(val) >= minHeaderValueLen {
					out = append(out, val)
				}
			}
		}
	}
	return out
}
