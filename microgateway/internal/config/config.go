// internal/config/config.go
package config

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strings"
	"time"

	aiconfig "github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/clientip"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/ociplugins"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	"github.com/caarlos0/env/v9"
	"github.com/joho/godotenv"
	"github.com/rs/zerolog/log"
)

// Config holds the complete application configuration
type Config struct {
	// Server Configuration
	Server ServerConfig

	// Database Configuration
	Database DatabaseConfig

	// Cache Configuration
	Cache CacheConfig

	// Gateway Configuration
	Gateway GatewayConfig

	// Analytics Configuration
	Analytics AnalyticsConfig

	// Security Configuration
	Security SecurityConfig

	// Observability Configuration
	Observability ObservabilityConfig

	// Plugin Configuration
	Plugins PluginConfig

	// OCI Plugin Configuration
	OCIPlugins OCIPluginConfig

	// Hub-and-Spoke Configuration
	HubSpoke HubSpokeConfig

	// Control Payload Configuration (for edge-to-control plugin data)
	ControlPayload ControlPayloadConfig

	// Agent Call Tracing capture on this gateway (Enterprise build only)
	AgentTracing AgentTracingConfig
}

// AgentTracingConfig is the edge side of Agent Call Tracing: capture is
// queued here and sent to the hub on the analytics pulse (decision D3: a
// 10 s / 500-event flush, chunks of at most 4 MiB). It takes effect only in
// the Enterprise microgateway build; the hub decides everything else.
type AgentTracingConfig struct {
	Enabled bool `env:"AGENT_TRACING_ENABLED" envDefault:"false"`
	// Capture queue caps (spec §10): events and bytes held between flushes.
	QueueMaxEvents int   `env:"AGENT_TRACING_QUEUE_MAX_EVENTS" envDefault:"10000"`
	QueueMaxBytes  int64 `env:"AGENT_TRACING_QUEUE_MAX_BYTES" envDefault:"67108864"`
	// MaxStreamBufferBytes caps tool-call argument buffering per streamed response.
	MaxStreamBufferBytes int `env:"AGENT_TRACING_MAX_STREAM_BUFFER_BYTES" envDefault:"1048576"`
	// Flush cadence: whichever of the interval or the event count comes first.
	// KeepLiveSpan keeps this edge's live proxy span for captured calls
	// while the hub exports assembled spans (jyx.176): for an edge whose
	// OTel collector is not the hub's export target. With a shared
	// collector each call appears twice.
	KeepLiveSpan bool `env:"AGENT_TRACING_KEEP_LIVE_SPAN" envDefault:"false"`

	FlushInterval  time.Duration `env:"AGENT_TRACING_FLUSH_INTERVAL" envDefault:"10s"`
	FlushMaxEvents int           `env:"AGENT_TRACING_FLUSH_MAX_EVENTS" envDefault:"500"`
	// ChunkMaxBytes caps one pulse's capture events (gRPC messages are 16 MiB).
	ChunkMaxBytes int `env:"AGENT_TRACING_CHUNK_MAX_BYTES" envDefault:"4194304"`
	// BaggageAllowlist is the W3C baggage keys forwarded to LLM and tool
	// upstreams; the rest is removed. It applies in every edition, with
	// tracing on or off (decision Q11). "none" forwards no baggage.
	BaggageAllowlist []string `env:"AGENT_TRACING_BAGGAGE_ALLOWLIST" envDefault:"session.id" envSeparator:","`
	// CompatHeaders and HarnessSessionHeaders select what the edge reads
	// from a request's declared context, as on the hub: the compat header
	// families of other gateways, and the coding-harness session extractors
	// (other entries are header names read as a session id).
	CompatHeaders         []string `env:"AGENT_TRACING_COMPAT_HEADERS" envDefault:"helicone,portkey,openrouter,bifrost,agent_router,cloudflare,agentcore,mcp_session" envSeparator:","`
	HarnessSessionHeaders []string `env:"AGENT_TRACING_HARNESS_SESSION_HEADERS" envDefault:"claude_code,codex_cli,opencode" envSeparator:","`
	// Outbound propagation, as on the hub: whether LLM providers, HTTP
	// upstreams and MCP servers get the trace context (every edition), and
	// whether an OpenAI upstream gets the span id as X-Client-Request-Id.
	PropagateLLMProviders  bool `env:"AGENT_TRACING_PROPAGATE_LLM_PROVIDERS" envDefault:"true"`
	PropagateHTTPUpstreams bool `env:"AGENT_TRACING_PROPAGATE_HTTP_UPSTREAMS" envDefault:"true"`
	PropagateMCP           bool `env:"AGENT_TRACING_PROPAGATE_MCP" envDefault:"true"`
	OpenAIClientRequestID  bool `env:"AGENT_TRACING_OPENAI_CLIENT_REQUEST_ID" envDefault:"true"`
}

// agentTracingChunkLimit keeps a chunk well under the 16 MiB gRPC message cap.
const agentTracingChunkLimit = 8 << 20

// normalise replaces invalid values with the defaults and returns a warning
// for each; agent tracing settings never fail start-up.
func (a *AgentTracingConfig) normalise() []string {
	var warnings []string
	fix := func(bad bool, name string, got interface{}, set func()) {
		if bad {
			set()
			warnings = append(warnings, fmt.Sprintf("%s=%v is invalid; using the default", name, got))
		}
	}
	fix(a.QueueMaxEvents <= 0, "AGENT_TRACING_QUEUE_MAX_EVENTS", a.QueueMaxEvents, func() { a.QueueMaxEvents = 10000 })
	fix(a.QueueMaxBytes <= 0, "AGENT_TRACING_QUEUE_MAX_BYTES", a.QueueMaxBytes, func() { a.QueueMaxBytes = 64 << 20 })
	fix(a.MaxStreamBufferBytes <= 0, "AGENT_TRACING_MAX_STREAM_BUFFER_BYTES", a.MaxStreamBufferBytes, func() { a.MaxStreamBufferBytes = 1 << 20 })
	fix(a.FlushInterval <= 0, "AGENT_TRACING_FLUSH_INTERVAL", a.FlushInterval, func() { a.FlushInterval = 10 * time.Second })
	fix(a.FlushMaxEvents <= 0, "AGENT_TRACING_FLUSH_MAX_EVENTS", a.FlushMaxEvents, func() { a.FlushMaxEvents = 500 })
	fix(a.ChunkMaxBytes <= 0 || a.ChunkMaxBytes > agentTracingChunkLimit, "AGENT_TRACING_CHUNK_MAX_BYTES", a.ChunkMaxBytes,
		func() { a.ChunkMaxBytes = 4 << 20 })
	return warnings
}

