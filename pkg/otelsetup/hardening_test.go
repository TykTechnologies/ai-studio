package otelsetup

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// Ported from the Enterprise otelexport package (jyx.109, jyx.91, jyx.129):
// credentials never go in clear unless explicitly allowed, and never sit in
// an endpoint URL; errors do not quote the secret. The vendor-preset and
// metrics_endpoint cases stay with the Enterprise exporters file.
func TestExporterCredentialTransport(t *testing.T) {
	refuse := map[string]ExporterConfig{
		"auth headers over http":  {Protocol: ProtocolHTTPProtobuf, Endpoint: "http://lf", AuthHeaders: map[string]string{"Authorization": "Basic hunter2"}},
		"auth headers insecure":   {Endpoint: "c:4317", TLS: TLSConfig{Insecure: true}, AuthHeaders: map[string]string{"dd-api-key": "hunter2"}},
		"userinfo in endpoint":    {Protocol: ProtocolHTTPProtobuf, Endpoint: "https://u:hunter2@c:4318"},
		"userinfo grpc endpoint":  {Endpoint: "u:hunter2@c:4317"},
		"query api_key":           {Protocol: ProtocolHTTPProtobuf, Endpoint: "https://c:4318/v1/traces?api_key=hunter2"},
		"query token":             {Protocol: ProtocolHTTPProtobuf, Endpoint: "https://m/v1/metrics?token=hunter2"},
		"query key":               {Protocol: ProtocolHTTPProtobuf, Endpoint: "https://m/v1/metrics?KEY=hunter2"},
		"query on host:port":      {Endpoint: "c:4317?api_key=hunter2"},
		"path on host:port":       {Protocol: ProtocolHTTPProtobuf, Endpoint: "c:4318/ingest/hunter2"},
		"grpc URL over http":      {Endpoint: "http://c:4317", Headers: map[string]string{"x-api-key": "env:X"}},
		"bearer header http":      {Protocol: ProtocolHTTPProtobuf, Endpoint: "http://c:4318", Headers: map[string]string{"Authorization": "env:X"}},
		"api key header insecure": {Endpoint: "c:4317", TLS: TLSConfig{Insecure: true}, Headers: map[string]string{"x-api-key": "env:X"}},
		"honeycomb header http":   {Protocol: ProtocolHTTPProtobuf, Endpoint: "HTTP://c:4318", Headers: map[string]string{"X-Honeycomb-Team": "env:X"}},
		"bad protocol":            {Protocol: "http/json", Endpoint: "c:4317"},
		"bad compression":         {Endpoint: "c:4317", Compression: "zstd"},
		"no endpoint":             {},
	}
	for name, c := range refuse {
		t.Run(name, func(t *testing.T) {
			err := c.Validate()
			if err == nil {
				t.Fatal("accepted")
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Fatalf("the error quotes the secret: %v", err)
			}
			if _, err := NewSpanExporter(context.Background(), c); err == nil {
				t.Fatal("span exporter built for a refused entry")
			}
			if _, err := NewMetricExporter(context.Background(), c); err == nil {
				t.Fatal("metric exporter built for a refused entry")
			}
		})
	}
	allow := map[string]ExporterConfig{
		"auth headers https":       {Protocol: ProtocolHTTPProtobuf, Endpoint: "https://lf", AuthHeaders: map[string]string{"Authorization": "Basic x"}},
		"explicitly allowed":       {Protocol: ProtocolHTTPProtobuf, Endpoint: "http://lf", AllowInsecureCredentials: true, AuthHeaders: map[string]string{"Authorization": "Basic x"}},
		"insecure without secrets": {Endpoint: "c:4317", TLS: TLSConfig{Insecure: true}},
		"plain header over http":   {Protocol: ProtocolHTTPProtobuf, Endpoint: "http://c:4318", Headers: map[string]string{"x-scope-orgid": "tenant-1"}},
		"header allowed":           {Protocol: ProtocolHTTPProtobuf, Endpoint: "http://c:4318", AllowInsecureCredentials: true, Headers: map[string]string{"Authorization": "env:X"}},
	}
	for name, c := range allow {
		t.Run(name, func(t *testing.T) {
			if err := c.Validate(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestValidateDefaults(t *testing.T) {
	c := ExporterConfig{Endpoint: "c:4317"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.Protocol != ProtocolGRPC || c.Compression != "gzip" || c.Timeout != 10*time.Second || c.Retry.MaxElapsed != time.Minute {
		t.Fatalf("defaults not applied: %+v", c)
	}
}

func TestResolveSecret(t *testing.T) {
	t.Setenv("OTELSETUP_EMPTY", "")
	t.Setenv("OTELSETUP_SET", "v1")
	file := filepath.Join(t.TempDir(), "s")
	if err := os.WriteFile(file, []byte("sk-1\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{"env:OTELSETUP_SET": "v1", "env:OTELSETUP_EMPTY": "", "file:" + file: "sk-1", "literal": "literal"} {
		if got, err := ResolveSecret(in); err != nil || got != want {
			t.Errorf("ResolveSecret(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := ResolveSecret("env:OTELSETUP_UNSET_VARIABLE"); err == nil || !strings.Contains(err.Error(), "OTELSETUP_UNSET_VARIABLE") {
		t.Errorf("unset variable: %v", err)
	}
	if _, err := ResolveSecret("file:" + filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("missing file accepted")
	}
}

// lsj.23: an http:// OTLP/HTTP endpoint (an in-cluster collector on :4318)
// exports without tls.insecure; with TLS files set it is still refused,
// since they cannot apply to a cleartext URL.
func TestPlainHTTPEndpointNeedsNoTLSInsecure(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer srv.Close()
	c := ExporterConfig{Protocol: ProtocolHTTPProtobuf, Compression: "none", Timeout: 5 * time.Second, Endpoint: srv.URL + "/v1/traces"}

	exp, err := NewSpanExporter(context.Background(), c)
	if err != nil {
		t.Fatalf("span exporter for an http:// endpoint: %v", err)
	}
	if err := exp.ExportSpans(context.Background(), tracetest.SpanStubs{{Name: "turn"}}.Snapshots()); err != nil {
		t.Fatalf("export: %v", err)
	}
	_ = exp.Shutdown(context.Background())
	if posts.Load() != 1 {
		t.Fatalf("collector got %d POSTs, want 1", posts.Load())
	}
	mc := c
	mc.Endpoint = srv.URL + "/v1/metrics"
	mexp, err := NewMetricExporter(context.Background(), mc)
	if err != nil {
		t.Fatalf("metric exporter for an http:// endpoint: %v", err)
	}
	_ = mexp.Shutdown(context.Background())

	tlsSrv := httptest.NewTLSServer(http.NotFoundHandler())
	defer tlsSrv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	c.TLS.CAFile, mc.TLS.CAFile = ca, ca
	if _, err := NewSpanExporter(context.Background(), c); err == nil {
		t.Error("tls.ca_file with an http:// endpoint was accepted")
	}
	if _, err := NewMetricExporter(context.Background(), mc); err == nil {
		t.Error("tls.ca_file with an http:// endpoint was accepted (metrics)")
	}
}

// Configured file paths may not climb out with "..", once cleaned (defence in
// depth: they are operator configuration). Absolute and plain relative paths
// work; the error names the field, never the path.
func TestConfiguredPathsRefuseDotDot(t *testing.T) {
	cases := []struct {
		path    string
		refused bool
	}{
		{"/var/run/secrets/otel/token", false},
		{"/var/run/secrets/../otel/token", false}, // cleans to /var/run/otel/token
		{"secrets/token", false},
		{"./token", false},
		{"..hidden/token", false},
		{"../hunter2", true},
		{"secrets/../../hunter2", true},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			_, err := ResolveSecret("file:" + tc.path)
			refused := err != nil && strings.Contains(err.Error(), "'..'")
			if refused != tc.refused {
				t.Fatalf("ResolveSecret(file:%s) err = %v, want refused %v", tc.path, err, tc.refused)
			}
			for _, field := range []string{"tls.ca_file", "tls.cert_file", "tls.key_file"} {
				c := ExporterConfig{Endpoint: "c:4317"}
				switch field {
				case "tls.ca_file":
					c.TLS.CAFile = tc.path
				case "tls.cert_file":
					c.TLS.CertFile = tc.path
				default:
					c.TLS.KeyFile = tc.path
				}
				_, err := c.tlsConfig()
				refused := err != nil && strings.Contains(err.Error(), field+" must not contain")
				if refused != tc.refused {
					t.Errorf("%s=%s: err = %v, want refused %v", field, tc.path, err, tc.refused)
				}
				if err != nil && strings.Contains(err.Error(), "hunter2") {
					t.Errorf("%s: the error quotes the path: %v", field, err)
				}
			}
		})
	}
}

// A credential header (AuthHeaders) replaces a configured header of the same
// name in any case, so only one value is sent.
func TestAuthHeadersReplaceHeadersCaseInsensitively(t *testing.T) {
	c := ExporterConfig{
		Endpoint:    "c:4317",
		Headers:     map[string]string{"authorization": "Bearer configured", "x-scope-orgid": "t1"},
		AuthHeaders: map[string]string{"Authorization": "Basic preset"},
	}
	h, err := c.headers()
	if err != nil {
		t.Fatal(err)
	}
	if len(h) != 2 || h["Authorization"] != "Basic preset" || h["x-scope-orgid"] != "t1" {
		t.Fatalf("headers = %v", h)
	}
}
