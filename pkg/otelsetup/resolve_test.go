package otelsetup

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// clearOTELEnv blanks every OTEL_* variable (and the opt-out) for the test,
// so the runner's environment cannot leak in. Empty counts as unset for the
// resolver and the SDK alike.
func clearOTELEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "OTEL_") {
			t.Setenv(name, "")
		}
	}
	t.Setenv(EnvAllowInsecureCredentials, "")
}

func setEnv(t *testing.T, vars map[string]string) {
	t.Helper()
	clearOTELEnv(t)
	for k, v := range vars {
		t.Setenv(k, v)
	}
}

// The D2 enablement matrix and the trace endpoint precedence.
func TestResolveEnablement(t *testing.T) {
	const (
		generic = "https://collector:4317"
		traces  = "https://traces:4317"
		metrics = "https://metrics:4317"
	)
	cases := []struct {
		name        string
		env         map[string]string
		legacy      LegacyTraceConfig
		wantTraces  bool
		wantLegacy  string // SignalConfig.Endpoint for traces
		wantMetrics bool
		wantErr     bool // traces
	}{
		{name: "nothing set"},
		{name: "generic endpoint turns both on",
			env:        map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": generic},
			wantTraces: true, wantMetrics: true},
		{name: "traces endpoint only",
			env:        map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": traces},
			wantTraces: true},
		{name: "metrics endpoint only",
			env:         map[string]string{"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT": metrics},
			wantMetrics: true},
		{name: "traces exporter none",
			env:         map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": generic, "OTEL_TRACES_EXPORTER": "none"},
			legacy:      LegacyTraceConfig{Enabled: true, Endpoint: "c:4317"},
			wantMetrics: true},
		{name: "metrics exporter none",
			env:        map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": generic, "OTEL_METRICS_EXPORTER": "none"},
			wantTraces: true},
		{name: "exporter otlp is accepted",
			env:        map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": generic, "OTEL_TRACES_EXPORTER": "otlp", "OTEL_METRICS_EXPORTER": "OTLP"},
			wantTraces: true, wantMetrics: true},
		{name: "sdk disabled",
			env:    map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": generic, "OTEL_SDK_DISABLED": "TRUE"},
			legacy: LegacyTraceConfig{Enabled: true, Endpoint: "c:4317"}},
		{name: "sdk disabled false is ignored",
			env:        map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": generic, "OTEL_SDK_DISABLED": "false"},
			wantTraces: true, wantMetrics: true},
		{name: "legacy only",
			legacy:     LegacyTraceConfig{Enabled: true, Endpoint: "c:4317"},
			wantTraces: true, wantLegacy: "c:4317"},
		{name: "legacy endpoint without ENABLE_TRACING stays off",
			legacy: LegacyTraceConfig{Endpoint: "c:4317"}},
		{name: "OTEL endpoint wins over TRACING_ENDPOINT",
			env:        map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": traces},
			legacy:     LegacyTraceConfig{Enabled: true, Endpoint: "c:4317"},
			wantTraces: true},
		{name: "generic OTEL endpoint wins over TRACING_ENDPOINT",
			env:        map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": generic},
			legacy:     LegacyTraceConfig{Enabled: true, Endpoint: "c:4317"},
			wantTraces: true, wantMetrics: true},
		{name: "ENABLE_TRACING with no endpoint anywhere",
			legacy:  LegacyTraceConfig{Enabled: true},
			wantErr: true},
		{name: "metrics endpoint does not satisfy ENABLE_TRACING",
			env:         map[string]string{"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT": metrics},
			legacy:      LegacyTraceConfig{Enabled: true},
			wantMetrics: true, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setEnv(t, tc.env)
			tr, err := ResolveTraces(tc.legacy)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ResolveTraces error = %v, want error %v", err, tc.wantErr)
			}
			if tr.Enabled != tc.wantTraces || tr.Endpoint != tc.wantLegacy {
				t.Errorf("traces = %+v, want enabled %v endpoint %q", tr, tc.wantTraces, tc.wantLegacy)
			}
			if tr.Enabled && tr.Protocol != ProtocolGRPC {
				t.Errorf("traces protocol = %q, want grpc by default", tr.Protocol)
			}
			m, err := ResolveMetrics()
			if err != nil {
				t.Fatalf("ResolveMetrics: %v", err)
			}
			if m.Enabled != tc.wantMetrics || m.Endpoint != "" {
				t.Errorf("metrics = %+v, want enabled %v", m, tc.wantMetrics)
			}
		})
	}
}