// ServerConfig holds HTTP server configuration
type ServerConfig struct {
	Port            int           `env:"PORT" envDefault:"8080"`
	Host            string        `env:"HOST" envDefault:"0.0.0.0"`
	TLSEnabled      bool          `env:"TLS_ENABLED" envDefault:"false"`
	TLSCertPath     string        `env:"TLS_CERT_PATH"`
	TLSKeyPath      string        `env:"TLS_KEY_PATH"`
	// SPIFFEX509Enabled has the TLS listener ask for a client certificate and
	// accept a workload's X.509-SVID on endpoints with token authentication on
	// (Enterprise, TAS-84 znqr.65). Clients without one are served as before.
	SPIFFEX509Enabled bool `env:"SPIFFE_X509_ENABLED" envDefault:"false"`
	// SPIFFEX509Header names the request header in which a load balancer that
	// ends the clients' mTLS connections passes the client certificate
	// (Enterprise, TAS-84 znqr.65); empty: none is read. It works with or
	// without the gateway's own TLS listener, and is read only from the peers
	// in SPIFFEX509TrustedProxies (addresses and CIDR ranges), which must set
	// or remove it on every request.
	SPIFFEX509Header         string   `env:"SPIFFE_X509_HEADER"`
	SPIFFEX509HeaderFormat   string   `env:"SPIFFE_X509_HEADER_FORMAT" envDefault:"pem"` // pem (URL-encoded) or rfc9440
	SPIFFEX509TrustedProxies []string `env:"SPIFFE_X509_TRUSTED_PROXIES" envSeparator:","`

	// TrustedProxies lists the proxies in front of the gateway that are
	// believed about the client's address, which plugins get (clientip.Parse).
	TrustedProxies string `env:"TRUSTED_PROXIES"`

	ReadTimeout     time.Duration `env:"READ_TIMEOUT" envDefault:"300s"`
	WriteTimeout    time.Duration `env:"WRITE_TIMEOUT" envDefault:"300s"`
	IdleTimeout     time.Duration `env:"IDLE_TIMEOUT" envDefault:"120s"`
	ShutdownTimeout time.Duration `env:"SHUTDOWN_TIMEOUT" envDefault:"30s"`
}

// DatabaseConfig holds database configuration
type DatabaseConfig struct {
	Type            string        `env:"DATABASE_TYPE" envDefault:"sqlite"` // sqlite or postgres
	DSN             string        `env:"DATABASE_DSN" envDefault:"file:./data/microgateway.db?mode=rwc"`
	MaxOpenConns    int           `env:"DB_MAX_OPEN_CONNS" envDefault:"25"`
	MaxIdleConns    int           `env:"DB_MAX_IDLE_CONNS" envDefault:"25"`
	ConnMaxLifetime time.Duration `env:"DB_CONN_MAX_LIFETIME" envDefault:"5m"`
	AutoMigrate     bool          `env:"DB_AUTO_MIGRATE" envDefault:"true"`
	LogLevel        string        `env:"DB_LOG_LEVEL" envDefault:"warn"`
}

// CacheConfig holds caching configuration
type CacheConfig struct {
	Enabled         bool          `env:"CACHE_ENABLED" envDefault:"true"`
	MaxSize         int           `env:"CACHE_MAX_SIZE" envDefault:"1000"`
	TTL             time.Duration `env:"CACHE_TTL" envDefault:"1h"`
	CleanupInterval time.Duration `env:"CACHE_CLEANUP_INTERVAL" envDefault:"10m"`
	PersistToDB     bool          `env:"CACHE_PERSIST_TO_DB" envDefault:"false"`
}

