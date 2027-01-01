package otelsetup

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials"
)

// Default OTLP/HTTP paths, used when an http/protobuf endpoint is a bare
// host:port or a URL without a path.
const (
	tracesPath  = "/v1/traces"
	metricsPath = "/v1/metrics"
)

// ExporterConfig is an explicitly configured OTLP destination: an Enterprise
// exporters-file entry (the yaml tags are that file's keys) or a host's own
// configuration. Unlike the OTEL_* path, every transport setting is passed to
// the SDK explicitly, so OTEL_EXPORTER_OTLP_* variables (headers in
// particular) never leak into it.
//
// Header values may be written as "env:NAME" or "file:/path" (resolved when
// the exporter is built) so the configuration holds no secret.
type ExporterConfig struct {
	Protocol    string            `yaml:"protocol"` // grpc (default) | http/protobuf
	Endpoint    string            `yaml:"endpoint"` // host:port, or an http(s):// URL (both protocols)
	TLS         TLSConfig         `yaml:"tls"`
	Headers     map[string]string `yaml:"headers"`
	Compression string            `yaml:"compression"` // gzip (default) | none
	Timeout     time.Duration     `yaml:"timeout"`     // default 10s
	Retry       RetryConfig       `yaml:"retry"`
	// AllowInsecureCredentials lets credentials go over a cleartext
	// connection (an http:// endpoint or tls.insecure). Off by default.
	AllowInsecureCredentials bool `yaml:"allow_insecure_credentials"`
	// AuthHeaders are credential headers the caller has already resolved
	// (e.g. a vendor preset's Authorization). They are always treated as
	// credentials and replace a header of the same name (in any case).
	AuthHeaders map[string]string `yaml:"-"`
}

// TLSConfig is an exporter's transport security.
type TLSConfig struct {
	CAFile   string `yaml:"ca_file"`
	CertFile string `yaml:"cert_file"`
	KeyFile  string `yaml:"key_file"`
	Insecure bool   `yaml:"insecure"`
}

// RetryConfig bounds retries (exponential backoff up to MaxElapsed, default
// one minute).
type RetryConfig struct {
	MaxElapsed time.Duration `yaml:"max_elapsed"`
}

// Validate applies the defaults and checks the entry: protocol, compression,
// no credentials in the endpoint URL, and no credentials over cleartext
// unless AllowInsecureCredentials. Errors never quote the endpoint or a
// header value. The builders call it too, so it is idempotent.
func (c *ExporterConfig) Validate() error {
	if c.Endpoint == "" {
		return fmt.Errorf("endpoint is required")
	}
	if err := CheckEndpoint("endpoint", c.Endpoint); err != nil {
		return err
	}
	switch c.Protocol {
	case "":
		c.Protocol = ProtocolGRPC
	case ProtocolGRPC, ProtocolHTTPProtobuf:
	default:
		return fmt.Errorf("protocol must be grpc or http/protobuf")
	}
	switch c.Compression {
	case "":
		c.Compression = "gzip"
	case "gzip", "none":
	default:
		return fmt.Errorf("compression must be gzip or none")
	}
	if c.Timeout <= 0 {
		c.Timeout = 10 * time.Second
	}
	if c.Retry.MaxElapsed <= 0 {
		c.Retry.MaxElapsed = time.Minute
	}
	if c.HasCredentials() && c.Cleartext() && !c.AllowInsecureCredentials {
		return fmt.Errorf("auth credentials would be sent in clear (http:// endpoint or tls.insecure); use TLS or set allow_insecure_credentials")
	}
	return nil
}

// HasCredentials reports whether the entry sends a credential header.
func (c ExporterConfig) HasCredentials() bool {
	if len(c.AuthHeaders) > 0 {
		return true
	}
	for name := range c.Headers {
		if CredentialHeader(name) {
			return true
		}
	}
	return false
}