func TestResolveProtocol(t *testing.T) {
	cases := []struct {
		name            string
		env             map[string]string
		traces, metrics string // "" = error
	}{
		{"default grpc", nil, ProtocolGRPC, ProtocolGRPC},
		{"generic http", map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf"}, ProtocolHTTPProtobuf, ProtocolHTTPProtobuf},
		{"signal-specific wins", map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf", "OTEL_EXPORTER_OTLP_METRICS_PROTOCOL": "grpc"}, ProtocolHTTPProtobuf, ProtocolGRPC},
		{"http/json unsupported", map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "http/json"}, "", ""},
		{"traces only unsupported", map[string]string{"OTEL_EXPORTER_OTLP_TRACES_PROTOCOL": "http/json"}, "", ProtocolGRPC},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "https://c:4317"}
			for k, v := range tc.env {
				env[k] = v
			}
			setEnv(t, env)
			tr, err := ResolveTraces(LegacyTraceConfig{})
			check(t, "traces", tr, err, tc.traces)
			m, err := ResolveMetrics()
			check(t, "metrics", m, err, tc.metrics)
		})
	}
}

func check(t *testing.T, sig string, c SignalConfig, err error, want string) {
	t.Helper()
	if want == "" {
		if err == nil || c.Enabled {
			t.Errorf("%s: got %+v, %v; want a disabled config and an error", sig, c, err)
		} else if !strings.Contains(err.Error(), "http/json") {
			t.Errorf("%s: error %q does not name the bad value", sig, err)
		}
		return
	}
	if err != nil || !c.Enabled || c.Protocol != want {
		t.Errorf("%s: got %+v, %v; want protocol %s", sig, c, err, want)
	}
}

func TestResolveUnsupportedExporter(t *testing.T) {
	setEnv(t, map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "https://c:4317", "OTEL_TRACES_EXPORTER": "zipkin", "OTEL_METRICS_EXPORTER": "prometheus"})
	if c, err := ResolveTraces(LegacyTraceConfig{}); err == nil || c.Enabled {
		t.Errorf("traces: %+v, %v", c, err)
	}
	if c, err := ResolveMetrics(); err == nil || c.Enabled {
		t.Errorf("metrics: %+v, %v", c, err)
	}
}