// GatewayConfig holds gateway-specific configuration
type GatewayConfig struct {
	// Timeout is the limit of a vendor call that is not streamed.
	Timeout time.Duration `env:"GATEWAY_TIMEOUT" envDefault:"5m"`
	// StreamIdleTimeout ends a stream whose vendor sends nothing for that long,
	// StreamMaxDuration one that is still going after that long.
	StreamIdleTimeout time.Duration `env:"GATEWAY_STREAM_IDLE_TIMEOUT" envDefault:"5m"`
	StreamMaxDuration time.Duration `env:"GATEWAY_STREAM_MAX_DURATION" envDefault:"30m"`

	MaxResponseSize           int64         `env:"GATEWAY_MAX_RESPONSE_SIZE" envDefault:"52428800"`  // 50MB
	EnableFilters             bool          `env:"GATEWAY_ENABLE_FILTERS" envDefault:"true"`
	EnableAnalytics           bool          `env:"GATEWAY_ENABLE_ANALYTICS" envDefault:"true"`
	// UnifiedRouterPath is the base path of the OpenRouter-style single endpoint
	// ({base}/chat/completions, {base}/completions, {base}/models). Configurable
	// because the gateway is embeddable in hosts that already own "/v1";
	// UnifiedRouterDisabled removes the endpoint entirely.
	UnifiedRouterPath         string        `env:"GATEWAY_UNIFIED_ROUTER_PATH" envDefault:"/v1"`
	UnifiedRouterDisabled     bool          `env:"GATEWAY_UNIFIED_ROUTER_DISABLED" envDefault:"false"`
	// ServerTiming adds Server-Timing headers/trailers to LLM responses that
	// split each request into gateway and upstream time (for benchmarking).
	ServerTiming bool `env:"GATEWAY_SERVER_TIMING" envDefault:"false"`
	// PublicURL is the absolute base URL clients reach this gateway at. Native
	// API extensions use it for the URLs they hand out (an Anthropic batch's
	// results_url); empty makes those URLs root-relative.
	PublicURL string `env:"GATEWAY_PUBLIC_URL"`
	// MaxRequestBodyBytes caps every request body the gateway reads; a larger
	// one is refused with 413 (0: 64 MiB). Native creates keep their own cap.
	MaxRequestBodyBytes int64 `env:"PROXY_MAX_REQUEST_BODY_BYTES" envDefault:"0"`
	// StripClientHeaders adds client headers never forwarded to a vendor, on
	// top of the built-in denylist (a trailing * names a prefix).
	StripClientHeaders []string `env:"PROXY_STRIP_CLIENT_HEADERS" envSeparator:","`
	// Native API extension limits (Anthropic Message Batches on the native
	// /llm routes); zero keeps the gateway's default. See proxy.Config.
	NativeMaxBodyBytes         int64 `env:"NATIVE_API_MAX_BODY_BYTES" envDefault:"0"`          // 0: 64 MiB, at most 256 MiB
	NativeMaxConcurrentCreates int   `env:"NATIVE_API_MAX_CONCURRENT_CREATES" envDefault:"0"`  // 0: 4
	NativeMaxFilteredItems     int   `env:"NATIVE_API_MAX_FILTERED_ITEMS" envDefault:"0"`      // 0: 10000
	NativeMaxGuardrailCalls    int   `env:"NATIVE_API_MAX_GUARDRAIL_CALLS" envDefault:"0"`     // 0: 10000
	NativeMaxInProgressPerApp  int   `env:"NATIVE_API_MAX_IN_PROGRESS_PER_APP" envDefault:"0"` // 0: no cap
	// Native resource reconciler timings (Go durations, counts); zero keeps
	// the gateway's default.
	NativeReconcileInterval time.Duration `env:"NATIVE_API_RECONCILE_INTERVAL" envDefault:"0"` // 0: 30s
	NativeReconcileBatch    int           `env:"NATIVE_API_RECONCILE_BATCH" envDefault:"0"`    // 0: 50 rows per pass
	NativeReconcileWorkers  int           `env:"NATIVE_API_RECONCILE_WORKERS" envDefault:"0"`  // 0: 4
	NativePollInterval      time.Duration `env:"NATIVE_API_POLL_INTERVAL" envDefault:"0"`      // 0: 2m
	NativePollMaxBackoff    time.Duration `env:"NATIVE_API_POLL_MAX_BACKOFF" envDefault:"0"`   // 0: 30m

	PluginEndpointMaxBodySize    int64         `env:"PLUGIN_ENDPOINT_MAX_BODY_SIZE" envDefault:"1048576"`    // 1MB max request body for custom plugin endpoints
	PluginEndpointStreamTimeout time.Duration `env:"PLUGIN_ENDPOINT_STREAM_TIMEOUT" envDefault:"5m"`       // Timeout for streaming plugin endpoints

	// Overload shedding: new proxy requests get a 503 with Retry-After while
	// Go memory (heap goal + stacks) is above OverloadMemoryThreshold of the
	// memory limit, or MaxInflightRequests are in progress. The limit is
	// OverloadMemoryLimit ("2GiB", "1536MiB", bytes), else GOMEMLIMIT, else
	// the container's cgroup limit.
	OverloadSheddingEnabled bool    `env:"OVERLOAD_SHEDDING_ENABLED" envDefault:"true"`
	OverloadMemoryLimit     string  `env:"OVERLOAD_MEMORY_LIMIT"`
	OverloadMemoryThreshold float64 `env:"OVERLOAD_MEMORY_THRESHOLD" envDefault:"0.85"`
	MaxInflightRequests     int64   `env:"MAX_INFLIGHT_REQUESTS" envDefault:"0"`

	// OnBehalfOfHint is what happens to an X-Tyk-User-Id the caller may not
	// give: ignore (served, the value recorded as declared) or reject (403
	// on_behalf_of_not_permitted). Only an agent allowed to assert a subject
	// may give one.
	OnBehalfOfHint string `env:"GATEWAY_ON_BEHALF_OF_HINT" envDefault:"ignore"`
}

