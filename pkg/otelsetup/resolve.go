// Package otelsetup is the shared OpenTelemetry export foundation: it decides
// from the standard OTEL_* environment (and the legacy ENABLE_TRACING /
// TRACING_ENDPOINT) whether each signal is exported and over which protocol,
// builds hardened OTLP span and metric exporters, and builds the resource that
// identifies a node (service, version, instance, edition, plane).
//
// Core tracing, core metrics and the Enterprise agent-trace export all use it,
// so OTLP setup and its hardening live in one place. It is CE code and must
// not import the enterprise module.
//
// Enablement follows the OpenTelemetry convention (epic design D2): the
// generic OTEL_EXPORTER_OTLP_ENDPOINT turns on traces AND metrics; a
// signal-specific endpoint turns on that signal only; OTEL_TRACES_EXPORTER=none
// or OTEL_METRICS_EXPORTER=none turns one signal off; OTEL_SDK_DISABLED=true
// turns everything off.
package otelsetup

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/rs/zerolog/log"
)

// OTLP protocols a signal can use.
const (
	ProtocolGRPC         = "grpc"
	ProtocolHTTPProtobuf = "http/protobuf"
)

// EnvAllowInsecureCredentials lets credential headers from
// OTEL_EXPORTER_OTLP_[TRACES_|METRICS_]HEADERS go over a cleartext connection
// (an http:// endpoint or OTEL_EXPORTER_OTLP_INSECURE=true). Off by default; it
// is the env counterpart of an exporter entry's allow_insecure_credentials.
const EnvAllowInsecureCredentials = "TYK_OTEL_ALLOW_INSECURE_CREDENTIALS"

// signal is the infix of the signal-specific OTEL_* variables.
type signal string

const (
	signalTraces  signal = "TRACES"
	signalMetrics signal = "METRICS"
)

// LegacyTraceConfig is the pre-OTEL_* tracing configuration
// (ENABLE_TRACING, TRACING_ENDPOINT).
type LegacyTraceConfig struct {
	Enabled  bool
	Endpoint string
}

// SignalConfig is the resolved export decision for one signal.
type SignalConfig struct {
	Enabled  bool
	Protocol string // ProtocolGRPC or ProtocolHTTPProtobuf
	// Endpoint is the legacy TRACING_ENDPOINT, passed to the exporter as an
	// explicit option. Empty means the SDK reads the endpoint (and headers,
	// TLS, timeout, compression) from the OTEL_EXPORTER_OTLP_* environment.
	Endpoint string
}

// ResolveTraces decides whether spans are exported. Enabled is ENABLE_TRACING
// or an OTEL trace endpoint (generic or traces-specific), unless
// OTEL_TRACES_EXPORTER=none or OTEL_SDK_DISABLED=true. An OTEL endpoint wins
// over TRACING_ENDPOINT. Enabled with no endpoint anywhere is an error, as is
// an unsupported protocol or exporter, or credentials that would go in clear;
// on error the returned config is disabled.
func ResolveTraces(legacy LegacyTraceConfig) (SignalConfig, error) {
	otelEndpoint := signalEndpoint(signalTraces)
	if !legacy.Enabled && otelEndpoint == "" {
		return SignalConfig{}, nil
	}
	if off, err := signalOff(signalTraces); off || err != nil {
		return SignalConfig{}, err
	}

	legacyEndpoint := strings.TrimSpace(legacy.Endpoint)
	if otelEndpoint != "" {
		if legacyEndpoint != "" {
			// The endpoint is not printed: it may carry an ingest token.
			log.Info().Msg("tracing: an OTEL_EXPORTER_OTLP_[TRACES_]ENDPOINT is set, so TRACING_ENDPOINT is ignored")
		}
		legacyEndpoint = ""
	} else if legacyEndpoint == "" {
		return SignalConfig{}, fmt.Errorf("tracing is enabled but no endpoint is configured")
	}

	// TRACING_ENDPOINT keeps its pre-OTEL_* meaning exactly: always gRPC.
	// OTEL_EXPORTER_OTLP_[TRACES_]PROTOCOL applies to OTEL_* endpoints only.
	cfg := SignalConfig{Endpoint: legacyEndpoint, Protocol: ProtocolGRPC}
	if legacyEndpoint == "" {
		var err error
		if cfg.Protocol, err = signalProtocol(signalTraces); err != nil {
			return SignalConfig{}, err
		}
	} else {
		if err := CheckEndpoint("TRACING_ENDPOINT", legacyEndpoint); err != nil {
			return SignalConfig{}, err
		}
		if _, _, err := legacyGRPCEndpoint(legacyEndpoint); err != nil {
			return SignalConfig{}, err
		}
	}
	if err := checkEnvTransport(signalTraces, legacyEndpoint); err != nil {
		return SignalConfig{}, err
	}
	cfg.Enabled = true
	return cfg, nil
}