// The exporter hardening applies to what the SDK reads from the environment
// too: no credentials in endpoint URLs, no credential headers in clear, and
// no secret in any error.
func TestResolveEnvTransportHardening(t *testing.T) {
	cases := []struct {
		name            string
		env             map[string]string
		legacy          LegacyTraceConfig
		tracesOK, metOK bool
	}{
		{name: "credential header over http",
			env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318", "OTEL_EXPORTER_OTLP_HEADERS": "Authorization=Bearer%20hunter2"}},
		{name: "api key header over http, signal endpoint",
			env:   map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "http://c:4318/v1/traces", "OTEL_EXPORTER_OTLP_TRACES_HEADERS": "x-api-key=hunter2"},
			metOK: true},
		{name: "http:// endpoint stays cleartext with INSECURE=false",
			env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318", "OTEL_EXPORTER_OTLP_INSECURE": "false", "OTEL_EXPORTER_OTLP_TRACES_INSECURE": "false", "OTEL_EXPORTER_OTLP_HEADERS": "authorization=hunter2"}},
		{name: "credential header with INSECURE",
			env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "https://c:4317", "OTEL_EXPORTER_OTLP_INSECURE": "true", "OTEL_EXPORTER_OTLP_HEADERS": "x-honeycomb-team=hunter2"}},
		{name: "signal INSECURE=false overrides generic",
			env:      map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "https://c:4317", "OTEL_EXPORTER_OTLP_INSECURE": "true", "OTEL_EXPORTER_OTLP_TRACES_INSECURE": "false", "OTEL_EXPORTER_OTLP_HEADERS": "authorization=hunter2"},
			tracesOK: true},
		{name: "signal https endpoint overrides generic http",
			env:   map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318", "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT": "https://m/v1/metrics", "OTEL_EXPORTER_OTLP_HEADERS": "authorization=hunter2"},
			metOK: true},
		{name: "signal headers replace generic credential headers",
			env:   map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318", "OTEL_EXPORTER_OTLP_HEADERS": "authorization=hunter2", "OTEL_EXPORTER_OTLP_METRICS_HEADERS": "x-scope-orgid=t1"},
			metOK: true},
		{name: "credential header over https",
			env:      map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "https://c:4318", "OTEL_EXPORTER_OTLP_HEADERS": "Authorization=Bearer%20hunter2"},
			tracesOK: true, metOK: true},
		{name: "plain header over http",
			env:      map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318", "OTEL_EXPORTER_OTLP_HEADERS": "x-scope-orgid=tenant-1"},
			tracesOK: true, metOK: true},
		{name: "explicitly allowed",
			env:      map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318", "OTEL_EXPORTER_OTLP_HEADERS": "authorization=hunter2", EnvAllowInsecureCredentials: "true"},
			tracesOK: true, metOK: true},
		{name: "userinfo in endpoint",
			env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "https://u:hunter2@c:4318"}},
		{name: "token in endpoint query",
			env:   map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "https://c:4318/v1/traces?api_key=hunter2"},
			metOK: true},
		{name: "malformed header entry",
			env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "https://c:4318", "OTEL_EXPORTER_OTLP_HEADERS": "hunter2"}},
		{name: "bad percent-encoding",
			env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "https://c:4318", "OTEL_EXPORTER_OTLP_HEADERS": "authorization=hunter2%zz"}},
		{name: "legacy bare endpoint with credential header",
			env:    map[string]string{"OTEL_EXPORTER_OTLP_HEADERS": "authorization=hunter2"},
			legacy: LegacyTraceConfig{Enabled: true, Endpoint: "c:4317"}, metOK: true},
		{name: "legacy https endpoint with credential header",
			env:    map[string]string{"OTEL_EXPORTER_OTLP_HEADERS": "authorization=hunter2"},
			legacy: LegacyTraceConfig{Enabled: true, Endpoint: "https://c:4317"}, tracesOK: true, metOK: true},
		{name: "legacy endpoint with userinfo",
			legacy: LegacyTraceConfig{Enabled: true, Endpoint: "https://u:hunter2@c:4317"}, metOK: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setEnv(t, tc.env)
			tr, err := ResolveTraces(tc.legacy)
			assertResolved(t, "traces", tr, err, tc.tracesOK)
			m, err := ResolveMetrics()
			wantMetrics := tc.metOK && (tc.env["OTEL_EXPORTER_OTLP_ENDPOINT"] != "" || tc.env["OTEL_EXPORTER_OTLP_METRICS_ENDPOINT"] != "")
			if tc.metOK && !wantMetrics {
				// Nothing turns metrics on; only "no error" is asserted.
				if err != nil {
					t.Errorf("metrics: unexpected error %v", err)
				}
				return
			}
			assertResolved(t, "metrics", m, err, tc.metOK)
		})
	}
}

func assertResolved(t *testing.T, sig string, c SignalConfig, err error, ok bool) {
	t.Helper()
	if ok {
		if err != nil || !c.Enabled {
			t.Errorf("%s: got %+v, %v; want enabled", sig, c, err)
		}
		return
	}
	if err == nil || c.Enabled {
		t.Fatalf("%s: got %+v, %v; want refused", sig, c, err)
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("%s: the error quotes the secret: %v", sig, err)
	}
}

// The opt-out lets credential headers go in clear, but never silently: one
// warning per signal names the headers variable and the opt-out, and no value.
func TestAllowInsecureCredentialsWarns(t *testing.T) {
	setEnv(t, map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318",
		"OTEL_EXPORTER_OTLP_HEADERS":  "authorization=Bearer%20hunter2",
		EnvAllowInsecureCredentials:   "true",
	})
	var buf bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = prev })

	if c, err := ResolveTraces(LegacyTraceConfig{}); err != nil || !c.Enabled {
		t.Fatalf("traces: %+v, %v", c, err)
	}
	if c, err := ResolveMetrics(); err != nil || !c.Enabled {
		t.Fatalf("metrics: %+v, %v", c, err)
	}
	out := buf.String()
	if strings.Contains(out, "hunter2") {
		t.Fatalf("the warning quotes the secret: %s", out)
	}
	for _, want := range []string{`"level":"warn"`, "OTEL_EXPORTER_OTLP_HEADERS", EnvAllowInsecureCredentials, "otel traces export", "otel metrics export"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q: %s", want, out)
		}
	}

	// Over TLS nothing is allowed by the opt-out, so nothing is logged.
	buf.Reset()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "https://c:4318")
	if _, err := ResolveTraces(LegacyTraceConfig{}); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Errorf("logged over TLS: %s", buf.String())
	}
}