// HubSpokeConfig holds hub-and-spoke architecture configuration
type HubSpokeConfig struct {
	// Gateway Mode: "standalone" (default), "control", or "edge"
	Mode string `env:"GATEWAY_MODE" envDefault:"standalone"`
	
	// Control Instance Configuration (for control mode)
	GRPCPort             int           `env:"GRPC_PORT" envDefault:"50051"`
	GRPCHost             string        `env:"GRPC_HOST" envDefault:"0.0.0.0"`
	TLSEnabled           bool          `env:"GRPC_TLS_ENABLED" envDefault:"false"`
	TLSCertPath          string        `env:"GRPC_TLS_CERT_PATH"`
	TLSKeyPath           string        `env:"GRPC_TLS_KEY_PATH"`
	AuthToken            string        `env:"GRPC_AUTH_TOKEN" envDefault:""`
	MaxConcurrentStreams int           `env:"GRPC_MAX_CONCURRENT_STREAMS" envDefault:"1000"`
	
	// Edge Instance Configuration (for edge mode)
	ControlEndpoint    string        `env:"CONTROL_ENDPOINT" envDefault:""`
	// ControlEndpoints is an ordered list of control planes (host:port),
	// the edge's own site first. The edge connects to the first that
	// accepts it and moves down the list (and round again) when the one it
	// is on fails. CONTROL_ENDPOINT is a list of one; setting both is a
	// start-up error. Read the list through Endpoints.
	ControlEndpoints []string `env:"CONTROL_ENDPOINTS" envSeparator:","`
	// ControlFailbackInterval, when positive, makes an edge that is not on
	// its first endpoint try that endpoint this often and move back when it
	// accepts a registration. Off by default (0): the edge stays where it
	// is until that connection ends (Studio's GRPC_MAX_CONNECTION_AGE ends
	// connections on a schedule, which also rebalances edges).
	ControlFailbackInterval time.Duration `env:"EDGE_CONTROL_FAILBACK_INTERVAL" envDefault:"0"`

	// StartFromLastKnownGood lets an edge that finds no control plane at
	// start-up serve the configuration snapshot it last applied (kept,
	// encrypted, in its own database) instead of exiting. Off by default:
	// such an edge can serve something an administrator has removed since,
	// until it reconnects. The same trade as EDGE_TOKEN_CACHE_STALE_GRACE.
	StartFromLastKnownGood bool `env:"EDGE_START_FROM_LAST_KNOWN_GOOD" envDefault:"false"`
	// StartupControlTimeout is how long an edge with
	// StartFromLastKnownGood keeps trying its control endpoints at start-up
	// before it falls back to the stored snapshot.
	StartupControlTimeout time.Duration `env:"EDGE_STARTUP_CONTROL_TIMEOUT" envDefault:"30s"`
	// LastKnownGoodMaxAge is the longest an edge may have been without a
	// control plane and still start from its stored snapshot; past it the
	// edge exits as it does without the option. 0 means no limit.
	LastKnownGoodMaxAge time.Duration `env:"EDGE_LAST_KNOWN_GOOD_MAX_AGE" envDefault:"72h"`

	// CredentialSync is how an edge learns App keys. "on_demand" (the
	// default) asks the control plane about a key it has not seen and
	// caches the answer. "full" (Enterprise) keeps the hashed list of every
	// key of the edge's namespace in its own database and validates from
	// it, with or without a control plane; a key not on the list is still
	// asked about.
	CredentialSync string `env:"EDGE_CREDENTIAL_SYNC" envDefault:"on_demand"`
	// CredentialSyncMaxAge is how long the synced list is trusted after
	// the last successful sync; past it the edge behaves as on_demand
	// until a sync succeeds. It is also how long the token binding table is
	// used after the control plane last confirmed it, on every edge; past it
	// identity provider tokens get a retryable 503. 0 means no limit.
	CredentialSyncMaxAge time.Duration `env:"EDGE_CREDENTIAL_SYNC_MAX_AGE" envDefault:"24h"`
	EdgeID            string        `env:"EDGE_ID" envDefault:""`
	EdgeNamespace     string        `env:"EDGE_NAMESPACE" envDefault:""`
	ReconnectInterval time.Duration `env:"EDGE_RECONNECT_INTERVAL" envDefault:"5s"`
	HeartbeatInterval time.Duration `env:"EDGE_HEARTBEAT_INTERVAL" envDefault:"30s"`
	// SyncTimeout bounds how long an edge's first start waits for the
	// control plane's token binding table (TAS-51); when it expires the edge
	// serves the table it stored (none: token clients are refused).
	SyncTimeout time.Duration `env:"EDGE_SYNC_TIMEOUT" envDefault:"10s"`
	
	// Authentication
	ClientToken       string        `env:"EDGE_AUTH_TOKEN" envDefault:""`
	NextAuthToken     string        `env:"GRPC_AUTH_TOKEN_NEXT" envDefault:""`
	ClientTLSEnabled  bool          `env:"EDGE_TLS_ENABLED" envDefault:"true"`
	ClientTLSCertPath string        `env:"EDGE_TLS_CERT_PATH"`
	ClientTLSKeyPath  string        `env:"EDGE_TLS_KEY_PATH"`
	ClientTLSCAPath   string        `env:"EDGE_TLS_CA_PATH"`
	// ClientTLSServerName is the name the control plane's certificate is
	// checked against, when it differs from the host of the control endpoint
	// in use. Set, it applies to every endpoint of CONTROL_ENDPOINTS.
	ClientTLSServerName string      `env:"EDGE_TLS_SERVER_NAME"`
	SkipTLSVerify     bool          `env:"EDGE_SKIP_TLS_VERIFY" envDefault:"false"`
	AllowInsecure     bool          `env:"EDGE_ALLOW_INSECURE" envDefault:"false"` // Security: Explicit opt-in for development
	
	// Token Validation Cache Configuration
	TokenCacheEnabled    bool          `env:"EDGE_TOKEN_CACHE_ENABLED" envDefault:"true"`
	TokenCacheTTL        time.Duration `env:"EDGE_TOKEN_CACHE_TTL" envDefault:"5m"`
	TokenCacheMaxSize    int           `env:"EDGE_TOKEN_CACHE_MAX_SIZE" envDefault:"1000"`
	TokenCacheCleanupInt time.Duration `env:"EDGE_TOKEN_CACHE_CLEANUP_INTERVAL" envDefault:"1m"`
	// TokenCacheStaleGrace is how long past its TTL a cached validation result
	// may still be served when the hub cannot be reached (transport failure).
	// An explicit rejection from the hub never falls back to a stale entry.
	// Off by default (0): a cache miss while the hub is down fails closed,
	// because a grace window is also the window in which a token revoked on
	// the hub keeps working on this edge. Operators who prefer availability
	// during a hub outage opt in with an explicit duration.
	TokenCacheStaleGrace time.Duration `env:"EDGE_TOKEN_CACHE_STALE_GRACE" envDefault:"0"`

	// gRPC message size limits (bytes). Default 16MB.
	// Increase if config snapshots exceed the limit (many plugins, LLMs, tools, apps).
	MaxMessageSize int `env:"GRPC_MAX_MESSAGE_SIZE" envDefault:"16777216"` // 16MB
}

// Values of EDGE_CREDENTIAL_SYNC.
const (
	CredentialSyncOnDemand = "on_demand"
	CredentialSyncFull     = "full"
)

// Endpoints returns the control planes of an edge in the order it tries
// them: CONTROL_ENDPOINTS, or CONTROL_ENDPOINT as a list of one. Entries are
// trimmed. Empty when neither is set.
func (h HubSpokeConfig) Endpoints() []string {
	if len(h.ControlEndpoints) == 0 {
		if e := strings.TrimSpace(h.ControlEndpoint); e != "" {
			return []string{e}
		}
		return nil
	}
	out := make([]string, 0, len(h.ControlEndpoints))
	for _, e := range h.ControlEndpoints {
		out = append(out, strings.TrimSpace(e))
	}
	return out
}