// ResolveMetrics decides whether metrics are pushed over OTLP: an OTEL metrics
// endpoint (generic or metrics-specific) is set, and neither
// OTEL_METRICS_EXPORTER=none nor OTEL_SDK_DISABLED=true. There is no legacy
// metrics endpoint. Errors are the same as ResolveTraces'; callers log them
// and run without OTLP metrics.
func ResolveMetrics() (SignalConfig, error) {
	if signalEndpoint(signalMetrics) == "" {
		return SignalConfig{}, nil
	}
	if off, err := signalOff(signalMetrics); off || err != nil {
		return SignalConfig{}, err
	}
	protocol, err := signalProtocol(signalMetrics)
	if err != nil {
		return SignalConfig{}, err
	}
	if err := checkEnvTransport(signalMetrics, ""); err != nil {
		return SignalConfig{}, err
	}
	return SignalConfig{Enabled: true, Protocol: protocol}, nil
}

func env(name string) string { return strings.TrimSpace(os.Getenv(name)) }

// signalEnv returns the signal-specific variable if set, else the generic one,
// as the SDK does.
func signalEnv(s signal, suffix string) (value, name string) {
	name = "OTEL_EXPORTER_OTLP_" + string(s) + "_" + suffix
	if v := env(name); v != "" {
		return v, name
	}
	name = "OTEL_EXPORTER_OTLP_" + suffix
	return env(name), name
}

func signalEndpoint(s signal) string {
	v, _ := signalEnv(s, "ENDPOINT")
	return v
}

// signalOff reports OTEL_SDK_DISABLED=true or OTEL_<SIGNAL>_EXPORTER=none.
// Exporters other than otlp and none are not supported.
func signalOff(s signal) (bool, error) {
	if strings.EqualFold(env("OTEL_SDK_DISABLED"), "true") {
		return true, nil
	}
	name := "OTEL_" + string(s) + "_EXPORTER"
	switch v := strings.ToLower(env(name)); v {
	case "none":
		return true, nil
	case "", "otlp":
		return false, nil
	default:
		return true, fmt.Errorf("%s=%q is not supported (otlp or none)", name, v)
	}
}

func signalProtocol(s signal) (string, error) {
	v, name := signalEnv(s, "PROTOCOL")
	switch v {
	case "", ProtocolGRPC:
		return ProtocolGRPC, nil
	case ProtocolHTTPProtobuf:
		return ProtocolHTTPProtobuf, nil
	default:
		return "", fmt.Errorf("%s=%q is not supported (grpc or http/protobuf)", name, v)
	}
}