// An OTEL_* endpoint without an http(s):// scheme fails closed: the SDK would
// log a parse error and export to localhost:4317 instead. The error names the
// variable, not the value; traces return it, metrics stay off.
func TestResolveEndpointNeedsScheme(t *testing.T) {
	for _, name := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT"} {
		for _, v := range []string{"10.0.0.7:4317", "collector:4317", "grpc://collector:4317", "http://"} {
			t.Run(name+"="+v, func(t *testing.T) {
				setEnv(t, map[string]string{name: v})
				tr, trErr := ResolveTraces(LegacyTraceConfig{})
				m, mErr := ResolveMetrics()
				appliesTo := map[string][2]bool{ // traces, metrics
					"OTEL_EXPORTER_OTLP_ENDPOINT":         {true, true},
					"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT":  {true, false},
					"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT": {false, true},
				}[name]
				for i, r := range []struct {
					c   SignalConfig
					err error
				}{{tr, trErr}, {m, mErr}} {
					if !appliesTo[i] {
						if r.err != nil || r.c.Enabled {
							t.Errorf("signal %d: %+v, %v; want untouched", i, r.c, r.err)
						}
						continue
					}
					if r.err == nil || r.c.Enabled {
						t.Fatalf("signal %d: %+v, %v; want refused", i, r.c, r.err)
					}
					if !strings.Contains(r.err.Error(), name) || strings.Contains(r.err.Error(), "4317") {
						t.Errorf("signal %d: error %q must name %s and not quote the value", i, r.err, name)
					}
				}
			})
		}
	}
	// Mixed case schemes are URLs too.
	setEnv(t, map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "HTTPS://collector:4317"})
	if c, err := ResolveTraces(LegacyTraceConfig{}); err != nil || !c.Enabled {
		t.Errorf("HTTPS:// refused: %+v, %v", c, err)
	}
}

// TRACING_ENDPOINT keeps its pre-OTEL_* meaning on gRPC (moved from
// pkg/tracing's TestParseEndpoint).
func TestLegacyGRPCEndpoint(t *testing.T) {
	cases := []struct {
		raw          string
		wantEndpoint string
		wantInsecure bool
		wantErr      bool
	}{
		{raw: "localhost:4317", wantEndpoint: "localhost:4317", wantInsecure: true},
		{raw: "http://collector.observability:4317", wantEndpoint: "collector.observability:4317", wantInsecure: true},
		{raw: "https://collector.example.com:4317", wantEndpoint: "collector.example.com:4317", wantInsecure: false},
		{raw: "https://", wantErr: true},
	}
	for _, tc := range cases {
		endpoint, insecure, err := legacyGRPCEndpoint(tc.raw)
		if tc.wantErr {
			if err == nil {
				t.Errorf("legacyGRPCEndpoint(%q) expected an error, got %q", tc.raw, endpoint)
			}
			continue
		}
		if err != nil || endpoint != tc.wantEndpoint || insecure != tc.wantInsecure {
			t.Errorf("legacyGRPCEndpoint(%q) = %q, %v, %v; want %q, %v", tc.raw, endpoint, insecure, err, tc.wantEndpoint, tc.wantInsecure)
		}
	}
	// Surrounding spaces are trimmed before the endpoint is used.
	clearOTELEnv(t)
	c, err := ResolveTraces(LegacyTraceConfig{Enabled: true, Endpoint: "  otel-collector:4317  "})
	if err != nil || c.Endpoint != "otel-collector:4317" {
		t.Errorf("ResolveTraces trimmed endpoint = %+v, %v", c, err)
	}
	if _, err := ResolveTraces(LegacyTraceConfig{Enabled: true, Endpoint: "https://"}); err == nil {
		t.Error("TRACING_ENDPOINT without a host accepted")
	}
}