// validateEndpoints checks an edge's control endpoints.
func (h HubSpokeConfig) validateEndpoints() error {
	if len(h.ControlEndpoints) > 0 && strings.TrimSpace(h.ControlEndpoint) != "" {
		return fmt.Errorf("set CONTROL_ENDPOINTS or CONTROL_ENDPOINT, not both")
	}
	endpoints := h.Endpoints()
	if len(endpoints) == 0 {
		return fmt.Errorf("control endpoint is required for edge mode")
	}
	seen := make(map[string]bool, len(endpoints))
	for _, e := range endpoints {
		if e == "" {
			return fmt.Errorf("CONTROL_ENDPOINTS has an empty entry")
		}
		if seen[e] {
			return fmt.Errorf("CONTROL_ENDPOINTS lists %s twice", e)
		}
		seen[e] = true
	}
	if h.ControlFailbackInterval < 0 {
		return fmt.Errorf("EDGE_CONTROL_FAILBACK_INTERVAL must not be negative: %s", h.ControlFailbackInterval)
	}
	if h.StartupControlTimeout < 0 {
		return fmt.Errorf("EDGE_STARTUP_CONTROL_TIMEOUT must not be negative: %s", h.StartupControlTimeout)
	}
	if h.LastKnownGoodMaxAge < 0 {
		return fmt.Errorf("EDGE_LAST_KNOWN_GOOD_MAX_AGE must not be negative (0 means no limit): %s", h.LastKnownGoodMaxAge)
	}
	switch h.CredentialSync {
	case "", CredentialSyncOnDemand, CredentialSyncFull:
	default:
		return fmt.Errorf("EDGE_CREDENTIAL_SYNC must be %s or %s, not %q", CredentialSyncOnDemand, CredentialSyncFull, h.CredentialSync)
	}
	if h.CredentialSyncMaxAge < 0 {
		return fmt.Errorf("EDGE_CREDENTIAL_SYNC_MAX_AGE must not be negative (0 means no limit): %s", h.CredentialSyncMaxAge)
	}
	return nil
}

// credentialSyncMaxAgeWarning is what to log at start about a
// CredentialSyncMaxAge too short for the heartbeat interval, "" when it is
// not: each heartbeat confirms the token binding table, so a limit below two
// intervals passes with the control plane up.
func (h HubSpokeConfig) credentialSyncMaxAgeWarning() string {
	if h.CredentialSyncMaxAge <= 0 || h.CredentialSyncMaxAge >= 2*h.HeartbeatInterval {
		return ""
	}
	return fmt.Sprintf("EDGE_CREDENTIAL_SYNC_MAX_AGE (%s) is less than twice EDGE_HEARTBEAT_INTERVAL (%s): valid identity provider tokens and SPIFFE IDs can get a 503 between heartbeats while the control plane is up; raise the limit or shorten the interval",
		h.CredentialSyncMaxAge, h.HeartbeatInterval)
}

// IsTLSVerificationDisabled reports whether the hub-spoke client will use TLS
// with certificate verification disabled (EDGE_SKIP_TLS_VERIFY=true while TLS
// is enabled). Plaintext connections are covered by a separate warning path.
func (h HubSpokeConfig) IsTLSVerificationDisabled() bool {
	return h.ClientTLSEnabled && h.SkipTLSVerify
}

// ControlPayloadConfig holds configuration for edge-to-control plugin data transmission
type ControlPayloadConfig struct {
	// Enabled controls whether plugin control payloads are sent to control
	Enabled bool `env:"CONTROL_PAYLOAD_ENABLED" envDefault:"true"`

	// MaxPayloadSizeBytes is the maximum size of a single payload (default 1MB)
	MaxPayloadSizeBytes int64 `env:"CONTROL_PAYLOAD_MAX_PAYLOAD_SIZE" envDefault:"1048576"`

	// MaxBatchSizeBytes is the maximum total size of a batch (default 10MB)
	MaxBatchSizeBytes int64 `env:"CONTROL_PAYLOAD_MAX_BATCH_SIZE" envDefault:"10485760"`

	// BatchThreshold is the number of payloads that triggers an immediate send
	BatchThreshold int `env:"CONTROL_PAYLOAD_BATCH_THRESHOLD" envDefault:"100"`

	// RetentionHours is how long to keep sent payloads in the database, and how
	// long an undelivered payload is retried before it is dropped
	RetentionHours int `env:"CONTROL_PAYLOAD_RETENTION_HOURS" envDefault:"24"`
}

// AnalyticsConfig holds analytics configuration
type AnalyticsConfig struct {
	Enabled             bool          `env:"ANALYTICS_ENABLED" envDefault:"true"`
	BufferSize          int           `env:"ANALYTICS_BUFFER_SIZE" envDefault:"1000"`
	FlushInterval       time.Duration `env:"ANALYTICS_FLUSH_INTERVAL" envDefault:"10s"`
	// RetentionDays is how long analytics rows are kept. 0 (unset) keeps 7
	// days on an edge that sends analytics to the control plane (the
	// analytics pulse) and 90 days otherwise; see EffectiveRetentionDays.
	RetentionDays       int           `env:"ANALYTICS_RETENTION_DAYS"`
	EnableRealtime      bool          `env:"ANALYTICS_REALTIME" envDefault:"false"`
	
	// Detailed payload storage (disabled by default for privacy/storage)
	StoreRequestBodies  bool          `env:"ANALYTICS_STORE_REQUESTS" envDefault:"false"`
	StoreResponseBodies bool          `env:"ANALYTICS_STORE_RESPONSES" envDefault:"false"`
	MaxBodySize         int           `env:"ANALYTICS_MAX_BODY_SIZE" envDefault:"4096"`

	// The writer batches analytics rows and budget usage into one
	// transaction per WriterBatchSize rows or WriterFlushInterval, whichever
	// comes first. Rows arriving while WriterQueueSize are waiting are
	// dropped and counted.
	WriterQueueSize     int           `env:"ANALYTICS_WRITER_QUEUE_SIZE" envDefault:"50000"`
	WriterBatchSize     int           `env:"ANALYTICS_WRITER_BATCH_SIZE" envDefault:"500"`
	WriterFlushInterval time.Duration `env:"ANALYTICS_WRITER_FLUSH_INTERVAL" envDefault:"100ms"`
}

// Default analytics retention when ANALYTICS_RETENTION_DAYS is not set.
const (
	// DefaultEdgeRetentionDays applies on an edge whose analytics pulse sends
	// every row to the control plane, which keeps the long-term copy.
	DefaultEdgeRetentionDays = 7
	// DefaultRetentionDays applies everywhere else.
	DefaultRetentionDays = 90
)