// Cleartext reports whether the entry's endpoint is unencrypted.
func (c ExporterConfig) Cleartext() bool {
	return c.TLS.Insecure || strings.HasPrefix(strings.ToLower(c.Endpoint), "http://")
}

// plainHTTP reports whether the endpoint is an http:// URL with no TLS files
// configured: it is cleartext already, so no TLS client configuration goes
// with it (the OTLP/HTTP client refuses one for an http:// URL). With TLS
// files set the configuration is still passed, and refused, since they
// cannot apply.
func (c ExporterConfig) plainHTTP() bool {
	return strings.HasPrefix(strings.ToLower(c.Endpoint), "http://") &&
		c.TLS.CAFile == "" && c.TLS.CertFile == "" && c.TLS.KeyFile == ""
}

// CheckEndpoint rejects an unparsable URL or one carrying credentials
// (user:pass@, or a token in the query string). field names the setting in
// the error, which never quotes the value, so a secret in it is not logged.
func CheckEndpoint(field, v string) error {
	if !strings.Contains(v, "://") {
		if strings.Contains(v, "@") {
			return fmt.Errorf("%s must not carry credentials; use auth or headers", field)
		}
		// A host:port has no query, which could carry a token past the
		// checks below.
		if strings.ContainsAny(v, "?#/") {
			return fmt.Errorf("%s without a scheme must be host:port; use an http(s):// URL for a path or query", field)
		}
		return nil
	}
	u, err := url.Parse(v)
	if err != nil {
		return fmt.Errorf("%s is not a valid URL", field)
	}
	if u.User != nil {
		return fmt.Errorf("%s must not carry credentials (user:pass@); use auth or headers", field)
	}
	// A token in the query string would reach the logs with any exporter
	// error that prints the URL.
	for key := range u.Query() {
		if CredentialHeader(key) || strings.EqualFold(key, "key") || strings.EqualFold(key, "auth") {
			return fmt.Errorf("%s must not carry credentials in its query string; use auth or headers", field)
		}
	}
	return nil
}

// CredentialHeader reports whether a header name looks like it carries a
// credential (Authorization, x-api-key, x-honeycomb-team, a token...).
func CredentialHeader(name string) bool {
	n := strings.ToLower(name)
	switch n {
	case "authorization", "proxy-authorization", "cookie", "x-honeycomb-team", "dd-api-key":
		return true
	}
	for _, part := range []string{"api-key", "api_key", "apikey", "token", "secret", "password"} {
		if strings.Contains(n, part) {
			return true
		}
	}
	return false
}