// checkEnvTransport applies the exporter hardening to what the SDK will read
// from the environment: endpoints must not carry credentials (an exporter
// error would log them), header entries must parse (the SDK logs a malformed
// one verbatim), and credential headers must not go over cleartext unless
// EnvAllowInsecureCredentials is set. legacyEndpoint, when set, is the
// endpoint actually used.
func checkEnvTransport(s signal, legacyEndpoint string) error {
	// An http:// endpoint is cleartext whatever OTEL_EXPORTER_OTLP_INSECURE
	// says; INSECURE=true makes any endpoint cleartext.
	httpEndpoint, insecure := false, false
	// The SDK applies the generic variable, then the signal-specific one.
	for _, name := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_" + string(s) + "_ENDPOINT"} {
		v := env(name)
		if v == "" {
			continue
		}
		if err := CheckEndpoint(name, v); err != nil {
			return err
		}
		// The SDK reads these as URLs. Without a scheme ("collector:4317",
		// the TRACING_ENDPOINT habit) it fails to parse the value, logs it,
		// and silently exports to its default localhost endpoint instead.
		u, err := url.Parse(v)
		if err != nil || u.Host == "" {
			return fmt.Errorf("%s must be an http:// or https:// URL", name)
		}
		switch strings.ToLower(u.Scheme) {
		case "http":
			httpEndpoint = true
		case "https":
			httpEndpoint = false
		default:
			return fmt.Errorf("%s must be an http:// or https:// URL", name)
		}
	}
	for _, name := range []string{"OTEL_EXPORTER_OTLP_INSECURE", "OTEL_EXPORTER_OTLP_" + string(s) + "_INSECURE"} {
		if v := env(name); v != "" {
			insecure = strings.EqualFold(v, "true")
		}
	}
	if legacyEndpoint != "" {
		if _, legacyInsecure, _ := legacyGRPCEndpoint(legacyEndpoint); legacyInsecure {
			insecure = true
		}
	}
	insecure = insecure || httpEndpoint

	headersVar := ""
	for _, name := range []string{"OTEL_EXPORTER_OTLP_HEADERS", "OTEL_EXPORTER_OTLP_" + string(s) + "_HEADERS"} {
		v := env(name)
		if v == "" {
			continue
		}
		names, err := headerNames(name, v)
		if err != nil {
			return err
		}
		// A signal-specific variable replaces the generic one in the SDK.
		headersVar = ""
		for _, n := range names {
			if CredentialHeader(n) {
				headersVar = name
			}
		}
	}
	if headersVar == "" || !insecure {
		return nil
	}
	if !allowInsecureCredentials() {
		return fmt.Errorf("%s carries credentials that would be sent in clear (http:// endpoint or OTEL_EXPORTER_OTLP_INSECURE); use TLS or set %s=true",
			headersVar, EnvAllowInsecureCredentials)
	}
	// Allowed, but never silently: names only, never a value.
	log.Warn().Str("headers_variable", headersVar).Str("opt_out", EnvAllowInsecureCredentials).
		Msgf("otel %s export: credential headers are sent in clear because %s=true", strings.ToLower(string(s)), EnvAllowInsecureCredentials)
	return nil
}

func allowInsecureCredentials() bool {
	ok, _ := strconv.ParseBool(env(EnvAllowInsecureCredentials))
	return ok
}

// headerNames parses an OTEL_EXPORTER_OTLP_*_HEADERS value (key=value pairs,
// comma separated, values percent-encoded) and returns its keys. Errors never
// quote the value.
func headerNames(varName, v string) ([]string, error) {
	var names []string
	for i, pair := range strings.Split(v, ",") {
		k, val, ok := strings.Cut(pair, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, fmt.Errorf("%s entry %d is not key=value", varName, i+1)
		}
		if _, err := url.PathUnescape(val); err != nil {
			return nil, fmt.Errorf("%s entry %d (%s) has an invalid percent-encoded value", varName, i+1, k)
		}
		names = append(names, k)
	}
	return names, nil
}

// legacyGRPCEndpoint normalises TRACING_ENDPOINT to the host:port form the
// OTLP gRPC exporter expects: a bare host:port dials without TLS, a URL takes
// its transport security from the scheme.
func legacyGRPCEndpoint(raw string) (endpoint string, insecure bool, err error) {
	if !strings.Contains(raw, "://") {
		return raw, true, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false, fmt.Errorf("TRACING_ENDPOINT is not a valid URL")
	}
	if u.Host == "" {
		return "", false, fmt.Errorf("TRACING_ENDPOINT has no host")
	}
	return u.Host, u.Scheme != "https", nil
}