// EffectiveRetentionDays returns how many days of analytics rows to keep:
// ANALYTICS_RETENTION_DAYS when set, otherwise DefaultEdgeRetentionDays when
// the analytics pulse runs and DefaultRetentionDays when it does not.
func (a AnalyticsConfig) EffectiveRetentionDays(pulseRunning bool) int {
	if a.RetentionDays > 0 {
		return a.RetentionDays
	}
	if pulseRunning {
		return DefaultEdgeRetentionDays
	}
	return DefaultRetentionDays
}

// SecurityConfig holds security-related configuration
type SecurityConfig struct {
	JWTSecret         string        `env:"JWT_SECRET" envDefault:"change-me-in-production"`
	EncryptionKey     string        `env:"ENCRYPTION_KEY" envDefault:"change-me-in-production"`
	BCryptCost        int           `env:"BCRYPT_COST" envDefault:"10"`
	TokenLength       int           `env:"TOKEN_LENGTH" envDefault:"32"`
	SessionTimeout    time.Duration `env:"SESSION_TIMEOUT" envDefault:"24h"`
	EnableIPWhitelist bool          `env:"ENABLE_IP_WHITELIST" envDefault:"false"`
}

// ObservabilityConfig holds logging, metrics, and monitoring configuration
type ObservabilityConfig struct {
	LogLevel        string `env:"LOG_LEVEL" envDefault:"info"`
	LogFormat       string `env:"LOG_FORMAT" envDefault:"text"` // json or text
	EnableMetrics   bool   `env:"ENABLE_METRICS" envDefault:"true"`
	MetricsPath     string `env:"METRICS_PATH" envDefault:"/metrics"`
	// MetricsAuthToken, when set, requires "Authorization: Bearer <token>" on the
	// metrics endpoint. When empty, the endpoint is only served if
	// MetricsAllowUnauthenticated is explicitly enabled.
	MetricsAuthToken            string `env:"METRICS_AUTH_TOKEN"`
	MetricsAllowUnauthenticated bool   `env:"METRICS_ALLOW_UNAUTHENTICATED" envDefault:"false"`
	EnableTracing   bool   `env:"ENABLE_TRACING" envDefault:"false"`
	TracingEndpoint string `env:"TRACING_ENDPOINT"`
	EnableProfiling bool   `env:"ENABLE_PROFILING" envDefault:"false"`
	// ProfilingAddr is where ENABLE_PROFILING serves /debug/pprof/, on a
	// listener of its own. Loopback by default; bind wider only on a trusted
	// network.
	ProfilingAddr string `env:"PROFILING_ADDR" envDefault:"127.0.0.1:6060"`
}

// Load reads configuration from environment variables and .env file
func Load(envFile string) (*Config, error) {
	// Load .env file if it exists
	if envFile != "" {
		if err := godotenv.Load(envFile); err != nil {
			// Not fatal if .env doesn't exist
			fmt.Printf("Warning: Could not load %s: %v\n", envFile, err)
		}
	}

	cfg := &Config{}
	if err := env.Parse(cfg); err != nil {
		return nil, fmt.Errorf("failed to parse environment variables: %w%s", err, envVarsHint(err))
	}

	// Internal-address blocking for outbound calls (pkg/netguard), on unless
	// LLM_UPSTREAM_BLOCK_INTERNAL=false. Applied here, once, at startup; an
	// edge applies its own setting to the upstreams the hub pushes. An
	// invalid value refuses to start.
	if err := netguard.Configure(os.Getenv); err != nil {
		return nil, fmt.Errorf("invalid configuration: %w", err)
	}
	if msg := netguard.DisabledWarning(); msg != "" {
		log.Warn().Msg(msg)
	}

	// Post-process OCI plugin configuration
	cfg.postProcessOCIConfig()

	for _, w := range cfg.AgentTracing.normalise() {
		log.Warn().Msg(w)
	}

	// Cap the native API create body limit, so the effective value shows at
	// startup (the proxy caps it too).
	cfg.Gateway.NativeMaxBodyBytes = aiconfig.ClampNativeMaxBodyBytes(cfg.Gateway.NativeMaxBodyBytes, func(n int64) {
		log.Warn().Int64("configured", n).Int64("max", aiconfig.NativeMaxBodyBytesLimit).
			Msg("NATIVE_API_MAX_BODY_BYTES is above the maximum of 256 MiB; using the maximum")
	})

	if w := cfg.Gateway.maxRequestSizeWarning(); w != "" {
		log.Warn().Msg(w)
	}

	// Debug: Log OCI plugin configuration
	log.Debug().
		Str("cache_dir", cfg.OCIPlugins.CacheDir).
		Bool("require_signature", cfg.OCIPlugins.RequireSignature).
		Strs("allowed_registries", cfg.OCIPlugins.AllowedRegistries).
		Int("public_keys", len(cfg.OCIPlugins.DefaultPublicKeys)).
		Msg("OCI plugin configuration loaded")

	// Validate configuration
	if err := cfg.Gateway.validateStreamLimits(); err != nil {
		return nil, fmt.Errorf("invalid configuration: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid configuration: %w", err)
	}
	if cfg.IsEdge() {
		if w := cfg.HubSpoke.credentialSyncMaxAgeWarning(); w != "" {
			log.Warn().Msg(w)
		}
	}
	if !cfg.Plugins.SourcePolicy.AllowsAll() {
		log.Info().Str("allowed_sources", cfg.Plugins.SourcePolicy.String()).Msg("Plugin sources limited by PLUGINS_ALLOWED_SOURCES")
	}
	if cfg.OCIPlugins.TlogPolicy == ociplugins.TlogPolicyDisabled {
		log.Warn().Msg("OCI_PLUGINS_TLOG_POLICY=disabled: OCI plugin signatures are verified against the key only, with no transparency-log check")
	}

	return cfg, nil
}

// maxRequestSizeWarning is what to log at start when GATEWAY_MAX_REQUEST_SIZE
// is still set, or "". Shipped configs had it before 2.4, but nothing ever read
// it. An upgrade keeps an edited config file, so it must not stop the gateway,
// whatever its value.
func (g GatewayConfig) maxRequestSizeWarning() string {
	if os.Getenv("GATEWAY_MAX_REQUEST_SIZE") == "" {
		return ""
	}
	limit := g.MaxRequestBodyBytes
	if limit <= 0 {
		limit = proxy.DefaultMaxRequestBodyBytes
	}
	return fmt.Sprintf("GATEWAY_MAX_REQUEST_SIZE has no effect and can be removed. PROXY_MAX_REQUEST_BODY_BYTES limits request bodies; it is %d bytes now", limit)
}