// ResolveSecret reads an "env:NAME" or "file:/path" reference; other values
// are literal. An unset variable is an error; a file's trailing newline is
// trimmed. Errors name the variable or file, never the value.
func ResolveSecret(v string) (string, error) {
	switch {
	case strings.HasPrefix(v, "env:"):
		name := strings.TrimPrefix(v, "env:")
		val, ok := os.LookupEnv(name)
		if !ok {
			return "", fmt.Errorf("environment variable %s is not set", name)
		}
		return val, nil
	case strings.HasPrefix(v, "file:"):
		path := strings.TrimPrefix(v, "file:")
		if err := checkPath("file: reference", path); err != nil {
			return "", err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		return strings.TrimRight(string(b), "\r\n"), nil
	}
	return v, nil
}

// headers are the configured headers with secrets resolved, plus AuthHeaders.
// The map is never nil: passing it replaces any OTEL_EXPORTER_OTLP_HEADERS.
func (c ExporterConfig) headers() (map[string]string, error) {
	out := map[string]string{}
	for k, v := range c.Headers {
		r, err := ResolveSecret(v)
		if err != nil {
			return nil, fmt.Errorf("header %s: %w", k, err)
		}
		out[k] = r
	}
	for k, v := range c.AuthHeaders {
		// A credential header replaces a configured one of the same name in
		// any case: HTTP header names are case-insensitive.
		for h := range out {
			if strings.EqualFold(h, k) {
				delete(out, h)
			}
		}
		out[k] = v
	}
	return out, nil
}

// checkPath refuses a configured file path that still climbs out of its
// directory ("..") once cleaned. The paths are operator configuration, so
// this is defence in depth; absolute paths (/var/run/secrets/...) and plain
// relative ones are fine. The error names the field, never the path.
func checkPath(field, path string) error {
	for _, elem := range strings.Split(filepath.ToSlash(filepath.Clean(path)), "/") {
		if elem == ".." {
			return fmt.Errorf("%s must not contain a '..' path element", field)
		}
	}
	return nil
}

func (c ExporterConfig) tlsConfig() (*tls.Config, error) {
	for field, path := range map[string]string{"tls.ca_file": c.TLS.CAFile, "tls.cert_file": c.TLS.CertFile, "tls.key_file": c.TLS.KeyFile} {
		if err := checkPath(field, path); err != nil {
			return nil, err
		}
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if c.TLS.CAFile != "" {
		pem, err := os.ReadFile(c.TLS.CAFile)
		if err != nil {
			return nil, fmt.Errorf("tls.ca_file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("tls.ca_file holds no certificate")
		}
		cfg.RootCAs = pool
	}
	if c.TLS.CertFile != "" || c.TLS.KeyFile != "" {
		cert, err := tls.LoadX509KeyPair(c.TLS.CertFile, c.TLS.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("tls client certificate: %w", err)
		}
		cfg.Certificates = []tls.Certificate{cert}
	}
	return cfg, nil
}

// prepared is a validated entry with its secrets and TLS files loaded.
type prepared struct {
	ExporterConfig
	headers map[string]string
	tls     *tls.Config
}

func prepare(c ExporterConfig) (prepared, error) {
	if err := c.Validate(); err != nil {
		return prepared{}, err
	}
	headers, err := c.headers()
	if err != nil {
		return prepared{}, err
	}
	tlsCfg, err := c.tlsConfig()
	if err != nil {
		return prepared{}, err
	}
	return prepared{ExporterConfig: c, headers: headers, tls: tlsCfg}, nil
}

// httpEndpoint is the URL an OTLP/HTTP exporter posts to. A URL with a path
// other than "/" is taken exactly as given (a signal-specific endpoint, as
// for OTEL_EXPORTER_OTLP_TRACES_ENDPOINT); a URL without one gets the
// signal's default path; a host:port becomes https://host:port/<default
// path> (or http:// with tls.insecure). It is always passed as a URL so the
// scheme, and with it TLS, is explicit and OTEL_EXPORTER_OTLP_INSECURE cannot
// turn it off.
func (p prepared) httpEndpoint(defaultPath string) string {
	if strings.Contains(p.Endpoint, "://") {
		u, err := url.Parse(p.Endpoint)
		if err != nil || (u.Path != "" && u.Path != "/") {
			return p.Endpoint // Validate has already parsed it
		}
		u.Path, u.RawPath = defaultPath, ""
		return u.String()
	}
	scheme := "https://"
	if p.TLS.Insecure {
		scheme = "http://"
	}
	return scheme + p.Endpoint + defaultPath
}

// grpcEndpointTrace and grpcEndpointMetric take a host:port as is and a
// URL by its host, with the scheme setting transport security (http://
// cleartext, https:// TLS), as OTEL_EXPORTER_OTLP_ENDPOINT does.
func (p prepared) grpcEndpointTrace() otlptracegrpc.Option {
	if strings.Contains(p.Endpoint, "://") {
		return otlptracegrpc.WithEndpointURL(p.Endpoint)
	}
	return otlptracegrpc.WithEndpoint(p.Endpoint)
}

func (p prepared) grpcEndpointMetric() otlpmetricgrpc.Option {
	if strings.Contains(p.Endpoint, "://") {
		return otlpmetricgrpc.WithEndpointURL(p.Endpoint)
	}
	return otlpmetricgrpc.WithEndpoint(p.Endpoint)
}

func (p prepared) retry() (initial, max, elapsed time.Duration) {
	return time.Second, 30 * time.Second, p.Retry.MaxElapsed
}

// grpcReconnectWait is the longest wait between two attempts to connect to a
// collector that is down. gRPC's own is 2 minutes, and until the next attempt
// every export fails with the old error, also when the collector is back.
var grpcReconnectWait = 5 * time.Second // a variable for the tests

func grpcReconnect() grpc.DialOption {
	b := backoff.DefaultConfig
	b.MaxDelay = grpcReconnectWait
	// gRPC's default for MinConnectTimeout, which is 0 when not set here.
	return grpc.WithConnectParams(grpc.ConnectParams{Backoff: b, MinConnectTimeout: 20 * time.Second})
}

// NewSpanExporter builds an OTLP span exporter for c.
func NewSpanExporter(ctx context.Context, c ExporterConfig) (sdktrace.SpanExporter, error) {
	p, err := prepare(c)
	if err != nil {
		return nil, err
	}
	initial, maxInterval, elapsed := p.retry()
	if p.Protocol == ProtocolGRPC {
		opts := []otlptracegrpc.Option{
			p.grpcEndpointTrace(),
			otlptracegrpc.WithHeaders(p.headers),
			otlptracegrpc.WithTimeout(p.Timeout),
			otlptracegrpc.WithDialOption(grpcReconnect()),
			otlptracegrpc.WithRetry(otlptracegrpc.RetryConfig{
				Enabled: true, InitialInterval: initial, MaxInterval: maxInterval, MaxElapsedTime: elapsed,
			}),
		}
		switch {
		case p.TLS.Insecure:
			opts = append(opts, otlptracegrpc.WithInsecure())
		case p.plainHTTP():
			// WithEndpointURL already made an http:// URL cleartext.
		default:
			opts = append(opts, otlptracegrpc.WithTLSCredentials(credentials.NewTLS(p.tls)))
		}
		if p.Compression == "gzip" {
			opts = append(opts, otlptracegrpc.WithCompressor("gzip"))
		}
		return otlptracegrpc.New(ctx, opts...)
	}
	opts := []otlptracehttp.Option{
		otlptracehttp.WithEndpointURL(p.httpEndpoint(tracesPath)),
		otlptracehttp.WithHeaders(p.headers),
		otlptracehttp.WithTimeout(p.Timeout),
		otlptracehttp.WithRetry(otlptracehttp.RetryConfig{
			Enabled: true, InitialInterval: initial, MaxInterval: maxInterval, MaxElapsedTime: elapsed,
		}),
	}
	switch {
	case p.TLS.Insecure:
		opts = append(opts, otlptracehttp.WithInsecure())
	case p.plainHTTP():
		// WithEndpointURL already made an http:// URL cleartext.
	default:
		opts = append(opts, otlptracehttp.WithTLSClientConfig(p.tls))
	}
	if p.Compression == "gzip" {
		opts = append(opts, otlptracehttp.WithCompression(otlptracehttp.GzipCompression))
	} else {
		opts = append(opts, otlptracehttp.WithCompression(otlptracehttp.NoCompression))
	}
	return otlptracehttp.New(ctx, opts...)
}

// NewMetricExporter builds an OTLP metric exporter for c. c.Endpoint is the
// metrics endpoint.
func NewMetricExporter(ctx context.Context, c ExporterConfig) (sdkmetric.Exporter, error) {
	p, err := prepare(c)
	if err != nil {
		return nil, err
	}
	initial, maxInterval, elapsed := p.retry()
	if p.Protocol == ProtocolGRPC {
		opts := []otlpmetricgrpc.Option{
			p.grpcEndpointMetric(),
			otlpmetricgrpc.WithHeaders(p.headers),
			otlpmetricgrpc.WithTimeout(p.Timeout),
			otlpmetricgrpc.WithDialOption(grpcReconnect()),
			otlpmetricgrpc.WithRetry(otlpmetricgrpc.RetryConfig{
				Enabled: true, InitialInterval: initial, MaxInterval: maxInterval, MaxElapsedTime: elapsed,
			}),
		}
		switch {
		case p.TLS.Insecure:
			opts = append(opts, otlpmetricgrpc.WithInsecure())
		case p.plainHTTP():
			// WithEndpointURL already made an http:// URL cleartext.
		default:
			opts = append(opts, otlpmetricgrpc.WithTLSCredentials(credentials.NewTLS(p.tls)))
		}
		if p.Compression == "gzip" {
			opts = append(opts, otlpmetricgrpc.WithCompressor("gzip"))
		}
		return otlpmetricgrpc.New(ctx, opts...)
	}
	opts := []otlpmetrichttp.Option{
		otlpmetrichttp.WithEndpointURL(p.httpEndpoint(metricsPath)),
		otlpmetrichttp.WithHeaders(p.headers),
		otlpmetrichttp.WithTimeout(p.Timeout),
		otlpmetrichttp.WithRetry(otlpmetrichttp.RetryConfig{
			Enabled: true, InitialInterval: initial, MaxInterval: maxInterval, MaxElapsedTime: elapsed,
		}),
	}
	switch {
	case p.TLS.Insecure:
		opts = append(opts, otlpmetrichttp.WithInsecure())
	case p.plainHTTP():
		// WithEndpointURL already made an http:// URL cleartext.
	default:
		opts = append(opts, otlpmetrichttp.WithTLSClientConfig(p.tls))
	}
	if p.Compression == "gzip" {
		opts = append(opts, otlpmetrichttp.WithCompression(otlpmetrichttp.GzipCompression))
	} else {
		opts = append(opts, otlpmetrichttp.WithCompression(otlpmetrichttp.NoCompression))
	}
	return otlpmetrichttp.New(ctx, opts...)
}

// SpanExporter builds the span exporter for a resolved trace config. With no
// legacy endpoint the SDK reads everything from the OTEL_EXPORTER_OTLP_*
// environment. With TRACING_ENDPOINT the exporter is gRPC and only the
// endpoint and its transport security are passed, so it dials the same address
// as before the OTEL_* support (other OTEL_EXPORTER_OTLP_* settings, such as
// headers, still apply). All gRPC exporters have grpcReconnect.
func (s SignalConfig) SpanExporter(ctx context.Context) (sdktrace.SpanExporter, error) {
	if !s.Enabled {
		return nil, fmt.Errorf("trace export is not enabled")
	}
	if s.Endpoint != "" {
		endpoint, insecure, err := legacyGRPCEndpoint(s.Endpoint)
		if err != nil {
			return nil, err
		}
		opts := []otlptracegrpc.Option{otlptracegrpc.WithEndpoint(endpoint), otlptracegrpc.WithDialOption(grpcReconnect())}
		if insecure {
			opts = append(opts, otlptracegrpc.WithInsecure())
		}
		return otlptracegrpc.New(ctx, opts...)
	}
	if s.Protocol == ProtocolHTTPProtobuf {
		return otlptracehttp.New(ctx)
	}
	return otlptracegrpc.New(ctx, otlptracegrpc.WithDialOption(grpcReconnect()))
}

// MetricExporter builds the metric exporter for a resolved metrics config;
// the SDK reads the destination from the OTEL_EXPORTER_OTLP_* environment.
func (s SignalConfig) MetricExporter(ctx context.Context) (sdkmetric.Exporter, error) {
	if !s.Enabled {
		return nil, fmt.Errorf("metric export is not enabled")
	}
	if s.Protocol == ProtocolHTTPProtobuf {
		return otlpmetrichttp.New(ctx)
	}
	return otlpmetricgrpc.New(ctx, otlpmetricgrpc.WithDialOption(grpcReconnect()))
}