// validateStreamLimits checks GATEWAY_STREAM_IDLE_TIMEOUT and
// GATEWAY_STREAM_MAX_DURATION.
func (g GatewayConfig) validateStreamLimits() error {
	if g.StreamIdleTimeout <= 0 {
		return fmt.Errorf("GATEWAY_STREAM_IDLE_TIMEOUT must be more than 0 (for example 5m), not %s", g.StreamIdleTimeout)
	}
	if g.StreamMaxDuration <= 0 {
		return fmt.Errorf("GATEWAY_STREAM_MAX_DURATION must be more than 0 (for example 30m), not %s", g.StreamMaxDuration)
	}
	if g.StreamIdleTimeout > g.StreamMaxDuration {
		return fmt.Errorf("GATEWAY_STREAM_IDLE_TIMEOUT (%s) must not be more than GATEWAY_STREAM_MAX_DURATION (%s)", g.StreamIdleTimeout, g.StreamMaxDuration)
	}
	return nil
}

// Validate checks if the configuration is valid
func (c *Config) Validate() error {
	// Validate database configuration
	if c.Database.Type != "sqlite" && c.Database.Type != "postgres" {
		return fmt.Errorf("unsupported database type: %s", c.Database.Type)
	}

	// Validate server configuration
	if c.Server.Port <= 0 || c.Server.Port > 65535 {
		return fmt.Errorf("invalid server port: %d", c.Server.Port)
	}

	// Validate TLS configuration
	if c.Server.TLSEnabled {
		if c.Server.TLSCertPath == "" || c.Server.TLSKeyPath == "" {
			return fmt.Errorf("TLS enabled but cert/key paths not provided")
		}
	}
	if c.Server.SPIFFEX509Enabled {
		if !c.IsEdge() {
			return fmt.Errorf("SPIFFE_X509_ENABLED=true needs a Microgateway managed by AI Studio (GATEWAY_MODE=edge): the SPIFFE trust domains and agents come from the control plane")
		}
		if !c.Server.TLSEnabled {
			return fmt.Errorf("SPIFFE_X509_ENABLED=true needs TLS_ENABLED=true: the client certificate comes with the TLS handshake")
		}
	}
	if err := c.validateSPIFFEX509Header(); err != nil {
		return err
	}
	if _, err := clientip.Parse(c.Server.TrustedProxies); err != nil {
		return err
	}

	switch authidentity.HintMode(c.Gateway.OnBehalfOfHint) {
	case "":
		c.Gateway.OnBehalfOfHint = string(authidentity.HintIgnore)
	case authidentity.HintIgnore, authidentity.HintReject:
	default:
		return fmt.Errorf("GATEWAY_ON_BEHALF_OF_HINT must be %s or %s, not %q", authidentity.HintIgnore, authidentity.HintReject, c.Gateway.OnBehalfOfHint)
	}

	// Validate cache configuration
	if c.Cache.MaxSize <= 0 {
		return fmt.Errorf("cache max size must be positive: %d", c.Cache.MaxSize)
	}

	// Validate analytics configuration
	if c.Analytics.BufferSize <= 0 {
		return fmt.Errorf("analytics buffer size must be positive: %d", c.Analytics.BufferSize)
	}

	if c.Analytics.RetentionDays < 0 {
		return fmt.Errorf("analytics retention days must be at least 1, or 0 for the default: %d", c.Analytics.RetentionDays)
	}

	// Validate security configuration
	if c.Security.JWTSecret == "change-me-in-production" {
		fmt.Println("Warning: Using default JWT secret. Change this in production!")
	}

	if c.Security.EncryptionKey == "change-me-in-production" {
		fmt.Println("Warning: Using default encryption key. Change this in production!")
	}

	// Warn prominently at startup when TLS certificate verification is
	// disabled on the hub-spoke client — operator-controlled, but must never
	// be enabled accidentally in production.
	if c.HubSpoke.SkipTLSVerify && !c.HubSpoke.AllowInsecure {
		return fmt.Errorf("EDGE_SKIP_TLS_VERIFY=true turns off verification of the control plane's certificate, which lets anyone on the path impersonate it; give the edge the CA instead (EDGE_TLS_CA_PATH), or also set EDGE_ALLOW_INSECURE=true for development only")
	}
	if c.HubSpoke.IsTLSVerificationDisabled() {
		fmt.Println("⚠️  SECURITY WARNING: EDGE_SKIP_TLS_VERIFY=true — TLS certificate verification is DISABLED for the hub-spoke gRPC connection.")
		fmt.Println("⚠️  The control-plane connection is vulnerable to man-in-the-middle attacks in this mode.")
		fmt.Println("⚠️  This setting is intended for development only. Remove EDGE_SKIP_TLS_VERIFY (default: false) for production.")
	}

	// Validate gRPC TLS configuration (security warning)
	if !c.HubSpoke.TLSEnabled && c.IsControl() {
		fmt.Println("⚠️  SECURITY WARNING: gRPC TLS is DISABLED on control instance!")
		fmt.Println("⚠️  Edge instances will connect to this control server over unencrypted connections.")
		fmt.Println("⚠️  To enable TLS, set GRPC_TLS_ENABLED=true and provide certificate paths.")
	}

	if len(c.Security.EncryptionKey) != 32 {
		return fmt.Errorf("encryption key must be exactly 32 characters")
	}

	if err := c.OCIPlugins.validateVerification(); err != nil {
		return err
	}
	if err := c.Plugins.parseSourcePolicy(); err != nil {
		return err
	}

	// Validate BCrypt cost
	if c.Security.BCryptCost < 4 || c.Security.BCryptCost > 31 {
		return fmt.Errorf("bcrypt cost must be between 4 and 31: %d", c.Security.BCryptCost)
	}

	// Validate observability configuration
	validLogLevels := map[string]bool{
		"trace": true, "debug": true, "info": true,
		"warn": true, "error": true, "fatal": true, "panic": true,
	}
	if !validLogLevels[c.Observability.LogLevel] {
		return fmt.Errorf("invalid log level: %s", c.Observability.LogLevel)
	}

	if c.Observability.LogFormat != "json" && c.Observability.LogFormat != "text" {
		return fmt.Errorf("invalid log format: %s (must be 'json' or 'text')", c.Observability.LogFormat)
	}

	// Validate hub-and-spoke configuration
	if err := c.validateHubSpokeConfig(); err != nil {
		return fmt.Errorf("hub-spoke configuration error: %w", err)
	}

	return nil
}

// GetDatabaseConfig returns database configuration for the database package
func (c *Config) GetDatabaseConfig() DatabaseConfig {
	return DatabaseConfig{
		Type:            c.Database.Type,
		DSN:             c.Database.DSN,
		MaxOpenConns:    c.Database.MaxOpenConns,
		MaxIdleConns:    c.Database.MaxIdleConns,
		ConnMaxLifetime: c.Database.ConnMaxLifetime,
		AutoMigrate:     c.Database.AutoMigrate,
		LogLevel:        c.Database.LogLevel,
	}
}

// IsDevelopment returns true if the application is running in development mode
func (c *Config) IsDevelopment() bool {
	return c.Observability.LogLevel == "debug" || c.Observability.LogLevel == "trace"
}

// IsProduction returns true if the application is running in production mode
func (c *Config) IsProduction() bool {
	return !c.IsDevelopment() && c.Server.TLSEnabled
}

// LoadPluginConfig initializes and loads plugin configuration using appropriate loader
func (c *Config) LoadPluginConfig(ctx context.Context) error {
	// Create appropriate plugin config loader based on configuration
	loader, err := NewPluginConfigLoader(c)
	if err != nil {
		return fmt.Errorf("failed to create plugin config loader: %w", err)
	}
	
	c.Plugins.Loader = loader
	
	// Load initial configuration
	plugins, err := loader.LoadDataCollectionPlugins(ctx)
	if err != nil {
		return fmt.Errorf("failed to load plugin configuration: %w", err)
	}
	
	c.Plugins.DataCollectionPlugins = plugins
	
	log.Debug().Int("count", len(plugins)).Msg("Loaded plugin configurations")
	return nil
}

// validateHubSpokeConfig validates hub-and-spoke specific configuration
func (c *Config) validateHubSpokeConfig() error {
	// Validate gateway mode
	validModes := []string{"standalone", "control", "edge"}
	validMode := false
	for _, mode := range validModes {
		if c.HubSpoke.Mode == mode {
			validMode = true
			break
		}
	}
	if !validMode {
		return fmt.Errorf("invalid gateway mode: %s (must be one of: %v)", c.HubSpoke.Mode, validModes)
	}
	
	// Validate control mode specific settings
	if c.HubSpoke.Mode == "control" {
		if c.HubSpoke.GRPCPort < 1 || c.HubSpoke.GRPCPort > 65535 {
			return fmt.Errorf("invalid gRPC port: %d", c.HubSpoke.GRPCPort)
		}
		if c.HubSpoke.GRPCPort == c.Server.Port {
			return fmt.Errorf("gRPC port cannot be the same as HTTP server port")
		}
	}
	
	// Validate edge mode specific settings
	if c.HubSpoke.Mode == "edge" {
		if err := c.HubSpoke.validateEndpoints(); err != nil {
			return err
		}
		if c.HubSpoke.EdgeID == "" {
			return fmt.Errorf("edge ID is required for edge mode")
		}
		if c.HubSpoke.ClientToken == "" {
			return fmt.Errorf("edge authentication token is required for edge mode (EDGE_AUTH_TOKEN)")
		}
	}
	
	return nil
}

// IsStandalone returns true if the gateway is in standalone mode
func (c *Config) IsStandalone() bool {
	return c.HubSpoke.Mode == "standalone"
}

// IsControl returns true if the gateway is in control mode
func (c *Config) IsControl() bool {
	return c.HubSpoke.Mode == "control"
}

// IsEdge returns true if the gateway is in edge mode
func (c *Config) IsEdge() bool {
	return c.HubSpoke.Mode == "edge"
}

// postProcessOCIConfig loads OCI plugin configuration that can't be handled by env tags
func (c *Config) postProcessOCIConfig() {
	log.Debug().Msg("Post-processing OCI plugin configuration")

	// The DefaultPublicKeys and RegistryAuth will be loaded by ToOCIConfig()
	// when the OCI client is created, so we don't need to do it here

	// Just ensure the basic fields are populated correctly
	if c.OCIPlugins.CacheDir == "" {
		c.OCIPlugins.CacheDir = "/var/lib/microgateway/plugins"
	}
}
// envVarsHint names the environment variables behind the parse errors in
// err (env's ParseError names only the struct field), so a typo such as
// OCI_PLUGINS_REQUIRE_SIGNATURE=ture is reported by the variable to fix.
func envVarsHint(err error) string {
	agg, ok := err.(env.AggregateError)
	if !ok {
		return ""
	}
	var vars []string
	for _, e := range agg.Errors {
		if pe, ok := e.(env.ParseError); ok {
			vars = append(vars, envVarsForField(reflect.TypeOf(Config{}), pe.Name, pe.Type)...)
		}
	}
	if len(vars) == 0 {
		return ""
	}
	return " (check " + strings.Join(vars, ", ") + ")"
}

// envVarsForField returns the set environment variables of the fields named
// name with type typ anywhere in the struct type t.
func envVarsForField(t reflect.Type, name string, typ reflect.Type) []string {
	var vars []string
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		ft := f.Type
		if ft.Kind() == reflect.Ptr {
			ft = ft.Elem()
		}
		key, _, _ := strings.Cut(f.Tag.Get("env"), ",")
		if f.Name == name && f.Type == typ && key != "" && key != "-" {
			if _, set := os.LookupEnv(key); set {
				vars = append(vars, key)
			}
			continue
		}
		if ft.Kind() == reflect.Struct && key == "" {
			vars = append(vars, envVarsForField(ft, name, typ)...)
		}
	}
	return vars
}
