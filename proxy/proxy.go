package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/auth"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/guardrails/segments"
	"github.com/TykTechnologies/midsommar/v2/guardrails/templates"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace/declared"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/decisions"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestid"
	dataSession "github.com/TykTechnologies/midsommar/v2/data_session"
	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/corsutil"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestformat"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/scripting"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/switches"
	"github.com/TykTechnologies/midsommar/v2/pkg/mcpannotations"
	"github.com/TykTechnologies/midsommar/v2/universalclient"
	bedrockVendor "github.com/TykTechnologies/midsommar/v2/vendors/bedrock"
	vertexVendor "github.com/TykTechnologies/midsommar/v2/vendors/vertex"
	"github.com/gorilla/mux"
	"github.com/gosimple/slug"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/pb33f/libopenapi"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/rs/zerolog/log"
)

const (
	LLMPRefix        = "/llm/"
	DatasourcePrefix = "/datasource/"
	ToolPrefix       = "/tools/"
	MCPSuffix        = "/mcp"
)

type EndpointMap struct {
	LLMs        map[string]string
	Datasources map[string]string
}

type ErrorResponse struct {
	Status  int    `json:"status"`
	Message string `json:"message"`
	Error   string `json:"error,omitempty"`
	// A guardrail block's reason (PolicyBlockError): why, which filter, and
	// the request id to quote.
	ReasonCode string `json:"reason_code,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Filter     string `json:"filter,omitempty"`
	RequestID  string `json:"request_id,omitempty"`
}

type SearchQuery struct {
	Query string `json:"query"`
	N     int    `json:"n"`
}

type SearchResults struct {
	Documents []DatasourceDocument `json:"documents"`
}

// DatasourceDocument is the REST response format for datasource search results.
// Field names match the original schema.Document marshaling for backward compatibility.
type DatasourceDocument struct {
	PageContent string         `json:"PageContent"`
	Metadata    map[string]any `json:"Metadata"`
	Score       float32        `json:"Score"`
}

// VectorSearchQuery is the request body for vector-based similarity search.
type VectorSearchQuery struct {
	Embedding           []float32 `json:"embedding"`
	N                   int       `json:"n"`
	SimilarityThreshold float64   `json:"similarity_threshold"`
}

// MetadataQuery is the request body for metadata-only document queries.
type MetadataQuery struct {
	Filter     map[string]string `json:"filter"`
	FilterMode string            `json:"filter_mode"`
	Limit      int               `json:"limit"`
	Offset     int               `json:"offset"`
}

// MetadataResults is the response for metadata queries with pagination.
type MetadataResults struct {
	Documents  []DatasourceDocument `json:"documents"`
	TotalCount int                  `json:"total_count"`
}

// EmbeddingRequest is the request body for embedding generation.
type EmbeddingRequest struct {
	Texts []string `json:"texts"`
}

// EmbeddingResponse is the response containing generated embedding vectors.
type EmbeddingResponse struct {
	Vectors [][]float32 `json:"vectors"`
}

type OpenAPICache struct {
	Document    libopenapi.Document
	Operations  []string
	ToolVersion string
	CreatedAt   time.Time
}

type MCPServerCache struct {
	SSEServer        *server.SSEServer
	StreamableServer *server.StreamableHTTPServer
	MCPServer        *server.MCPServer
	ToolVersion      string
	OperationHash    string
}

type Proxy struct {
	gatewayService          services.ServiceInterface
	budgetService           services.BudgetServiceInterface
	serverMu                sync.Mutex
	server                  *http.Server // set by Start, read by Stop under serverMu
	strippedHeaders         *headerMatcher // client headers never sent to a vendor
	endUser                 *endUserHasher // vendor end-user values; nil: none are sent
	stopped                 bool         // Stop was called; a later Start does not listen
	llms                    map[string]*models.LLM
	llmsByID       map[uint]*models.LLM // same entries as llms, keyed by id for failover rungs
	datasources             map[string]*models.Datasource
	// failoverToken authenticates the loopback failover marker (see failover.go).
	failoverToken                string
	// routeResolver resolves router slugs on the /ai/ chain (see router.go);
	// nil where the host serves no routers.
	routeResolver RouteResolver
	// rateLimiter checks the LLMs' rate limit rules on the /llm/ hop (see
	// ratelimit.go); nil (Studio) checks nothing.
	rateLimiter RateLimiter
	mu                      sync.RWMutex
	config                  *Config
	credValidator              *CredentialValidator
	modelValidator             *ModelValidator
	messageExtractorRegistry   *MessageExtractorRegistry
	messageReconstructorRegistry *MessageReconstructorRegistry
	filters                    []*models.Filter
	authService             *auth.AuthService
	mcpServers              map[string]*MCPServerCache
	mcpServersMu            sync.RWMutex
	openAPICache            map[string]*OpenAPICache
	openAPICacheMu          sync.RWMutex
	responseHookManager     ResponseHookManager // REST-only response hooks

	// loopbackTransport is the shared connection pool for the /ai/ -> /llm/call/
	// loopback hop (see newInternalRoutingClient). Built once so keep-alive
	// connections are reused across requests instead of a fresh pool per call.
	loopbackTransport *http.Transport
	loopbackOnce      sync.Once

	// analyzers counts the background analytics goroutines spawned after a
	// response is written (see goAnalyze). They outlive the request, so anything
	// that tears the proxy or the analytics handler down waits on it.
	analyzers sync.WaitGroup

	// usageCtx is the context usage no request carries is recorded on: a
	// native resource settled by the reconciler or by a later download
	// (recordAsyncUsage). nil means context.Background(), which records into
	// the global analytics handler; tests scope it to their own recorder
	// (analytics.WithHandler).
	usageCtx context.Context

	// nativeCreates bounds the native creates in flight (native_create.go).
	nativeCreatesOnce sync.Once
	nativeCreates     chan struct{}

	// logOnlyBudgets records the hits of budgets in log-only mode.
	logOnlyBudgets logOnlyBudgets
}

type Config struct {
	Port int

	// TLSEnabled reports that the listener this proxy is served from terminates
	// TLS. The /ai/ and unified-router handlers re-enter the gateway with a
	// loopback HTTP call to /llm/call/{slug} on Port (see getInternalLLMBaseURL);
	// that hop must speak HTTPS when the listener does, otherwise the server
	// rejects it with "client sent an HTTP request to an HTTPS server" and every
	// OpenAI-compatible request fails. The loopback connects to 127.0.0.1 and the
	// serving certificate is issued for the public hostname, so it does not
	// verify the certificate: it is talking to its own process.
	TLSEnabled bool

	// LLMTimeout is the timeout for upstream LLM HTTP requests that are not
	// streamed. Defaults to 5 minutes if zero, suitable for long-running agentic
	// workloads.
	LLMTimeout time.Duration

	// StreamIdleTimeout ends a stream whose vendor sends nothing for that long,
	// its response headers included; StreamMaxDuration ends one that is still
	// going after that long. Zero values use DefaultStreamIdleTimeout and
	// DefaultStreamMaxDuration.
	StreamIdleTimeout time.Duration
	StreamMaxDuration time.Duration

	// Server timeouts for the standalone proxy HTTP server (used by proxy.Start()).
	// When the proxy is mounted into another server, only ServerWriteTimeout is
	// used: it limits how long a client of an LLM route may take to receive what
	// is sent (see limitSending). Set it to that server's WriteTimeout.
	// Zero values use defaults: ReadTimeout=5m, WriteTimeout=10m, IdleTimeout=5m.
	ServerReadTimeout  time.Duration
	ServerWriteTimeout time.Duration
	ServerIdleTimeout  time.Duration

	// DebugHTTPProxy logs every request the standalone proxy server
	// receives. DEBUG_HTTP_PROXY=true also turns it on.
	DebugHTTPProxy bool

	// Datasource endpoint limits (zero values use defaults)
	DatasourceMaxBodyBytes   int64 // Max request body size in bytes (default: 1MB)
	DatasourceMaxResults     int   // Max documents returned per query (default: 100)
	DatasourceMaxEmbedTexts  int   // Max texts per embedding request (default: 100)

	// UnifiedRouterBasePath is where the OpenRouter-style single-endpoint ingress
	// is mounted: "{base}/chat/completions", "{base}/completions" and "{base}/models".
	// Empty uses DefaultUnifiedRouterBasePath ("/v1").
	//
	// This exists because the proxy is embedded in host gateways (e.g. Tyk's API
	// Gateway) that already own "/v1" or mount the proxy under their own prefix.
	// The value is normalized by NormalizeUnifiedRouterBasePath; the base path of
	// the internal per-route shims (/ai/{slug}/v1/...) is unaffected by it.
	UnifiedRouterBasePath string

	// DisableUnifiedRouter removes the unified ingress entirely: no base-path
	// interception and no {base}/models route, so those paths fall through to the
	// normal authenticated router (404). Per-route endpoints (/ai/, /llm/,
	// /anthropic/) are unaffected. Hosts that expose their own single endpoint,
	// or that must not have the proxy claim a shared path prefix, set this.
	DisableUnifiedRouter bool

	// ServerTiming adds a Server-Timing header and trailer to LLM responses that
	// split each request into gateway time and upstream time (see
	// server_timing.go). Off by default; meant for benchmarking and diagnosis.
	ServerTiming bool

	// NativePublicURL is the absolute public base URL clients reach this
	// gateway at (Studio's PROXY_URL, the edge's GATEWAY_PUBLIC_URL). Native
	// API extensions use it for the gateway URLs they hand out, such as an
	// Anthropic batch's results_url. Empty: those URLs are root-relative.
	// The request's Host and forwarding headers are never used instead.
	NativePublicURL string

	// MaxRequestBodyBytes caps every request body the gateway reads
	// (PROXY_MAX_REQUEST_BODY_BYTES); a larger body is refused with 413.
	// Native operations keep their own caps (NativeMaxBodyBytes). Zero:
	// DefaultMaxRequestBodyBytes (64 MiB).
	MaxRequestBodyBytes int64

	// MaxResponseBytes is the most the gateway keeps in memory of one answer
	// (GATEWAY_MAX_RESPONSE_SIZE). A longer one still reaches the client whole,
	// unless the gateway must hold it: a stream whose text the response filters
	// or a bridge need ends as cut off, and a buffered answer that a response
	// plugin or filter has to read is refused with 400. Zero:
	// DefaultMaxResponseBytes (50 MiB).
	MaxResponseBytes int64

	// StripClientHeaders names client headers, in addition to the built-in
	// denylist, that are never forwarded to an LLM vendor
	// (PROXY_STRIP_CLIENT_HEADERS). A trailing "*" names a prefix.
	StripClientHeaders []string

	// NativeMaxBodyBytes caps the body of a native create (an Anthropic
	// message batch). Zero: 64 MiB. Larger values are capped at 256 MiB.
	NativeMaxBodyBytes int64
	// NativeMaxConcurrentCreates bounds the native creates in flight on this
	// gateway; their bodies are held in memory while admitted. Zero: 4.
	NativeMaxConcurrentCreates int
	// NativeMaxFilteredItems caps the items of a native create when the LLM
	// has request filters, each of which runs on every item. Zero: 10000.
	NativeMaxFilteredItems int
	// NativeMaxGuardrailCalls caps the remote guardrail provider calls one
	// native create makes across its items; spending it refuses the create.
	// Cached verdicts and local providers do not count. Zero: 10000.
	NativeMaxGuardrailCalls int
	// NativeMaxInProgressPerApp caps the batches an App may have in progress
	// on one LLM, as this node's ledger counts them. Zero: no cap.
	NativeMaxInProgressPerApp int

	// Native resource reconciler (native_reconciler.go); zero keeps each
	// default. NativeReconcileInterval is how often it looks for due ledger
	// rows (30s), NativeReconcileBatch the rows one pass takes (50),
	// NativeReconcileWorkers the rows reconciled at once (4),
	// NativePollInterval the wait before polling an unfinished batch again
	// (2m) and NativePollMaxBackoff the cap of the doubling wait after failed
	// polls (30m; never below NativePollInterval).
	NativeReconcileInterval time.Duration
	NativeReconcileBatch    int
	NativeReconcileWorkers  int
	NativePollInterval      time.Duration
	NativePollMaxBackoff    time.Duration

	// VendorEndUserKey keys the vendor end-user field of LLMs that have it
	// on (models.LLM.VendorEndUserID): Studio's MICROGATEWAY_ENCRYPTION_KEY,
	// a Microgateway's ENCRYPTION_KEY, so hub and edges send the same value.
	// Empty or under 14 bytes: no value is sent (vendor_end_user.go).
	VendorEndUserKey string

	// SignInTokensOnLLMRoutes serves a coding agent's sign-in token (an
	// OAuth token with scope llm and a sign-in binding, znqr.32) on LLM
	// and bridge routes, for the App it was approved for, and a token issued
	// for a Workload Authorization Grant (TAS-154) for its agent. Only the
	// Microgateway sets it (znqr.33); Studio's embedded gateway refuses
	// every OAuth token there.
	SignInTokensOnLLMRoutes bool
}

// unifiedRouterBasePath returns the normalized ingress base path, or "" when the
// unified router is disabled. A nil config means defaults, like the other config
// accessors here — only DisableUnifiedRouter turns the ingress off.
func (c *Config) unifiedRouterBasePath() string {
	if c == nil {
		return DefaultUnifiedRouterBasePath
	}
	if c.DisableUnifiedRouter {
		return ""
	}
	return NormalizeUnifiedRouterBasePath(c.UnifiedRouterBasePath)
}

func (c *Config) llmTimeout() time.Duration {
	if c != nil && c.LLMTimeout > 0 {
		return c.LLMTimeout
	}
	return 5 * time.Minute
}

// upstreamTransportStatus is the status for a vendor call that failed before
// any response arrived: 504 when it timed out, else 502 (connection refused or
// reset, EOF). Both are the upstream's failure, not the gateway's, so they are
// never 500; this matches what httputil.ReverseProxy returns on the REST path.
func upstreamTransportStatus(err error) int {
	var te interface{ Timeout() bool }
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &te) && te.Timeout()) {
		return http.StatusGatewayTimeout
	}
	return http.StatusBadGateway
}

// upstreamErrorMessage is message, followed by the outbound network policy's
// reason when err is its refusal (netguard.Refusal). The reason names the
// setting to change, and the /ai/ bridges relay only the message of the
// inner hop's 5xx, never its error detail (parseLoopbackError), so without
// this a blocked upstream reached the caller as a bare 502 (w4e.4).
func upstreamErrorMessage(message string, err error) string {
	if reason, ok := netguard.Refusal(err); ok {
		return message + ": " + reason
	}
	return message
}

// sanitizeTransportErr returns err with the query string of the URL a
// *url.Error carries (http.Client.Do wraps every transport failure in one)
// removed from its text, for logs, analytics and any error text a client
// sees. A vendor credential or a client's own key can sit in that query
// (C-H3, C-L1). The result still unwraps to err, so errors.Is/As (timeouts,
// netguard refusals) see through it.
func sanitizeTransportErr(err error) error {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err
	}
	i := strings.IndexAny(ue.URL, "?#")
	if i < 0 {
		return err
	}
	return &sanitizedErr{msg: strings.ReplaceAll(err.Error(), ue.URL, ue.URL[:i]), err: err}
}

// neverFollowRedirects is the CheckRedirect of the vendor stream clients:
// the redirect response itself is returned.
func neverFollowRedirects(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// sanitizedErr is an error whose text has been redacted (sanitizeTransportErr).
type sanitizedErr struct {
	msg string
	err error
}

func (e *sanitizedErr) Error() string { return e.msg }
func (e *sanitizedErr) Unwrap() error { return e.err }

// loopbackAwareTransportStatus is upstreamTransportStatus for a request that
// may be the /ai/ loopback hop. Over the loopback, whatever ended the outer
// attempt reaches the inner hop as context.Canceled: the outer attempt's
// deadline (the outer hop answers its client 504, and the inner hop's row
// says the same instead of 502), or the outer client leaving (502, as a
// client that leaves /llm/ directly). The outer hop's deadline
// (hdrInternalDeadline) tells the two apart.
func loopbackAwareTransportStatus(r *http.Request, err error) int {
	if errors.Is(err, context.Canceled) && IsInternalHop(r) && outerDeadlinePassed(r) {
		return http.StatusGatewayTimeout
	}
	return upstreamTransportStatus(err)
}

// upstreamFailureBody is the analytics body for a vendor call that failed
// before any response arrived.
func upstreamFailureBody(status int, err error) []byte {
	body, _ := json.Marshal(map[string]interface{}{"error": map[string]interface{}{
		"message": "failed to make upstream request: " + sanitizeTransportErr(err).Error(),
		"type":    oaiErrorType(status),
	}})
	return body
}

// newServer is the standalone server Start runs handler on.
func (p *Proxy) newServer(handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              fmt.Sprintf(":%d", p.config.Port),
		Handler:           handler,
		ReadHeaderTimeout: ReadHeaderTimeout(p.config.serverReadTimeout()),
		ReadTimeout:       p.config.serverReadTimeout(),
		WriteTimeout:      p.config.serverWriteTimeout(),
		IdleTimeout:       p.config.serverIdleTimeout(),
	}
}

func (c *Config) stripClientHeaders() []string {
	if c == nil {
		return nil
	}
	return c.StripClientHeaders
}

func (c *Config) vendorEndUserKey() string {
	if c == nil {
		return ""
	}
	return c.VendorEndUserKey
}

func (c *Config) serverReadTimeout() time.Duration {
	if c != nil && c.ServerReadTimeout > 0 {
		return c.ServerReadTimeout
	}
	return 300 * time.Second
}

func (c *Config) serverWriteTimeout() time.Duration {
	if c != nil && c.ServerWriteTimeout > 0 {
		return c.ServerWriteTimeout
	}
	return 600 * time.Second
}

func (c *Config) serverIdleTimeout() time.Duration {
	if c != nil && c.ServerIdleTimeout > 0 {
		return c.ServerIdleTimeout
	}
	return 300 * time.Second
}

// New creates a new Proxy instance using the unified services interface.
// This is the new interface-based constructor that supports flexible backends.
func New(gatewayService services.ServiceInterface, budgetService services.BudgetServiceInterface, cfg *Config) *Proxy {
	p := &Proxy{
		gatewayService:      gatewayService,
		budgetService:       budgetService,
		llms:                make(map[string]*models.LLM),
		llmsByID:            make(map[uint]*models.LLM),
		failoverToken:       newFailoverToken(),
		datasources:         make(map[string]*models.Datasource),
		config:              cfg,
		strippedHeaders:     newHeaderMatcher(defaultStrippedClientHeaders, cfg.stripClientHeaders()),
		endUser:             newEndUserHasher(cfg.vendorEndUserKey()),
		filters:             make([]*models.Filter, 0),
		mcpServers:          make(map[string]*MCPServerCache),
		openAPICache:        make(map[string]*OpenAPICache),
		responseHookManager: NewDefaultResponseHookManager(), // Initialize REST-only response hooks
	}

	val := NewCredentialValidator(gatewayService, p)
	val.signInTokensOnLLMRoutes = cfg != nil && cfg.SignInTokensOnLLMRoutes
	val.RegisterValidator(strings.ToLower(string(models.OPENAI)), OpenAIValidator)
	val.RegisterValidator(strings.ToLower(string(models.ANTHROPIC)), AnthropicValidator)
	val.RegisterValidator(strings.ToLower(string(models.GOOGLEAI)), GoogleAIValidator)
	val.RegisterValidator(strings.ToLower(string(models.VERTEX)), VertexValidator)
	val.RegisterValidator(strings.ToLower(string(models.HUGGINGFACE)), HuggingFaceValidator)
	val.RegisterValidator(strings.ToLower(string(models.OLLAMA)), OpenAIValidator)
	val.RegisterValidator(strings.ToLower(string(models.BEDROCK)), BedrockValidator)
	val.RegisterValidator(strings.ToLower(string(models.MOCK_VENDOR)), MockValidator)
	val.RegisterValidator(strings.ToLower(string(models.SYSTEMONE)), OpenAIValidator)
	val.RegisterValidator("dummy", DummyValidator)
	p.credValidator = val

	modelVal := NewModelValidator(nil)
	modelVal.RegisterExtractor(strings.ToLower(string(models.OPENAI)), OpenAIModelExtractor)
	modelVal.RegisterExtractor(strings.ToLower(string(models.ANTHROPIC)), AnthropicModelExtractor)
	modelVal.RegisterExtractor(strings.ToLower(string(models.GOOGLEAI)), GoogleAIModelExtractor)
	modelVal.RegisterExtractor(strings.ToLower(string(models.VERTEX)), VertexModelExtractor)
	modelVal.RegisterExtractor(strings.ToLower(string(models.HUGGINGFACE)), HuggingFaceModelExtractor)
	modelVal.RegisterExtractor(strings.ToLower(string(models.OLLAMA)), OpenAIModelExtractor)
	modelVal.RegisterExtractor(strings.ToLower(string(models.BEDROCK)), BedrockModelExtractor)
	modelVal.RegisterExtractor(strings.ToLower(string(models.MOCK_VENDOR)), OpenAIModelExtractor)
	modelVal.RegisterExtractor(strings.ToLower(string(models.SYSTEMONE)), OpenAIModelExtractor)
	p.modelValidator = modelVal

	// Initialize message extractor registry for filter scripts
	messageExtractorRegistry := NewMessageExtractorRegistry()
	messageExtractorRegistry.Register(&OpenAIMessageExtractor{})
	messageExtractorRegistry.Register(&AnthropicMessageExtractor{})
	messageExtractorRegistry.Register(&GoogleAIMessageExtractor{})
	messageExtractorRegistry.Register(&VertexMessageExtractor{})
	messageExtractorRegistry.Register(&OllamaMessageExtractor{})
	messageExtractorRegistry.Register(&OpenAIDecisionsMessageExtractor{})
	messageExtractorRegistry.Register(&SystemOneMessageExtractor{})
	messageExtractorRegistry.Register(&OpenAIResponsesMessageExtractor{})
	messageExtractorRegistry.Register(&OpenAIInputMessageExtractor{})
	p.messageExtractorRegistry = messageExtractorRegistry

	// Initialize message reconstructor registry for message modification
	messageReconstructorRegistry := NewMessageReconstructorRegistry()
	messageReconstructorRegistry.Register(&OpenAIMessageReconstructor{})
	messageReconstructorRegistry.Register(&AnthropicMessageReconstructor{})
	messageReconstructorRegistry.Register(&GoogleAIMessageReconstructor{})
	messageReconstructorRegistry.Register(&VertexMessageReconstructor{})
	messageReconstructorRegistry.Register(&OllamaMessageReconstructor{})
	messageReconstructorRegistry.Register(&OpenAIDecisionsMessageReconstructor{})
	messageReconstructorRegistry.Register(&SystemOneMessageReconstructor{})
	messageReconstructorRegistry.Register(&OpenAIResponsesMessageReconstructor{})
	messageReconstructorRegistry.Register(&OpenAIInputMessageReconstructor{})
	p.messageReconstructorRegistry = messageReconstructorRegistry

	return p
}

// NewProxy creates a new Proxy instance using the existing concrete services.
// This is the legacy constructor that maintains backward compatibility.
func NewProxy(service *services.Service, cfg *Config, budgetService services.BudgetServiceInterface) *Proxy {
	// Use the new unified interface constructor
	return New(service, budgetService, cfg)
}

func (p *Proxy) Start() error {
	if err := p.loadResources(); err != nil {
		return fmt.Errorf("failed to load resources: %w", err)
	}
	// Handler, so the gateway Studio serves on PROXY_PORT answers and records
	// request ids like one that mounts Handler.
	handler := p.Handler()

	debugHTTPProxy := p.config.DebugHTTPProxy || os.Getenv("DEBUG_HTTP_PROXY") == "true"
	if debugHTTPProxy {
		originalHandler := handler
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			logPath := false
			if strings.HasPrefix(r.URL.Path, "/llm/") || strings.HasPrefix(r.URL.Path, "/tools/") || strings.HasPrefix(r.URL.Path, "/datasource/") || strings.HasPrefix(r.URL.Path, "/.well-known/") || strings.HasPrefix(r.URL.Path, "/ai/") {
				logPath = true
			}
			if logPath {
				fmt.Printf("\n[DEBUG PROXY] Incoming Request to AI Proxy Server (:%d)\n", p.config.Port)
				fmt.Printf("[DEBUG PROXY] Method: %v | Path: %v\n", r.Method, r.URL.Path)
				if r.Body != nil {
					bodyBytes, _ := readBodyWithoutConsuming(r) // Assuming readBodyWithoutConsuming is defined
					if bodyBytes != nil {
						fmt.Printf("[DEBUG PROXY] Request Body: %s\n", string(bodyBytes))
					}
				}
			}
			originalHandler.ServeHTTP(w, r)
		})
	}

	server := p.newServer(handler)
	p.serverMu.Lock()
	if p.stopped {
		p.serverMu.Unlock()
		return http.ErrServerClosed
	}
	p.server = server
	p.serverMu.Unlock()
	logger.Infof("Starting proxy server on port %d", p.config.Port)
	return server.ListenAndServe()
}

type loggingResponseWriter struct { // Kept for debug middleware, if used.
	http.ResponseWriter
	statusCode int
}

func (w *loggingResponseWriter) WriteHeader(code int) {
	w.statusCode = code
	w.ResponseWriter.WriteHeader(code)
}

// Stop shuts down the server Start is running. Called before Start has begun
// listening, it makes Start return http.ErrServerClosed instead.
func (p *Proxy) Stop(ctx context.Context) error {
	p.serverMu.Lock()
	p.stopped = true
	server := p.server
	p.serverMu.Unlock()
	if server == nil {
		p.logOnlyBudgets.flush()
		DrainShadowGuardrails(ctx)
		return nil
	}
	err := server.Shutdown(ctx)
	p.logOnlyBudgets.flush()
	DrainShadowGuardrails(ctx)
	return err
}

// shadowDrainLimit bounds how long a shutdown waits for shadow guardrail
// evaluations still queued: they never hold up traffic, so they must not
// hold up a shutdown either.
const shadowDrainLimit = 5 * time.Second

// DrainShadowGuardrails waits, at most shadowDrainLimit and no longer than
// ctx allows, for the shadow guardrail evaluations still queued, so their
// compliance events are recorded before the analytics recorder stops.
func DrainShadowGuardrails(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, shadowDrainLimit)
	defer cancel()
	scripting.DrainShadowGuardrails(ctx)
}

func (p *Proxy) Reload() error {
	logger.Debug("proxy reloading resources")
	return p.loadResources()
}

// Handler returns the HTTP handler for the proxy, allowing it to be used
// with existing HTTP servers instead of starting its own server
func (p *Proxy) Handler() http.Handler {
	return withRequestID(fixDoubleSlash(p.limitRequestBody(p.signInIngress(p.createHandler()))))
}

func (p *Proxy) loadResources() error {
	llms, err := p.gatewayService.GetActiveLLMs()
	if err != nil {
		return fmt.Errorf("failed to get LLMs: %w", err)
	}
	datasources, err := p.gatewayService.GetActiveDatasources()
	if err != nil {
		return fmt.Errorf("failed to get datasources: %w", err)
	}
	newLLMs := make(map[string]*models.LLM)
	newLLMsByID := make(map[uint]*models.LLM)
	for i := range llms {
		llm := llms[i]
		newLLMs[slug.Make(llm.Name)] = &llm
		newLLMsByID[llm.ID] = &llm
	}
	newDatasources := make(map[string]*models.Datasource)
	for i := range datasources {
		ds := datasources[i]
		newDatasources[slug.Make(ds.Name)] = &ds
	}
	p.mu.Lock()
	p.llms = newLLMs
	p.llmsByID = newLLMsByID
	p.datasources = newDatasources
	p.mu.Unlock()
	return nil
}

func fixDoubleSlash(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cleanPath := r.URL.Path
		for strings.Contains(cleanPath, "//") {
			cleanPath = strings.ReplaceAll(cleanPath, "//", "/")
		}
		r.URL.Path = cleanPath
		next.ServeHTTP(w, r)
	})
}

// UnifiedRouterBasePath reports where the OpenRouter-style unified ingress is
// mounted on this proxy's handler ("/v1" by default), or "" when it is disabled.
// Hosts that mount Handler() behind their own router use this to forward exactly
// the prefix the proxy claims, instead of hardcoding "/v1".
func (p *Proxy) UnifiedRouterBasePath() string {
	return p.config.unifiedRouterBasePath()
}

func (p *Proxy) createHandler() http.Handler {
	// Main router for authenticated routes
	r := mux.NewRouter()
	r.HandleFunc("/.well-known/oauth-protected-resource", p.handleOAuthProtectedResourceMetadata).Methods("GET", "OPTIONS")
	// Native API extensions (native_dispatch.go): claims only the methods and
	// paths a vendor declares, so it must precede the legacy /llm routes; any
	// other request falls through to them unchanged.
	r.Path("/llm/{mode:rest|stream|call}/{llmSlug}/{rest:.*}").MatcherFunc(p.nativeMatch).HandlerFunc(p.handleNative)
	r.HandleFunc("/llm/rest/{llmSlug}/{rest:.*}", p.handleLLMRequest).Methods("POST").Handler(p.modelValidationMiddleware(http.HandlerFunc(p.handleLLMRequest)))
	r.HandleFunc("/llm/stream/{llmSlug}/{rest:.*}", p.handleStreamingLLMRequest).Methods("POST").Handler(p.modelValidationMiddleware(http.HandlerFunc(p.handleStreamingLLMRequest)))
	// Unified endpoint that automatically detects streaming vs non-streaming based on request
	r.HandleFunc("/llm/call/{llmSlug}/{rest:.*}", p.handleUnifiedLLMRequest).Methods("POST").Handler(
		p.vertexGeminiPathMiddleware(
			p.streamDetectionMiddleware(
				p.modelValidationMiddleware(
					http.HandlerFunc(p.handleUnifiedLLMRequest)))))

	r.HandleFunc("/datasource/{dsSlug}", p.handleDatasourceRequest).Methods("POST")
	r.HandleFunc("/datasource/{dsSlug}/vector", p.handleDatasourceVectorSearch).Methods("POST")
	r.HandleFunc("/datasource/{dsSlug}/metadata", p.handleDatasourceMetadataQuery).Methods("POST")
	r.HandleFunc("/datasource/{dsSlug}/embeddings", p.handleDatasourceGenerateEmbedding).Methods("POST")
	r.HandleFunc("/tools/{toolSlug}", p.handleToolRequest).Methods("GET", "POST", "PUT", "DELETE")
	r.HandleFunc("/tools/{toolSlug}/mcp", p.handleMCPToolStreamable).Methods("POST")
	r.HandleFunc("/tools/{toolSlug}/mcp/sse", p.handleMCPToolSSE).Methods("GET")
	r.HandleFunc("/tools/{toolSlug}/mcp/message", p.handleMCPToolMessage).Methods("POST")

	// Wrap authenticated routes with credential validator
	authenticatedHandler := p.credValidator.Middleware(r)

	// OpenAI-compatible translation endpoints: PURE BRIDGE HANDLERS that route
	// internally through /llm/call/, where the plugins, budget and filters run,
	// for every vendor (Bedrock's through its SDK client). Auth runs here too:
	// it is the caller's credential, and the inner hop takes it as a hand-off.
	aiRouter := mux.NewRouter()
	aiRouter.HandleFunc("/ai/{routeId}/v1/chat/completions", p.CreateChatCompletionHandler).Methods("POST")
	aiRouter.HandleFunc("/ai/{routeId}/v1/completions", p.CreateCompletionHandler).Methods("POST")
	// Decision models (OpenAI Decisions schema), translated per vendor.
	aiRouter.HandleFunc("/ai/{routeId}/v1/decisions", p.CreateDecisionHandler).Methods("POST")
	// Unified router model discovery: behind the same credential middleware, and
	// scoped to the authenticated app's LLM associations by the handler. Registered
	// only when the unified ingress is enabled, and at its configured base path.
	unifiedBasePath := p.config.unifiedRouterBasePath()
	if unifiedBasePath != "" {
		aiRouter.HandleFunc(unifiedBasePath+"/models", p.handleUnifiedListModels).Methods("GET")
	}
	authenticatedAIHandler := p.credValidator.Middleware(aiRouter)

	// Anthropic Messages bridge: lets Claude Code (native Anthropic Messages API) drive
	// Bedrock-backed LLMs. Like /ai/, it authenticates here and loops back through
	// /llm/call/ for the rest.
	anthropicRouter := mux.NewRouter()
	anthropicRouter.HandleFunc("/anthropic/{routeId}/v1/messages", p.handleAnthropicMessagesEntry).Methods("POST")
	anthropicRouter.HandleFunc("/anthropic/{routeId}/v1/models", p.handleAnthropicListModels).Methods("GET")
	authenticatedAnthropicHandler := p.credValidator.Middleware(anthropicRouter)

	// Unified router: OpenRouter-style ingress (default /v1/...) that rewrites a
	// "vendor/model" model string to /ai/{slug}/v1/... BEFORE auth, so the
	// existing /ai/ chain runs unchanged. Route resolution happens downstream,
	// after authentication (see NewUnifiedRouterHandler). The base path is
	// configurable, and the whole ingress optional, for embedding in host
	// gateways that own the path space.
	var unifiedRouterHandler http.Handler
	unifiedPathPrefix := ""
	if unifiedBasePath != "" {
		unifiedRouterHandler = NewUnifiedRouterHandler(authenticatedAIHandler, unifiedBasePath)
		unifiedPathPrefix = unifiedBasePath + "/"
	}

	// Combine routers: all go through auth, but /ai/ and /anthropic/ routes are separated for routing
	combinedHandler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case strings.HasPrefix(req.URL.Path, "/ai/"):
			authenticatedAIHandler.ServeHTTP(w, req)
		case unifiedRouterHandler != nil && strings.HasPrefix(req.URL.Path, unifiedPathPrefix):
			unifiedRouterHandler.ServeHTTP(w, req)
		case strings.HasPrefix(req.URL.Path, "/anthropic/"):
			authenticatedAnthropicHandler.ServeHTTP(w, req)
		default:
			authenticatedHandler.ServeHTTP(w, req)
		}
	})

	// Middleware chain (innermost to outermost):
	// 1. combinedHandler - Route /ai/ separately from authenticated routes
	// 2. toolCORSMiddleware - CORS + preflight for /tools/, ahead of auth
	// 3. cloudflareHeadersMiddleware - Add Cloudflare headers
	// 4. serverTimingMiddleware - Opt-in; outermost so it times the whole chain
	h := p.cloudflareHeadersMiddleware(toolCORSMiddleware(combinedHandler))
	if p.config != nil && p.config.ServerTiming {
		h = serverTimingMiddleware(h)
	}
	return p.limitSending(requestStartMiddleware(h, unifiedPathPrefix), unifiedPathPrefix)
}

// requestStartMiddleware notes when the request arrived, so the analytics
// recorded for it carry its latency (total_time_ms), and binds the analytics
// handler current at that moment to the request (analytics.BindHandler). On
// a proxy hop path it also puts the request's streamTiming on the context
// (TAS-135), finished when the chain returns. On the /ai/ loopback the inner
// hop notes its own start; its chat record takes the caller's end-to-end
// latency and landmarks from the outer hop it links (stampChatTimings).
//
// With agent tracing on it also gives the request its gateway span id and
// capture recorder (beginRequestCapture), finished when the request ends.
// Then it opens the hop span on the paths whose handler adopts it, or
// extracts the inbound trace context elsewhere (beginHop), so authentication
// already runs in the request's trace. unifiedPrefix is the unified router's
// path prefix, "" when it is off.
func requestStartMiddleware(next http.Handler, unifiedPrefix string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, rec := beginRequestCapture(r)
		r, hop := beginHop(r, unifiedPrefix)
		var sw *captureStatusWriter
		if rec != nil || hop != nil {
			sw = &captureStatusWriter{ResponseWriter: w}
			w = sw
		}
		defer func() {
			if sw != nil {
				finishHop(hop, sw.status)
			}
			if rec != nil {
				finishCapture(rec, r, sw.status)
			}
			rec.Finish()
		}()
		// Bind the analytics handler now: the analysis of this request runs
		// after the response (goAnalyze), and must record into the handler
		// that was current when the request arrived.
		start := time.Now()
		ctx := r.Context()
		// A proxy hop's landmarks and gateway phases (TAS-135) share its
		// start: auth, the handlers and the upstream transport record on
		// the timing put here (or one a host already started).
		if isHopPath(r.URL.Path, unifiedPrefix) {
			timing := streamTimingOn(ctx, start)
			start = timing.start
			ctx = withStreamTiming(ctx, timing)
			defer func() { timing.finish(time.Now()) }()
		}
		ctx = analytics.BindHandler(analytics.WithRequestStart(ctx, start))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Header names the MCP StreamableHTTP transport relies on. A browser client
// sends the session id and negotiated protocol version on every request after
// initialize, and reads the session id off the initialize response, so both
// have to be allowed and the response one exposed. Last-Event-ID is how a
// resumed SSE stream says where it left off.
const (
	mcpCORSAllowHeaders  = corsutil.DefaultAllowHeaders + ", Mcp-Session-Id, MCP-Protocol-Version, Last-Event-ID"
	mcpCORSExposeHeaders = "Mcp-Session-Id, MCP-Protocol-Version, WWW-Authenticate, " + servedCORSExposeHeaders
	mcpCORSAllowMethods  = "GET, POST, DELETE, OPTIONS"
)

// toolCORSMiddleware makes the tool and MCP endpoints reachable from a browser.
//
// pkg/corsutil was applied to the OAuth and metadata handlers but never to
// /tools/{slug} or its MCP transports, and the preflight never reached a
// handler that could have added the headers: OPTIONS carries no credentials,
// so the credential middleware answered it with a 401 and no
// Access-Control-Allow-Origin. The effect was that MCP Inspector - the
// protocol's reference client, which talks to HTTP servers directly from the
// browser - could not connect at all. Running ahead of authentication is what
// the CORS preflight requires: it is an unauthenticated probe by design.
func toolCORSMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/tools/") {
			next.ServeHTTP(w, r)
			return
		}

		corsutil.SetCORSHeadersFor(w.Header(), r.Header.Get("Origin"),
			mcpCORSAllowMethods, mcpCORSAllowHeaders, mcpCORSExposeHeaders)

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// budgetDenial maps a CheckBudget error to a response. A budget decision is
// a 403 with exceededMsg; a check that could not run
// (services.ErrBudgetCheckUnavailable) still refuses the request, as a 503,
// so the client is not told a budget is spent when it is not.
func budgetDenial(err error, exceededMsg string) (int, string) {
	if errors.Is(err, services.ErrBudgetCheckUnavailable) {
		return http.StatusServiceUnavailable, "Budget check unavailable, retry shortly"
	}
	// An App the edge no longer has (a config push removed it while its token
	// was still cached) is refused as the credential check refuses it.
	if errors.Is(err, services.ErrAppInactive) {
		return http.StatusForbidden, services.AppInactiveMessage
	}
	return http.StatusForbidden, exceededMsg
}

// upstreamGuardedTransport is the shared transport for all upstream LLM
// requests. Its dialer enforces the internal-network policy on the exact IP
// being connected (post-DNS), so a DNS answer that changes between validation
// and connection cannot bypass the SSRF protection. Shared so connection
// pooling behaves like the default transport it replaces.
var upstreamGuardedTransport = netguard.PooledByExemption(func(e netguard.Exemption) http.RoundTripper {
	return newUpstreamTransport(e)
})

// upstreamTransport is what upstream requests are sent through: the guarded
// pool wrapped in timedTransport, a passthrough unless Server-Timing is on for
// the request.
var upstreamTransport http.RoundTripper = &timedTransport{base: upstreamGuardedTransport}

// Idle connection limits for the upstream and loopback pools. The default
// transport keeps 2 idle connections per host, so a gateway with more than
// two requests in flight to one vendor closed connections as requests
// finished and opened new ones (TCP plus TLS, a round trip or more each) for
// the next. LLM traffic concentrates on a handful of hosts, so the per-host
// limit is set close to the total.
const (
	upstreamMaxIdleConns        = 1024
	upstreamMaxIdleConnsPerHost = 512
)

// llmExemption is the LLM's "Allow internal host" exemption for its own
// upstream (netguard.ExemptionFor). The shared upstream transport reads it
// from the request context (netguard.Exemption.WithContext), so it covers
// every route to the LLM: /llm/, /ai/, /anthropic/, routers and native APIs.
func llmExemption(llm *models.LLM) netguard.Exemption {
	if llm == nil {
		return netguard.Exemption{}
	}
	return netguard.ExemptionFor(llm.AllowInternalHost, switches.UpstreamEndpoint(llm))
}

// newUpstreamTransport is the upstream pool for one exemption (an LLM's
// "Allow internal host" switch; the zero Exemption for every other LLM).
func newUpstreamTransport(e netguard.Exemption) *http.Transport {
	t := e.Transport()
	t.MaxIdleConns = upstreamMaxIdleConns
	t.MaxIdleConnsPerHost = upstreamMaxIdleConnsPerHost
	return t
}

func (p *Proxy) handleOAuthProtectedResourceMetadata(w http.ResponseWriter, r *http.Request) {
	// Apply CORS policy (wildcard unless CORS_ALLOWED_ORIGINS is configured)
	corsutil.SetCORSHeaders(w.Header(), r.Header.Get("Origin"), "GET, OPTIONS")

	// Handle preflight requests
	if r.Method == "OPTIONS" {
		w.WriteHeader(http.StatusOK)
		return
	}

	appConf := config.Get("")
	if appConf == nil {
		respondWithError(w, http.StatusInternalServerError, "Server configuration not loaded", nil, false)
		return
	}
	// RFC 9728 authorization_servers lists issuers, exactly as the
	// authorization server's metadata states them (Studio's issuer is
	// AUTH_SERVER_URL verbatim). Clients derive the metadata URL from the
	// issuer (RFC 8414 section 3); listing the metadata URL itself made them
	// append the well-known path a second time.
	if appConf.AuthServerURL == "" {
		respondWithError(w, http.StatusInternalServerError, "protected resource metadata is not configured: set AUTH_SERVER_URL", nil, false)
		return
	}

	// The resource comes from configuration only: never from the request's
	// Host or forwarding headers, which the caller chooses (TAS-91, C-M8).
	var resourceBaseURI string
	if appConf.ProxyOAuthMetadataURL != "" {
		if parsedMetaURL, err := url.Parse(appConf.ProxyOAuthMetadataURL); err == nil && parsedMetaURL.Scheme != "" && parsedMetaURL.Host != "" {
			resourceBaseURI = fmt.Sprintf("%s://%s", parsedMetaURL.Scheme, parsedMetaURL.Host)
		}
	}
	if resourceBaseURI == "" && appConf.ProxyURL != "" {
		if parsedProxyURL, err := url.Parse(appConf.ProxyURL); err == nil && parsedProxyURL.Scheme != "" && parsedProxyURL.Host != "" {
			resourceBaseURI = strings.TrimSuffix(appConf.ProxyURL, "/")
		}
	}
	if resourceBaseURI == "" {
		respondWithError(w, http.StatusInternalServerError, "protected resource metadata is not configured: set PROXY_URL", nil, false)
		return
	}

	metadata := map[string]interface{}{
		"resource": resourceBaseURI, "authorization_servers": []string{appConf.AuthServerURL},
		// Only scopes that are actually enforced are advertised. This used to claim
		// mcp_read and mcp_write, which no client ever requested, no token ever
		// carried and nothing ever checked - and it disagreed with the list the
		// authorization server advertises. Both now come from pkg/oauthscope.
		"scopes_supported": oauthscope.Resource, "bearer_methods_supported": []string{"auth_header"},
		"mcp_protocol_version": "1.0",
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(metadata)
}

func (p *Proxy) AddFilter(filter *models.Filter) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.filters = append(p.filters, filter)
}

func (p *Proxy) cloudflareHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Connection-specific headers are forbidden on HTTP/2 (RFC 9113 §8.2.2).
		// Go's HTTP/2 server drops Connection itself but lets Keep-Alive through,
		// and a strict client (curl ≥ 8.10) then aborts the whole response with
		// "Invalid HTTP header field was received" before reading the body.
		if r.ProtoMajor < 2 {
			w.Header().Set("Connection", "keep-alive")
			w.Header().Set("Keep-Alive", "timeout=300")
		}
		w.Header().Set("X-Accel-Buffering", "no")
		next.ServeHTTP(w, r)
	})
}

// hdrInternalHop is set by InternalRoutingTransport on the /ai/ -> /llm/call/
// loopback. The langchaingo drivers that make that call keep an upstream
// error's message only when the body is an OpenAI error envelope
// ({"error":{"message":...}}); with the pass-through's own ErrorResponse
// shape they drop it, so a request filter's block reason reached the caller
// on the Bedrock direct paths but was reduced to "unexpected status code:
// 400" for every other vendor.
const hdrInternalHop = "X-Tyk-Internal-Hop"

// respondPolicyBlock writes a request-filter block: the OpenAI envelope on
// the loopback hop so the outer /ai/ handler can relay the reason, the
// pass-through's ErrorResponse shape for direct callers.
func respondPolicyBlock(w http.ResponseWriter, r *http.Request, err error) {
	pb := policyBlockOf(err)
	if pb != nil && pb.Code != "" {
		w.Header().Set(hdrGuardrailReason, pb.Code)
	}
	if r.Header.Get(hdrInternalHop) != "" {
		respondWithOAIError(w, http.StatusBadRequest, "policy_violation", err, false)
		return
	}
	if pb == nil || pb.Code == "" {
		respondWithError(w, http.StatusBadRequest, err.Error(), err, false)
		return
	}
	log.Error().Ctx(r.Context()).
		Fields([]any{"client_message", err.Error(), "status", http.StatusBadRequest, "reason_code", pb.Code}).
		Msg("api client error")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(ErrorResponse{
		Status: http.StatusBadRequest, Message: err.Error(), Error: err.Error(),
		ReasonCode: pb.Code, Reason: pb.Reason, Filter: pb.Filter, RequestID: pb.RequestID,
	})
}

// respondWithError writes the pass-through's ErrorResponse. err is logged
// (its URL query redacted, sanitizeTransportErr) but never sent to the
// client: it can hold an upstream URL, internal addresses or a driver's
// detail (C-L1). What the client may know goes in message (e.g.
// upstreamErrorMessage's netguard reason).
func respondWithError(w http.ResponseWriter, status int, message string, err error, wwwAuthenticate bool) {
	if err != nil {
		err = sanitizeTransportErr(err)
	}
	slog.Error("api client error", "message", message, "status", status, "error", err)
	writeErrorResponse(w, ErrorResponse{Status: status, Message: message}, wwwAuthenticate)
}

func writeErrorResponse(w http.ResponseWriter, response ErrorResponse, wwwAuthenticate bool) {
	status := response.Status
	w.Header().Set("Content-Type", "application/json")
	if status == http.StatusUnauthorized && wwwAuthenticate {
		w.Header().Set("WWW-Authenticate", bearerChallenge())
	}
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(response)
}

// bearerChallenge is the WWW-Authenticate value of the gateway's 401s: where
// an MCP client finds the authorization server, when that is configured.
func bearerChallenge() string {
	if metadataURL := config.Get("").ProxyOAuthMetadataURL; metadataURL != "" {
		return fmt.Sprintf("Bearer realm=\"MCPResources\", resource_metadata=\"%s\"", metadataURL)
	}
	return `Bearer realm="MCPResources"`
}

// respondWithOAIError writes an OpenAI-shaped error envelope.
//
// type and code are derived from the status rather than left blank: OpenAI's
// contract requires a non-empty type, SDKs branch on it, and code is a string
// there — we were emitting "type":"" and a numeric code, so neither field
// matched anything a client tests for.
func respondWithOAIError(w http.ResponseWriter, status int, message string, err error, wwwAuthenticate bool) {
	httpStatusText := http.StatusText(status)
	// Assuming APIError and OAIErrorResponse are defined in oai_error.go
	apiError := &APIError{
		Code:           oaiErrorCode(status),
		Message:        message,
		Type:           oaiErrorType(status),
		HTTPStatus:     httpStatusText,
		HTTPStatusCode: status,
	}
	if err != nil {
		apiError.Message = fmt.Sprintf("[ERROR] msg: %s err: %s", message, sanitizeTransportErr(err).Error())
	}
	response := OAIErrorResponse{Error: apiError}
	w.Header().Set("Content-Type", "application/json")
	if status == http.StatusUnauthorized && wwwAuthenticate {
		w.Header().Set("WWW-Authenticate", bearerChallenge())
	}
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(response)
}

// respondRelayingOAIError is respondWithOAIError for an error that came back
// from another hop. When err quotes an OpenAI envelope (the loopback hop's
// own policy_violation, or a vendor refusal it passed through) that envelope
// is written at status as it is, so the caller sees the original message,
// type and code once, not nested inside "failed to generate content" and the
// driver's "API returned unexpected status code" text. Anything else keeps
// the usual wrapper.
func respondRelayingOAIError(w http.ResponseWriter, status int, message string, err error) {
	inner, ok := innerOAIError(err)
	if !ok {
		respondWithOAIError(w, status, message, err, false)
		return
	}
	if inner.Type == "" {
		inner.Type = oaiErrorType(status)
	}
	if inner.Code == nil || inner.Code == "" {
		inner.Code = oaiErrorCode(status)
	}
	inner.HTTPStatus = http.StatusText(status)
	inner.HTTPStatusCode = status
	slog.Error("api client error", "message", inner.Message, "status", status)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(OAIErrorResponse{Error: inner})
}

func (p *Proxy) handleLLMRequest(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	llmSlug := vars["llmSlug"]
	p.mu.RLock()
	llm, ok := p.llms[llmSlug]
	p.mu.RUnlock()
	if !ok {
		respondWithError(w, http.StatusNotFound, fmt.Sprintf("[rest] LLM not found: %s", llmSlug), nil, false)
		return
	}
	llm, logOnly := splitResponseFilters(llm)
	if hasTraversalSegment(r.URL.Path) {
		respondWithError(w, http.StatusBadRequest, "invalid request path", nil, false)
		return
	}
	// A streamed answer on the REST path would be buffered whole and its
	// text never read (response filters fail open on an SSE body). With
	// response filters attached, a stream goes to the streaming handler, as
	// /llm/call sends it, so it streams and is filtered; one the gateway
	// cannot read as a stream is refused rather than passed unfiltered.
	if p.hasResponseFilters(llm) {
		if bedrockInvokeStream(r.URL.Path) {
			respondWithError(w, http.StatusBadRequest, "Bedrock invoke-with-response-stream cannot be screened by this LLM's response filters; use converse-stream", nil, false)
			return
		}
		if streaming, err := switches.DetectStreamingIntent(llm.Vendor, r); err == nil && streaming {
			r = r.Clone(r.Context())
			rewriteLLMPathPrefix(r.URL, fmt.Sprintf("/llm/rest/%s", llmSlug), fmt.Sprintf("/llm/stream/%s", llmSlug))
			p.handleStreamingLLMRequest(w, r)
			return
		}
	}
	r = withHopEnd(r)
	// A failover rung arriving from the outer hop carries a trusted marker;
	// keep it on the context so this attempt's analytics can say so.
	if m, ok := p.parseFailoverMarker(r); ok {
		r = r.WithContext(withFailoverMarker(r.Context(), m))
	}
	// Likewise the router marker, when the outer hop resolved a router.
	if m, ok := p.parseRouterMarker(r); ok {
		r = r.WithContext(withRouterMarker(r.Context(), m))
	}

	// Metrics: track in-flight requests and request duration. respStatus carries
	// the status the caller ends up seeing so the duration observation can attach
	// error.type; it is updated at each failure path and by the upstream response.
	metrics.IncrementInflight(r.Context(), string(llm.Vendor))
	requestStart := time.Now()
	respStatus := http.StatusOK

	// The provider's share of the request (gen_ai.client.inference.duration)
	// is timed by the upstream transport on this timing.
	timing := streamTimingOn(r.Context(), requestStart)
	r = r.WithContext(withStreamTiming(r.Context(), timing))
	r, span := startProxySpan(r, llm)
	defer func() {
		endProxySpan(span, respStatus)
		metrics.DecrementInflight(r.Context(), string(llm.Vendor))
		metrics.ObserveRequestDuration(r.Context(), string(llm.Vendor), llm.Name, false, time.Since(requestStart).Seconds(), respStatus)
		observeLandmarkMetrics(r.Context(), string(llm.Vendor), requestModelName(r, llm), timing, respStatus)
	}()

	reqBody, err := helpers.CopyRequestBody(r)
	if err != nil {
		respStatus = http.StatusInternalServerError
		respondWithError(w, http.StatusInternalServerError, "Failed to read request body", err, false)
		return
	}
	appObj := r.Context().Value("app")
	if appObj == nil {
		respStatus = http.StatusUnauthorized
		respondWithError(w, http.StatusUnauthorized, "App context not found, authentication likely failed.", nil, true)
		return
	}
	app, ok := appObj.(*models.App)
	if !ok {
		respStatus = http.StatusInternalServerError
		respondWithError(w, http.StatusInternalServerError, "app context invalid", nil, false)
		return
	}
	// A native chain hook (OpenAI POST /v1/responses) verifies the resource
	// IDs the request names and wraps the ones the response hands out.
	chain := p.nativeChainFor(r, llm, app)
	if chain != nil && !chain.prepare(w, r, reqBody) {
		respStatus = chain.c.status
		status, body := chain.c.status, chain.c.respBody
		p.goAnalyzeFor(r, func() { p.analyzeResponse(llm, app, status, body, reqBody, r) })
		return
	}
	if err := p.checkBudget(r, app, llm); err != nil {
		status, msg := budgetDenial(err, "Budget limit exceeded")
		if status == http.StatusForbidden && !errors.Is(err, services.ErrAppInactive) {
			recordPolicyBlock(r.Context(), "budget", "budget")
		}
		// Error body for analytics should be constructed carefully if needed
		p.goAnalyzeFor(r, func() {
			p.analyzeResponse(llm, app, status, []byte(fmt.Sprintf(`{"error":%q}`, msg+": "+err.Error())), reqBody, r)
		})
		respStatus = status
		respondBudgetDenial(w, r, llm.Vendor, status, msg, err)
		return
	}
	rlc := p.checkRateLimit(w, r, llm, app)
	if rlc.status != 0 {
		respStatus = rlc.status
		p.goAnalyzeFor(r, func() { p.analyzeResponse(llm, app, rlc.status, rlc.body, reqBody, r) })
		return
	}
	w, r = rlc.w, rlc.r
	defer rlc.res.Release() // every exit from here gives the concurrent slots back
	if err := p.screenProxyRequestByVendor(llm, r, false); err != nil {
		// A Vertex path naming another project or location: refused before
		// any vendor call, so nothing is recorded (no chat record, no price).
		if errors.Is(err, vertexVendor.ErrNativePathScope) {
			respStatus = http.StatusForbidden
			respondWithError(w, http.StatusForbidden, err.Error(), nil, false)
			return
		}
		respStatus = http.StatusBadRequest
		recordPolicyBlock(r.Context(), "request_filter", "firewall")
		p.goAnalyzeFor(r, func() {
			p.analyzeResponse(llm, app, http.StatusBadRequest, policyViolationBody(err), reqBody, r)
		})
		respondPolicyBlock(w, r, err)
		return
	}
	received := reqBody
	// Log what the filters let through, not what the caller sent: a filter
	// that redacts a prompt redacts it for the vendor AND for the proxy log.
	if reqBody, err = helpers.CopyRequestBody(r); err != nil {
		respStatus = http.StatusInternalServerError
		respondWithError(w, http.StatusInternalServerError, "Failed to read filtered request body", err, false)
		return
	}
	r = ledgerRequest(r, received, reqBody)
	// The vendor end-user field is the gateway's when the LLM sets it. Only
	// the vendor gets the rewritten body (r's): the proxy log and agent
	// tracing keep reqBody with the caller's field, as Claude Code's
	// metadata.user_id carries its session and harness ids.
	sentBody, err := p.setVendorEndUser(r, llm)
	if err != nil {
		respStatus = http.StatusInternalServerError
		respondWithError(w, http.StatusInternalServerError, "Failed to read request body", err, false)
		return
	}
	if sentBody == nil {
		sentBody = reqBody
	}
	// The response hooks' contexts carry the model and stream flag.
	r = withExchangeMetadata(r, string(llm.Vendor), sentBody)

	// Check for upstream override from plugins (e.g., DLB load balancer)
	upstreamEndpoint := switches.UpstreamEndpoint(llm)
	overridden := false
	if override := r.Context().Value("upstream_override"); override != nil {
		if overrideURL, ok := override.(string); ok && overrideURL != "" {
			logger.Log.Debug().Ctx(r.Context()).Msgf("Using upstream override from plugin: %s", overrideURL)
			upstreamEndpoint = overrideURL
			overridden = true
		}
	}
	// A Bedrock runtime call (/model/{id}/converse, the loopback's included)
	// goes to the runtime base URL, as on the native stream: an endpoint's
	// trailing /v1 (the OpenAI-compatible API's) is not part of its path, a
	// bare region (us-east-1) names that region's endpoint, and an LLM with
	// no endpoint takes metadata.aws_region. Other paths keep the endpoint.
	if llm.Vendor == models.BEDROCK && (!strings.Contains(upstreamEndpoint, "/") ||
		strings.HasPrefix(strings.TrimPrefix(r.URL.Path, fmt.Sprintf("/llm/rest/%s", llmSlug)), "/model/")) {
		base, err := bedrockVendor.RuntimeBaseURL(llm)
		if overridden {
			base, err = bedrockVendor.RuntimeBaseURLFor(upstreamEndpoint)
		}
		if err == nil {
			upstreamEndpoint = base
		}
	}

	upstreamURL, err := url.Parse(upstreamEndpoint)
	if err != nil {
		respStatus = http.StatusInternalServerError
		respondWithError(w, http.StatusInternalServerError, "invalid upstream URL", err, false)
		return
	}

	exempt := llmExemption(llm)
	if err := exempt.ValidateURL(upstreamURL); err != nil {
		logger.Log.Error().Ctx(r.Context()).Msgf("Upstream URL blocked by SSRF policy: %v", err)
		respStatus = http.StatusBadGateway
		respondWithError(w, http.StatusBadGateway, upstreamErrorMessage("upstream endpoint not permitted", err), err, false)
		return
	}
	// The director cannot fail a request, so the key is checked here.
	if err := switches.CheckLLMCredential(llm); err != nil {
		respStatus = http.StatusBadGateway
		respondWithError(w, http.StatusBadGateway, "LLM credential not usable: "+err.Error(), err, false)
		return
	}
	r = r.WithContext(exempt.WithContext(r.Context()))
	logger.Log.Debug().Ctx(r.Context()).
		Msgf("LLM proxy upstream host: %s (llm=%s)", upstreamURL.Host, llm.Name)

	// The vendor call's client span, opened by the director. One the
	// transport never took (a signing failure) ends here as not sent.
	var upstreamCall *clientSpan
	defer func() { upstreamCall.abandon() }()
	proxyDirector := func(req *http.Request) {
		req.URL.Scheme = upstreamURL.Scheme
		req.URL.Host = upstreamURL.Host
		// Strip the gateway prefix to get the remaining path, then compose it
		// with the endpoint's own path (see joinUpstreamPath for the rules).
		remainingPath := strings.TrimPrefix(r.URL.Path, fmt.Sprintf("/llm/rest/%s", llmSlug))
		req.URL.Path = joinUpstreamPath(upstreamURL.Path, remainingPath)
		// Keep the caller's escaping: a Bedrock model ID is an escaped ARN
		// (arn%3Aaws%3A...%2F...), whose "/" would otherwise go upstream as
		// a path separator, and SigV4 signs the escaped path.
		req.URL.RawPath = ""
		if r.URL.RawPath != "" {
			remainingRaw := strings.TrimPrefix(r.URL.EscapedPath(), fmt.Sprintf("/llm/rest/%s", llmSlug))
			req.URL.RawPath = joinUpstreamPath(upstreamURL.EscapedPath(), remainingRaw)
		}
		logger.Log.Debug().Ctx(r.Context()).
			Msgf("REST proxy path: upstreamPath=%s + remainingPath=%s = %s", upstreamURL.Path, remainingPath, req.URL.Path)
		req.Host = upstreamURL.Host
		// Continue the trace into the upstream, under the call's client
		// span. Done before the vendor auth header so a vendor that rewrites
		// headers wholesale cannot drop it.
		if out, cs := startClientSpan(req, llm); cs != nil {
			*req, upstreamCall = *out, cs
		}
		injectUpstreamTrace(req.Context(), req.Header, llm)
		// The client's credentials, account selectors, cookies and network
		// details never reach the vendor (Authorization among them: some
		// vendors, Google AI for one, refuse a request that carries it).
		p.stripClientHeaders(req.Header)
		// A nil X-Forwarded-For stops ReverseProxy adding the caller's address.
		req.Header["X-Forwarded-For"] = nil
		// The loopback failover marker is ours alone; never show it to a vendor.
		stripFailoverHeaders(req.Header)
		// Nor the X-Tyk-* agent tracing headers, in every edition.
		declared.StripTracingHeaders(req.Header)
		if chain.rewritesResponse() || p.hasResponseFilters(llm) {
			// The transport asks for gzip itself and decompresses, so the
			// response IDs can be rewritten and the response filters can
			// read the answer.
			req.Header.Del("Accept-Encoding")
		}
		acceptReadable(req.Header) // so the usage can be read
		if authAtRoundTrip(llm) {
			return // set at RoundTrip (sigV4Transport), where a failure answers 502 instead of going out unauthenticated
		}
		if err := p.setVendorAuthHeader(req, llm); err != nil {
			logger.Log.Error().Ctx(r.Context()).Msgf("ERROR setting vendor auth header in director: %v", err)
			// Cannot write http error from director. This needs robust handling or pre-flight check.
		}
	}
	// upstreamGuardedTransport enforces the internal-network policy at dial
	// time (post-DNS), closing the DNS-rebinding TOCTOU window.
	var transport http.RoundTripper = upstreamTransport
	if authAtRoundTrip(llm) {
		transport = &sigV4Transport{base: upstreamTransport, sign: func(req *http.Request) error { return p.setVendorAuthHeader(req, llm) }}
	}
	var upstreamRead bodyReadError
	httpProxy := &httputil.ReverseProxy{
		Director:  proxyDirector,
		Transport: transport,
		// ModifyResponse runs on this goroutine, before the deferred duration
		// observation, so recording the upstream status here is race-free.
		ModifyResponse: func(resp *http.Response) error {
			p.refuseSwitched(w, r, llm, app, resp)
			chain.rewriteResponse(resp)
			respStatus = resp.StatusCode
			if err := setTokensUsedHeader(resp, string(llm.Vendor), p.config.maxResponseBytes()); err != nil {
				return err // answered and recorded through ErrorHandler
			}
			upstreamRead.watch(resp)
			return nil
		},
		// No response arrived. The default handler wrote a bare 502 even on a
		// timeout and left respStatus at 200, so metrics and the span
		// recorded a success.
		ErrorHandler: func(w http.ResponseWriter, req *http.Request, err error) {
			// A Vertex credential refused or not minted at RoundTrip
			// (authAtRoundTrip) answers as the streaming route does.
			if credMsg, ok := vendorCredentialErrorMessage(err); ok {
				respStatus = http.StatusBadGateway
				respondWithError(w, respStatus, credMsg, err, false)
				return
			}
			// r, not req: the markers of a loopback hop are stripped from
			// what goes to the vendor.
			respStatus = loopbackAwareTransportStatus(r, err)
			end := failedStreamEnd(r, err)
			noteStreamEnd(r, string(llm.Vendor), end)
			tellOuterHop(r, end)
			respondWithError(w, respStatus, upstreamErrorMessage("failed to make upstream request", err), err, false)
		},
	}

	// Apply LLM timeout to the request context for the reverse proxy
	llmCtx, llmCancel := context.WithTimeout(r.Context(), p.config.llmTimeout())
	defer llmCancel()
	r = r.WithContext(llmCtx)

	// Check if we need to buffer the response (for hooks or response filters)
	hasResponseFilters := p.hasResponseFilters(llm)
	hasHooks := p.responseHookManager != nil && p.hasResponseHooks() && p.responseHooksApply(llm.ID)

	if hasHooks || hasResponseFilters {
		bufferedCapture := newBufferedResponseCapture(w)
		bufferedCapture.limit = p.config.maxResponseBytes()
		bufferedCapture.dialect = streamDialect(requestFilterFormatFor(r, llm))
		defer bufferedCapture.close()
		if !p.serveUpstream(httpProxy, bufferedCapture, r, &upstreamRead, llm, app, reqBody, &respStatus) {
			abortStream(w, r)
			return
		}

		// Reading it finds one that is over the limit only when decoded.
		_, _ = bufferedCapture.plain(bufferedCapture.header.Get("Content-Encoding"))
		if large := bufferedCapture.large; large != nil {
			large.close()
			respStatus = p.refuseLargeAnswer(w, r, llm, app, large, bufferedCapture.statusCode, reqBody)
			p.checkLogOnly(logOnly, answerCopy{tooLarge: true}, r)
			return
		}

		// A stream is charged from what the vendor sent, whatever a hook
		// makes of it.
		streamed := bufferedCapture.streamed()

		// Execute REST-only response hooks (hooks modify the buffered response in-place)
		if hasHooks {
			if err := p.executeBufferedResponseHooks(bufferedCapture, llm, app, r); err != nil {
				logger.Log.Error().Ctx(r.Context()).Msgf("Response hook execution failed: %v", err)
			}
		}

		// Execute response filters (block-only, after hooks)
		if hasResponseFilters {
			// A vendor may compress unasked. An answer that can't be decoded
			// is unreadable: the filters' fail mode decides.
			if err := bufferedCapture.tryDecompression(); err != nil {
				logger.Log.Warn().Ctx(r.Context()).Err(err).Msg("response filters can't decode the answer")
			}
			blocked, blockMsg, err := ExecuteBufferedResponseFilters(
				llm,
				p.gatewayService,
				BufferedResponse{
					Body:        bufferedCapture.buffer.Bytes(),
					Format:      requestFilterFormatFor(r, llm),
					RequestBody: reqBody,
				},
				bufferedCapture.statusCode,
				r,
			)
			if err != nil {
				logger.Log.Error().Ctx(r.Context()).Msgf("Response filter execution failed: %v", err)
				// Fail open on error - allow response through
			} else if blocked {
				recordPolicyBlock(r.Context(), "response_filter", "filter")
				// Response was blocked by filter - return error instead
				respondWithError(w, http.StatusBadRequest, blockMsg, nil, false)
				p.checkLogOnly(logOnly, bufferedCapture.copied(reqBody), r)
				// Log with 400 status and include both the block reason and original LLM response for audit trail
				blockedResponseBody := fmt.Sprintf(`{"filter_blocked":true,"block_reason":%q,"original_response":%s}`,
					blockMsg, loggedOriginal(bufferedCapture.buffer.Bytes()))
				p.goAnalyzeFor(r, func() {
					if streamed != nil {
						p.analyzeStreamedCut(llm, app, streamed, cutBlocked, http.StatusBadRequest, []byte(blockedResponseBody), reqBody, r)
						return
					}
					p.analyzeResponse(llm, app, http.StatusBadRequest, []byte(blockedResponseBody), reqBody, r)
				})
				return
			}
		}

		// AI Gateway proxy writes the final (potentially modified) response to client
		bufferedCapture.WriteToClient()
		p.checkLogOnly(logOnly, bufferedCapture.copied(reqBody), r)

		p.goAnalyzeFor(r, func() {
			if streamed != nil {
				streamed.logCode = bufferedCapture.statusCode
				if body := bufferedCapture.buffer.Bytes(); !bytes.Equal(body, streamed.raw) {
					streamed.logBody = []byte(loggedText(body))
				}
				p.analyzeStreamed(llm, app, streamed, reqBody, r)
				return
			}
			p.analyzeResponse(llm, app, bufferedCapture.statusCode, bufferedCapture.buffer.Bytes(), reqBody, r)
		})
	} else {
		capture := newResponseCapture(r.Context(), w)
		capture.limit = p.config.maxResponseBytes()
		capture.dialect = streamDialect(requestFilterFormatFor(r, llm))
		defer capture.close()
		if !p.serveUpstream(httpProxy, capture, r, &upstreamRead, llm, app, reqBody, &respStatus) {
			abortStream(w, r)
			return
		}
		// Recorded first: a client that takes its time can't put off the charge.
		p.analyzePassedOn(llm, app, capture.answerBuffer, true, capture.statusCode, cutTooLarge, reqBody, r)
		defer p.checkLogOnly(logOnly, capture.copied(reqBody), r)
		if err := capture.release(capture.buffer.Bytes()); err != nil {
			noteStreamEnd(r, string(llm.Vendor), streamClientLeft)
		}
	}
}

// responsePluginContext is the plugin context of a response hook. LLMSlug is
// the LLM's route slug, as post_auth plugins get it, so a plugin can match
// the two phases of one request.
func responsePluginContext(requestID string, r *http.Request, llm *models.LLM, app *models.App) *PluginContext {
	metadata := make(map[string]string)
	addExchangeMetadata(r.Context(), metadata)
	var identity *authidentity.IdentityContext
	if id := AuthIdentityFromContext(r.Context()); id != nil {
		identity = id.Context()
	}
	return &PluginContext{
		Identity:    identity,
		RequestID:   requestID,
		LLMSlug:     slug.Make(llm.Name),
		LLMID:       llm.ID,
		AppID:       app.ID,
		UserID:      app.UserID,
		Metadata:    metadata,
		Vendor:      string(llm.Vendor),
		RequestKind: decisions.KindForPath(r.URL.Path),
	}
}

// streamHeaderHookTimeout bounds the response hooks' header phase on a
// streaming response: it runs before the client's first byte, so a slow
// plugin delays every stream. Past it the stream goes out with the upstream
// headers.
var streamHeaderHookTimeout = 2 * time.Second

// streamFramingHeaders frame the event stream; the header phase of a
// streaming response cannot change them.
var streamFramingHeaders = map[string]bool{
	"Content-Type":      true,
	"Content-Length":    true,
	"Transfer-Encoding": true,
}

// executeStreamingHeaderHooks runs the response hooks' header phase on a
// streaming response's headers h before they are written, with the buffered
// path's contract: the hooks return the full header set. Keys a hook changed
// or added are set and keys it dropped are deleted; keys it left alone keep
// every value, so a repeated header is not collapsed. The framing headers
// never change. An error, a panic or the timeout leaves h as it was.
func (p *Proxy) executeStreamingHeaderHooks(h http.Header, r *http.Request, llm *models.LLM, app *models.App) {
	requestID, _ := r.Context().Value("request_id").(string)
	sent := make(map[string]string, len(h))
	for k, v := range h {
		if len(v) > 0 {
			sent[k] = v[0]
		}
	}
	req := &HeadersRequest{Headers: maps.Clone(sent), Context: responsePluginContext(requestID, r, llm, app)}

	ctx, cancel := context.WithTimeout(r.Context(), streamHeaderHookTimeout)
	defer cancel()
	done := make(chan *HeadersResponse, 1)
	safe.Go("stream-header-hooks", func() {
		resp, err := p.responseHookManager.ExecuteOnBeforeWriteHeaders(ctx, req)
		if err != nil {
			logger.Log.Error().Ctx(r.Context()).Msgf("Streaming response header hooks failed: %v", err)
			resp = nil
		}
		done <- resp
	})
	var resp *HeadersResponse
	select {
	case resp = <-done:
	case <-ctx.Done():
		logger.Log.Warn().Ctx(r.Context()).
			Msgf("Streaming response header hooks for LLM %s did not answer within %s; sending the upstream headers", llm.Name, streamHeaderHookTimeout)
		return
	}
	if resp == nil || !resp.Modified {
		return
	}
	for k, v := range resp.Headers {
		if streamFramingHeaders[http.CanonicalHeaderKey(k)] {
			continue
		}
		if old, ok := sent[k]; ok && old == v {
			continue
		}
		h.Set(k, v)
	}
	for k := range sent {
		if _, kept := resp.Headers[k]; !kept && !streamFramingHeaders[http.CanonicalHeaderKey(k)] {
			h.Del(k)
		}
	}
}

// executeBufferedResponseHooks executes response hooks on the buffered response (REST-only)
func (p *Proxy) executeBufferedResponseHooks(capture *bufferedResponseCapture, llm *models.LLM, app *models.App, r *http.Request) error {
	if p.responseHookManager == nil {
		return nil // No hooks configured
	}

	// Get canonical request ID from context (set by requestIDMiddleware at proxy entry)
	// This MUST exist - if it doesn't, the middleware chain is broken
	requestID := ""
	if reqID := r.Context().Value("request_id"); reqID != nil {
		requestID = reqID.(string)
	}
	if requestID == "" {
		// CRITICAL: Request ID middleware didn't run - fail loudly
		return fmt.Errorf("request ID not found in context - requestIDMiddleware not configured")
	}

	pluginCtx := responsePluginContext(requestID, r, llm, app)

	// The request's values (its trace, for log correlation) without its
	// cancellation, which the hooks never had.
	ctx := context.WithoutCancel(r.Context())

	// Execute OnBeforeWriteHeaders hook
	headerReq := &HeadersRequest{
		Headers: make(map[string]string),
		Context: pluginCtx,
	}

	// Convert captured headers to map
	for key, values := range capture.header {
		if len(values) > 0 {
			headerReq.Headers[key] = values[0]
		}
	}

	headerResp, err := p.responseHookManager.ExecuteOnBeforeWriteHeaders(ctx, headerReq)
	if err != nil {
		return fmt.Errorf("header hook failed: %w", err)
	}

	// Apply header modifications if any
	if headerResp.Modified {
		capture.ModifyHeaders(headerResp.Headers)
	}

	// Execute OnBeforeWrite hook with current headers
	currentHeaders := headerResp.Headers
	if !headerResp.Modified {
		currentHeaders = headerReq.Headers // Use original if not modified
	}

	capturedBody := capture.CapturedBody()

	// CapturedBody() returns decompressed data, so strip Content-Encoding
	// to ensure plugins see consistent state (decompressed body + no encoding header).
	// Without this, plugins like caching middleware may store decompressed body
	// with a stale Content-Encoding header, causing client decompression errors.
	delete(currentHeaders, "Content-Encoding")
	currentHeaders["Content-Length"] = fmt.Sprintf("%d", len(capturedBody))

	writeReq := &ResponseWriteRequest{
		Body:    capturedBody,
		Headers: currentHeaders,
		Context: pluginCtx,
	}

	writeResp, err := p.responseHookManager.ExecuteOnBeforeWrite(ctx, writeReq)
	if err != nil {
		return fmt.Errorf("body hook failed: %w", err)
	}

	// Apply body modifications if any
	if writeResp.Modified {
		capture.ModifyBody(writeResp.Body)
		// Also apply any header changes from the write hook
		capture.ModifyHeaders(writeResp.Headers)
	}

	return nil
}

// hasResponseHooks checks if there are any response hooks configured
func (p *Proxy) hasResponseHooks() bool {
	if manager, ok := p.responseHookManager.(*DefaultResponseHookManager); ok {
		return manager.HasHooks()
	}
	return false
}

// hasResponseFilters checks if the LLM has any response filters configured
func (p *Proxy) hasResponseFilters(llm *models.LLM) bool {
	for _, filter := range llm.Filters {
		if filter.ResponseFilter {
			return true
		}
	}
	return false
}

// AddResponseHook adds a response hook to the proxy (for embeddable AI Gateway)
func (p *Proxy) AddResponseHook(hook ResponseHook) {
	if p.responseHookManager == nil {
		p.responseHookManager = NewDefaultResponseHookManager()
	}

	if manager, ok := p.responseHookManager.(*DefaultResponseHookManager); ok {
		manager.AddHook(hook)
		logger.Debugf("Added response hook: %s", hook.GetName())
	}
}

// SetAuthHooks sets authentication lifecycle hooks
func (p *Proxy) SetAuthHooks(hooks *AuthHooks) {
	if p.credValidator != nil {
		p.credValidator.SetAuthHooks(hooks)
	}
}

// SetPostAuthCallback is deprecated, use SetAuthHooks instead
// Kept for backward compatibility
func (p *Proxy) SetPostAuthCallback(callback PostAuthCallback) {
	if p.credValidator != nil {
		p.credValidator.SetPostAuthCallback(callback)
	}
}

// GetResponseHookManager returns the response hook manager for external configuration
func (p *Proxy) GetResponseHookManager() ResponseHookManager {
	return p.responseHookManager
}

func (p *Proxy) handleToolRequest(w http.ResponseWriter, r *http.Request) {
	toolCtx := r.Context().Value("tool")
	if toolCtx == nil {
		respondWithError(w, http.StatusUnauthorized, "Tool context not found, authentication likely failed.", nil, true)
		return
	}
	tool, ok := toolCtx.(*models.Tool)
	if !ok {
		respondWithError(w, http.StatusInternalServerError, "invalid tool type in context", nil, false)
		return
	}
	// REST is an optional access method of a tool; see authorizedMCPTool for
	// why a switched-off method is a 403.
	if !tool.RESTAccessEnabled() {
		respondWithError(w, http.StatusForbidden, toolRESTAccessDisabledMessage, nil, false)
		return
	}
	var input scripting.ToolCallArgs
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		respondWithError(w, http.StatusBadRequest, "invalid request body", err, false)
		return
	}
	if input.OperationID == "" {
		respondWithError(w, http.StatusBadRequest, "operation_id is required", nil, false)
		return
	}
	// With agent tracing on, the call is captured as a tool_call with the
	// arguments as the client sent them, whichever way it ends (spec §3.2).
	var capture *restCapture // nil with tracing off: nothing escapes
	if capturing(r.Context()) {
		capture = &restCapture{sent: input}
		defer p.finishRESTCapture(r.Context(), w, tool, capture)
	}
	// Only whitelisted operations may be called, as on the MCP endpoint and in
	// chat. Checked before the filters so a refused call never reaches them;
	// the filters cannot change the operation afterwards (RunToolInputFilters
	// takes back only parameters, payload and headers).
	if !tool.AllowsOperation(input.OperationID) {
		respondWithError(w, http.StatusForbidden, toolOperationNotPermittedMessage, nil, false)
		return
	}

	// Only headers the operation declares reach the tool; the filters below
	// may still add their own (see universalclient.DeclaredHeaders).
	if len(input.Headers) > 0 {
		client, _, err := p.getParsedOpenAPISpec(tool)
		if err != nil {
			respondWithError(w, http.StatusInternalServerError, "failed to read tool specification", err, false)
			return
		}
		if input.Headers, err = client.DeclaredHeaders(input.OperationID, input.Headers); err != nil {
			respondWithError(w, http.StatusBadRequest, "unknown operation", err, false)
			return
		}
	}

	// Governance filters attached to the tool run on the way in, before the
	// downstream tool is contacted, and on the way out.
	identity := toolFilterIdentity(r.Context(), tool)
	input, block, err := scripting.RunToolInputFilters(r.Context(), tool.Filters, p.gatewayService, input, identity)
	if block != nil || err != nil {
		recordToolPolicyBlock(r.Context(), scripting.ToolInputScope)
		log.Info().Ctx(r.Context()).
			Fields([]any{"tool", tool.Name, "operation", input.OperationID, "error", err, "block", block}).
			Msg("tool call blocked before dispatch")
		respondWithError(w, http.StatusForbidden, toolBlockedMessage, nil, false)
		return
	}

	t0 := time.Now()
	result, err := p.callToolOperation(r.Context(), tool.ID, input.OperationID, input.Parameters, input.Payload, input.Headers)
	t1 := time.Now()
	if err != nil {
		analytics.RecordToolCall(r.Context(), input.OperationID, time.Now(), int(t1.Sub(t0).Milliseconds()), tool.ID)
		respondWithError(w, http.StatusInternalServerError, "failed to call tool operation", err, false)
		return
	}
	analytics.RecordToolCall(r.Context(), input.OperationID, time.Now(), int(t1.Sub(t0).Milliseconds()), tool.ID)

	if hasToolOutputFilters(tool) {
		// Filtering needs the response as text. A result that cannot be
		// rendered as text cannot be governed, so it is refused rather than
		// passed through unfiltered.
		body, err := toolResultBody(result)
		if err != nil {
			respondWithError(w, http.StatusInternalServerError, "failed to read tool response", err, false)
			return
		}

		filtered, block, err := scripting.RunToolOutputFilters(r.Context(), tool.Filters, p.gatewayService, body, identity)
		if block != nil || err != nil {
			recordToolPolicyBlock(r.Context(), scripting.ToolOutputScope)
			log.Info().Ctx(r.Context()).
				Fields([]any{"tool", tool.Name, "operation", input.OperationID, "error", err, "block", block}).
				Msg("tool response blocked")
			respondWithError(w, http.StatusForbidden, toolBlockedMessage, nil, false)
			return
		}

		result = applyFilteredToolResult(result, body, filtered)
	}
	if capture != nil {
		capture.result = result
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if str, ok := result.(string); ok && (strings.HasPrefix(str, "{") || strings.HasPrefix(str, "[")) {
		w.Write([]byte(str))
	} else {
		json.NewEncoder(w).Encode(result)
	}
}

// hasToolOutputFilters reports whether any response-side filter is attached,
// so an unfiltered tool keeps its existing result encoding untouched.
func hasToolOutputFilters(tool *models.Tool) bool {
	for i := range tool.Filters {
		if tool.Filters[i].ResponseFilter {
			return true
		}
	}
	return false
}

// applyFilteredToolResult folds a filtered response body back into the value
// the caller receives.
//
// Tool results are not always strings: the microgateway builds its client
// without forcing a JSON string response, so a tool whose OpenAPI spec
// declares a scalar response schema comes back as a float64 or a bool.
// Rendering that to text for the filters and handing the text straight back
// would turn the JSON number 123 into the JSON string "123" - governance
// silently changing the type a client receives.
//
// So an untouched response keeps its original value, and a rewritten one is
// re-parsed to recover its type, falling back to text when the filter
// produced something that is not JSON.
func applyFilteredToolResult(original interface{}, body, filtered string) interface{} {
	if filtered == body {
		return original
	}

	switch original.(type) {
	case string, []byte:
		return filtered
	}

	var reparsed interface{}
	if err := json.Unmarshal([]byte(filtered), &reparsed); err == nil {
		return reparsed
	}
	return filtered
}

// toolResultBody renders a tool result as the text a filter script sees.
func toolResultBody(result interface{}) (string, error) {
	switch v := result.(type) {
	case string:
		return v, nil
	case []byte:
		return string(v), nil
	default:
		encoded, err := json.Marshal(result)
		if err != nil {
			return "", err
		}
		return string(encoded), nil
	}
}

func (p *Proxy) handleDatasourceRequest(w http.ResponseWriter, r *http.Request) {
	ds, body := p.prepareDatasourceRequest(w, r)
	if ds == nil {
		return // Error already written by prepareDatasourceRequest
	}
	noteDatasourceCall(r.Context(), ds, "search")
	session := dataSession.NewDataSession(map[uint]*models.Datasource{ds.ID: ds})
	var query SearchQuery
	if err := json.Unmarshal(body, &query); err != nil {
		respondWithError(w, http.StatusBadRequest, "failed to unmarshal request body", err, false)
		return
	}
	results, err := session.Search(query.Query, query.N)
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "failed to search", err, false)
		return
	}
	docs := make([]DatasourceDocument, len(results))
	for i, r := range results {
		docs[i] = DatasourceDocument{
			PageContent: r.PageContent,
			Metadata:        r.Metadata,
			Score: r.Score,
		}
	}
	resJSON, err := json.Marshal(SearchResults{Documents: docs})
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "failed to marshal response", err, false)
		return
	}
	if capturing(r.Context()) {
		p.captureTool(r.Context(), datasourceCapture(ds, "search", body, resJSON, http.StatusOK))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(resJSON)
}

func (p *Proxy) datasourceMaxBodyBytes() int64 {
	if p.config != nil && p.config.DatasourceMaxBodyBytes > 0 {
		return p.config.DatasourceMaxBodyBytes
	}
	return 1 << 20 // 1MB default
}

func (p *Proxy) datasourceMaxResults() int {
	if p.config != nil && p.config.DatasourceMaxResults > 0 {
		return p.config.DatasourceMaxResults
	}
	return 100
}

func (p *Proxy) datasourceMaxEmbedTexts() int {
	if p.config != nil && p.config.DatasourceMaxEmbedTexts > 0 {
		return p.config.DatasourceMaxEmbedTexts
	}
	return 100
}

// prepareDatasourceRequest resolves the datasource from the URL slug, checks app access,
// and reads the request body with size limits. Returns the datasource and body on success,
// or nil if an error response was already written.
func (p *Proxy) prepareDatasourceRequest(w http.ResponseWriter, r *http.Request) (*models.Datasource, []byte) {
	dsSlug := mux.Vars(r)["dsSlug"]
	ds, ok := p.GetDatasource(dsSlug)
	if !ok {
		respondWithError(w, http.StatusNotFound, fmt.Sprintf("datasource not found: %s", dsSlug), nil, false)
		return nil, nil
	}

	app, ok := r.Context().Value("app").(*models.App)
	if !ok {
		respondWithError(w, http.StatusUnauthorized, "app authentication required for datasource access", nil, false)
		return nil, nil
	}
	hasAccess := false
	for _, d := range app.Datasources {
		if d.ID == ds.ID {
			hasAccess = true
			break
		}
	}
	if !hasAccess {
		respondWithError(w, http.StatusForbidden, "app does not have access to this datasource", nil, false)
		return nil, nil
	}

	r.Body = http.MaxBytesReader(w, r.Body, p.datasourceMaxBodyBytes())
	body, err := io.ReadAll(r.Body)
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "request body too large", err, false)
		return nil, nil
	}

	return ds, body
}

func (p *Proxy) handleDatasourceVectorSearch(w http.ResponseWriter, r *http.Request) {
	ds, body := p.prepareDatasourceRequest(w, r)
	if ds == nil {
		return
	}
	noteDatasourceCall(r.Context(), ds, "vector_search")
	var query VectorSearchQuery
	if err := json.Unmarshal(body, &query); err != nil {
		respondWithError(w, http.StatusBadRequest, "failed to unmarshal request body", err, false)
		return
	}
	if len(query.Embedding) == 0 {
		respondWithError(w, http.StatusBadRequest, "embedding vector is required", nil, false)
		return
	}
	n := query.N
	if n <= 0 {
		n = 10
	}
	if maxN := p.datasourceMaxResults(); n > maxN {
		n = maxN
	}

	session := dataSession.NewDataSession(map[uint]*models.Datasource{ds.ID: ds})
	results, err := session.SearchByVector(ds.ID, query.Embedding, n)
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "failed to search by vector", err, false)
		return
	}

	docs := make([]DatasourceDocument, 0, len(results))
	for _, r := range results {
		if query.SimilarityThreshold > 0 && float64(r.Score) < query.SimilarityThreshold {
			continue
		}
		docs = append(docs, DatasourceDocument{
			PageContent: r.PageContent,
			Metadata:        r.Metadata,
			Score: r.Score,
		})
	}

	resJSON, err := json.Marshal(SearchResults{Documents: docs})
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "failed to marshal response", err, false)
		return
	}
	if capturing(r.Context()) {
		p.captureTool(r.Context(), datasourceCapture(ds, "vector_search", body, resJSON, http.StatusOK))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(resJSON)
}

func (p *Proxy) handleDatasourceMetadataQuery(w http.ResponseWriter, r *http.Request) {
	ds, body := p.prepareDatasourceRequest(w, r)
	if ds == nil {
		return
	}
	noteDatasourceCall(r.Context(), ds, "metadata_query")
	var query MetadataQuery
	if err := json.Unmarshal(body, &query); err != nil {
		respondWithError(w, http.StatusBadRequest, "failed to unmarshal request body", err, false)
		return
	}
	if len(query.Filter) == 0 {
		respondWithError(w, http.StatusBadRequest, "filter is required", nil, false)
		return
	}
	if query.FilterMode != "" && query.FilterMode != "AND" && query.FilterMode != "OR" {
		respondWithError(w, http.StatusBadRequest, "filter_mode must be 'AND' or 'OR'", nil, false)
		return
	}
	if maxResults := p.datasourceMaxResults(); query.Limit > maxResults {
		respondWithError(w, http.StatusBadRequest, fmt.Sprintf("limit must not exceed %d", maxResults), nil, false)
		return
	}
	for k, v := range query.Filter {
		if len(k) > 256 || len(v) > 1024 {
			respondWithError(w, http.StatusBadRequest, "filter keys must not exceed 256 characters and values must not exceed 1024 characters", nil, false)
			return
		}
	}

	session := dataSession.NewDataSession(map[uint]*models.Datasource{ds.ID: ds})
	results, totalCount, err := session.QueryByMetadataOnly(ds.ID, query.Filter, query.FilterMode, query.Limit, query.Offset)
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "failed to query by metadata", err, false)
		return
	}

	docs := make([]DatasourceDocument, len(results))
	for i, r := range results {
		docs[i] = DatasourceDocument{
			PageContent: r.PageContent,
			Metadata:        r.Metadata,
			Score: r.Score,
		}
	}

	resJSON, err := json.Marshal(MetadataResults{Documents: docs, TotalCount: totalCount})
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "failed to marshal response", err, false)
		return
	}
	if capturing(r.Context()) {
		p.captureTool(r.Context(), datasourceCapture(ds, "metadata_query", body, resJSON, http.StatusOK))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(resJSON)
}

func (p *Proxy) handleDatasourceGenerateEmbedding(w http.ResponseWriter, r *http.Request) {
	ds, body := p.prepareDatasourceRequest(w, r)
	if ds == nil {
		return
	}
	noteDatasourceCall(r.Context(), ds, "embeddings")

	if embed := ds.EmbedFields(false); embed.Vendor == "" || embed.Model == "" {
		respondWithError(w, http.StatusBadRequest, "datasource does not have an embedder configured", nil, false)
		return
	}

	var req EmbeddingRequest
	if err := json.Unmarshal(body, &req); err != nil {
		respondWithError(w, http.StatusBadRequest, "failed to unmarshal request body", err, false)
		return
	}
	if len(req.Texts) == 0 {
		respondWithError(w, http.StatusBadRequest, "texts array is required and must not be empty", nil, false)
		return
	}
	if maxTexts := p.datasourceMaxEmbedTexts(); len(req.Texts) > maxTexts {
		respondWithError(w, http.StatusBadRequest, fmt.Sprintf("texts array must not exceed %d items", maxTexts), nil, false)
		return
	}

	session := dataSession.NewDataSession(map[uint]*models.Datasource{ds.ID: ds})
	vectors, err := session.CreateEmbedding(ds.ID, req.Texts)
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "failed to generate embeddings", err, false)
		return
	}

	resJSON, err := json.Marshal(EmbeddingResponse{Vectors: vectors})
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "failed to marshal response", err, false)
		return
	}
	if capturing(r.Context()) {
		p.captureTool(r.Context(), datasourceCapture(ds, "embeddings", body, nil, http.StatusOK))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(resJSON)
}

// streamReadSize is how much of a vendor's stream is read at a time, and so how
// often filters see it. checkLogOnlyStream goes through its copy in the same
// steps.
const streamReadSize = 1024

func (p *Proxy) handleStreamingLLMRequest(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	llmSlug := vars["llmSlug"]
	p.mu.RLock()
	llm, ok := p.llms[llmSlug]
	p.mu.RUnlock()
	if !ok {
		respondWithError(w, http.StatusNotFound, "[streaming] LLM not found", nil, false)
		return
	}
	llm, logOnly := splitResponseFilters(llm)
	if hasTraversalSegment(r.URL.Path) {
		respondWithError(w, http.StatusBadRequest, "invalid request path", nil, false)
		return
	}
	r = withHopEnd(r)
	// A failover rung arriving from the outer hop carries a trusted marker;
	// keep it on the context so this attempt's analytics can say so.
	if m, ok := p.parseFailoverMarker(r); ok {
		r = r.WithContext(withFailoverMarker(r.Context(), m))
	}
	// Likewise the router marker, when the outer hop resolved a router.
	if m, ok := p.parseRouterMarker(r); ok {
		r = r.WithContext(withRouterMarker(r.Context(), m))
	}

	// Metrics: track in-flight requests and request duration. respStatus carries
	// the status the caller ends up seeing so the duration observation can attach
	// error.type; it is updated at each failure path and by the upstream response.
	metrics.IncrementInflight(r.Context(), string(llm.Vendor))
	streamingRequestStart := time.Now()
	respStatus := http.StatusOK
	timing := streamTimingOn(r.Context(), streamingRequestStart)
	timing.markStreaming()
	r, span := startProxySpan(r, llm)
	defer func() {
		endProxySpan(span, respStatus)
		metrics.DecrementInflight(r.Context(), string(llm.Vendor))
		metrics.ObserveRequestDuration(r.Context(), string(llm.Vendor), llm.Name, true, time.Since(streamingRequestStart).Seconds(), respStatus)
		observeLandmarkMetrics(r.Context(), string(llm.Vendor), requestModelName(r, llm), timing, respStatus)
	}()
	r = r.WithContext(withStreamTiming(r.Context(), timing))
	// On the gateway's own loopback hop, the caller is the outer hop's.
	linkOuterTiming(r, timing)
	// A loopback made on this request's context registers its timing.
	defer timing.releaseLoopback()

	reqBody, err := helpers.CopyRequestBody(r)
	if err != nil {
		respStatus = http.StatusInternalServerError
		respondWithError(w, http.StatusInternalServerError, "failed to read streaming request body", err, false)
		return
	}
	appObj := r.Context().Value("app")
	if appObj == nil {
		respStatus = http.StatusUnauthorized
		respondWithError(w, http.StatusUnauthorized, "App context not found, authentication likely failed.", nil, true)
		return
	}
	app, ok := appObj.(*models.App)
	if !ok {
		respStatus = http.StatusInternalServerError
		respondWithError(w, http.StatusInternalServerError, "app context invalid for streaming", nil, false)
		return
	}
	// See the non-streaming handler.
	chain := p.nativeChainFor(r, llm, app)
	if chain != nil && !chain.prepare(w, r, reqBody) {
		respStatus = chain.c.status
		status, body := chain.c.status, chain.c.respBody
		p.goAnalyzeFor(r, func() {
			p.analyzeStreamingResponse(llm, app, r, status, body, reqBody, nil, time.Now(), "")
		})
		return
	}
	if err := p.checkBudget(r, app, llm); err != nil {
		status, msg := budgetDenial(err, "Budget limit exceeded")
		if status == http.StatusForbidden && !errors.Is(err, services.ErrAppInactive) {
			recordPolicyBlock(r.Context(), "budget", "budget")
		}
		p.goAnalyzeFor(r, func() {
			p.analyzeStreamingResponse(llm, app, r, status, []byte(fmt.Sprintf(`{"error":%q}`, msg+": "+err.Error())), reqBody, nil, time.Now(), "")
		})
		respStatus = status
		respondBudgetDenial(w, r, llm.Vendor, status, msg, err)
		return
	}
	rlc := p.checkRateLimit(w, r, llm, app)
	if rlc.status != 0 {
		respStatus = rlc.status
		p.goAnalyzeFor(r, func() {
			p.analyzeStreamingResponse(llm, app, r, rlc.status, rlc.body, reqBody, nil, time.Now(), "")
		})
		return
	}
	w, r = rlc.w, rlc.r
	defer rlc.res.Release() // every exit from here gives the concurrent slots back
	if err := p.screenProxyRequestByVendor(llm, r, true); err != nil {
		if errors.Is(err, vertexVendor.ErrNativePathScope) {
			respStatus = http.StatusForbidden
			respondWithError(w, http.StatusForbidden, err.Error(), nil, false)
			return
		}
		respStatus = http.StatusBadRequest
		recordPolicyBlock(r.Context(), "request_filter", "firewall")
		p.goAnalyzeFor(r, func() {
			p.analyzeStreamingResponse(llm, app, r, http.StatusBadRequest, policyViolationBody(err), reqBody, nil, time.Now(), "")
		})
		respondPolicyBlock(w, r, err)
		return
	}
	received := reqBody
	// Log what the filters let through, not what the caller sent (see the
	// non-streaming handler).
	if reqBody, err = helpers.CopyRequestBody(r); err != nil {
		respStatus = http.StatusInternalServerError
		respondWithError(w, http.StatusInternalServerError, "failed to read filtered streaming request body", err, false)
		return
	}
	r = ledgerRequest(r, received, reqBody)
	// The vendor gets sentBody; reqBody, with the caller's end-user field,
	// stays for the proxy log and agent tracing (see the non-streaming
	// handler).
	sentBody, err := p.setVendorEndUser(r, llm)
	if err != nil {
		respStatus = http.StatusInternalServerError
		respondWithError(w, http.StatusInternalServerError, "failed to read streaming request body", err, false)
		return
	}
	if sentBody == nil {
		sentBody = reqBody
	}
	// The response hooks' contexts carry the model and stream flag.
	r = withExchangeMetadata(r, string(llm.Vendor), sentBody)

	// Bedrock uses SDK-mediated streaming (binary event stream → SSE conversion)
	if llm.Vendor == models.BEDROCK {
		p.handleBedrockStreamingProxy(w, r, llm, logOnly, app, reqBody)
		return
	}

	// Check for upstream override from plugins (e.g., DLB load balancer)
	upstreamEndpoint := switches.UpstreamEndpoint(llm)
	if override := r.Context().Value("upstream_override"); override != nil {
		if overrideURL, ok := override.(string); ok && overrideURL != "" {
			logger.Log.Debug().Ctx(r.Context()).
				Msgf("Using upstream override from plugin for streaming: %s", overrideURL)
			upstreamEndpoint = overrideURL
		}
	}

	upstreamURL, err := url.Parse(upstreamEndpoint)
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "invalid upstream URL for streaming", err, false)
		return
	}

	exempt := llmExemption(llm)
	if err := exempt.ValidateURL(upstreamURL); err != nil {
		logger.Log.Error().Ctx(r.Context()).Msgf("Streaming upstream URL blocked by SSRF policy: %v", err)
		respStatus = http.StatusBadGateway
		respondWithError(w, http.StatusBadGateway, upstreamErrorMessage("upstream endpoint not permitted", err), err, false)
		return
	}
	if err := switches.CheckLLMCredential(llm); err != nil {
		respStatus = http.StatusBadGateway
		respondWithError(w, http.StatusBadGateway, "LLM credential not usable: "+err.Error(), err, false)
		return
	}
	r = r.WithContext(exempt.WithContext(r.Context()))
	logger.Log.Debug().Ctx(r.Context()).
		Msgf("LLM streaming proxy upstream host: %s (llm=%s)", upstreamURL.Host, llm.Name)

	// Strip the gateway prefix to get the remaining path, then compose it with
	// the endpoint's own path (see joinUpstreamPath for the rules).
	remainingPath := strings.TrimPrefix(r.URL.Path, fmt.Sprintf("/llm/stream/%s", llmSlug))
	upstreamBasePath := upstreamURL.Path
	upstreamURL.Path = joinUpstreamPath(upstreamBasePath, remainingPath)
	logger.Log.Debug().Ctx(r.Context()).
		Msgf("Stream proxy path: upstreamPath=%s + remainingPath=%s = %s", upstreamBasePath, remainingPath, upstreamURL.Path)
	upstreamURL.RawQuery = r.URL.RawQuery

	// Send sentBody, the body as the filters left it, from a bytes.Reader so the
	// request carries its length. Behind an io.NopCloser (as r.Body is) Go
	// sees no length and sends the body chunked over HTTP/1.1, or with no
	// content-length over HTTP/2, which some upstreams refuse (Anthropic on
	// Azure AI Foundry: 400 no_content_length_header; TAS-82). It also sets
	// GetBody, so the transport can resend the body on a retry.
	limits := p.limitStream(r)
	defer limits.release()
	upstreamReq, err := http.NewRequestWithContext(limits.ctx, r.Method, upstreamURL.String(), bytes.NewReader(sentBody))
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "failed to create upstream request for streaming", err, false)
		return
	}
	// Clear the Auth header, some vendors don't use it for auth and return error if its present(e.g Google AI)
	r.Header.Del("Authorization")
	upstreamReq.Header = r.Header.Clone()
	// As the REST director: the client's credentials, account selectors,
	// cookies and network details never reach the vendor.
	p.stripClientHeaders(upstreamReq.Header)
	// The length is upstreamReq.ContentLength; the caller's framing headers
	// describe the body before any filter rewrote it.
	upstreamReq.Header.Del("Content-Length")
	upstreamReq.Header.Del("Transfer-Encoding")
	// The loopback failover marker is ours alone; never show it to a vendor.
	stripFailoverHeaders(upstreamReq.Header)
	// Nor the X-Tyk-* agent tracing headers, in every edition.
	declared.StripTracingHeaders(upstreamReq.Header)
	// The gateway reads every stream: its landmarks (stream_landmarks.go)
	// and, with them, response filters (TAS-94 D2/D3) and rewrites. Without
	// the caller's Accept-Encoding the transport asks for gzip itself and
	// decompresses, so a vendor that compresses streams is read as text
	// and relayed uncompressed.
	upstreamReq.Header.Del("Accept-Encoding")
	upstreamReq.Host = upstreamURL.Host
	// Continue the trace into the upstream under the call's client span, as
	// the non-streaming director does.
	upstreamReq, upstreamCall := startClientSpan(upstreamReq, llm)
	defer upstreamCall.abandon()
	injectUpstreamTrace(upstreamReq.Context(), upstreamReq.Header, llm)
	if err := p.setVendorAuthHeader(upstreamReq, llm); err != nil {
		status, msg := http.StatusInternalServerError, "failed to set vendor auth header for streaming"
		if credMsg, ok := vendorCredentialErrorMessage(err); ok {
			status, msg = http.StatusBadGateway, credMsg
		}
		respondWithError(w, status, msg, err, false)
		return
	}

	client := &http.Client{
		Transport: upstreamTransport,
		// A vendor's redirect goes back to the client as it came, as on the
		// REST path (httputil.ReverseProxy never follows one): following it
		// would resend the request, credential included, to a host the
		// outbound policy never checked.
		CheckRedirect: neverFollowRedirects,
	}
	// From here every exit completes the stream for the response hooks; a
	// transport error with no response does so with the status the client got.
	sc := p.newStreamCompletion(r, llm, app, reqBody)
	defer func() { sc.complete(respStatus, nil, nil, 0) }()
	resp, err := limits.answered(client.Do(upstreamReq))
	if err != nil {
		respStatus = loopbackAwareTransportStatus(r, err)
		end := failedStreamEnd(r, err)
		noteStreamEnd(r, string(llm.Vendor), end)
		tellOuterHop(r, end)
		// No response arrived, but the request was made and failed: record it,
		// as the REST path's ErrorHandler does, so a vendor outage shows in
		// analytics. /ai/ and the unified /v1 route through here too.
		status := respStatus
		p.goAnalyzeFor(r, func() {
			p.analyzeStreamingResponse(llm, app, r, status, upstreamFailureBody(status, err), reqBody, nil, time.Now(), "")
		})
		respondWithError(w, respStatus, upstreamErrorMessage("failed to make upstream request for streaming", err), err, false)
		return
	}
	defer resp.Body.Close()
	decodeStream(resp) // first: the rewrite needs a plain body
	p.refuseSwitched(w, r, llm, app, resp)
	chain.rewriteResponse(resp)

	// An upstream may ignore stream:true and answer with one JSON object
	// (TAS-94 D3). The Content-Type decides, not the request: such an answer
	// is screened whole, as on the REST route (a block answers 400), and then
	// relayed as it came.
	screenedWhole := false
	if p.hasResponseFilters(llm) && resp.StatusCode >= 200 && resp.StatusCode <= 299 {
		body, large, whole, err := plainJSONAnswer(resp, p.config.maxResponseBytes())
		if err != nil {
			respStatus = loopbackAwareTransportStatus(r, err)
			end := failedStreamEnd(r, err)
			noteStreamEnd(r, string(llm.Vendor), end)
			tellOuterHop(r, end)
			status := respStatus
			p.goAnalyzeFor(r, func() {
				p.analyzeStreamingResponse(llm, app, r, status, upstreamFailureBody(status, err), reqBody, nil, time.Now(), "")
			})
			respondWithError(w, respStatus, upstreamErrorMessage("failed to read upstream response", err), err, false)
			return
		}
		if large != nil {
			respStatus = p.refuseLargeAnswer(w, r, llm, app, large, resp.StatusCode, reqBody)
			p.checkLogOnly(logOnly, answerCopy{tooLarge: true}, r)
			sc.truncated = true
			sc.complete(respStatus, resp.Header, nil, 0)
			return
		}
		if whole {
			blocked, blockMsg, ferr := ExecuteBufferedResponseFilters(llm, p.gatewayService,
				BufferedResponse{Body: body, Format: requestFilterFormatFor(r, llm), RequestBody: reqBody}, resp.StatusCode, r)
			if ferr != nil {
				// As on the REST route: a script filter error fails open.
				logger.Log.Error().Ctx(r.Context()).Msgf("Response filter execution failed: %v", ferr)
			} else if blocked {
				recordPolicyBlock(r.Context(), "response_filter", "filter")
				respStatus = http.StatusBadRequest
				respondWithError(w, http.StatusBadRequest, blockMsg, nil, false)
				p.checkLogOnly(logOnly, answerCopy{status: resp.StatusCode, body: body,
					dialect: streamDialect(requestFilterFormatFor(r, llm)), request: reqBody}, r)
				blockedResponseBody := fmt.Sprintf(`{"filter_blocked":true,"block_reason":%q,"original_response":%s}`, blockMsg, string(body))
				p.goAnalyzeFor(r, func() {
					p.analyzeResponse(llm, app, http.StatusBadRequest, []byte(blockedResponseBody), reqBody, r)
				})
				sc.complete(http.StatusBadRequest, resp.Header, body, 0)
				return
			}
			resp.Body = io.NopCloser(bytes.NewReader(body))
			screenedWhole = true
		}
	}

	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	hasResponseFilters := p.hasResponseFilters(llm) && !screenedWhole
	if hasResponseFilters || sendsStreamTokensUsed(r) {
		// A block holds or ends the stream early and adds an error event,
		// so the upstream's length is not the client's; and a response
		// with a length cannot carry the token count's trailer.
		w.Header().Del("Content-Length")
	}
	if p.responseHookManager != nil && p.hasResponseHooks() {
		p.executeStreamingHeaderHooks(w.Header(), r, llm, app)
	}
	respStatus = resp.StatusCode
	w.WriteHeader(resp.StatusCode)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	dialect := streamDialect(requestFilterFormatFor(r, llm))
	// The stream landmarks (stream_landmarks.go): the provider side on the
	// upstream's events. Behind the response filters the caller's bytes
	// are not the upstream's reads, so the caller side is read on the
	// writes.
	landmarks := newStreamLandmarks(timing, resp.Header.Get("Content-Type"), resp.Header.Get("Content-Encoding"), dialect)
	if hasResponseFilters {
		w = newCallerMarkWriter(w, timing, resp.Header.Get("Content-Type"), dialect)
	}

	limit := p.config.maxResponseBytes()
	kept := newKeptStream(limit, resp.Header.Get("Content-Type"), dialect, IsInternalHop(r))
	defer func() {
		p.checkLogOnlyKept(logOnly, kept, answerCopy{status: resp.StatusCode,
			contentType: resp.Header.Get("Content-Type"), encoding: resp.Header.Get("Content-Encoding"),
			stream: true, dialect: dialect, request: reqBody}, r)
	}()
	buffer := make([]byte, streamReadSize)
	var lastRead []byte // for a vendor's parser that reads the last chunk
	isErr := false
	// clientGone is set when a write to the caller fails. The upstream still
	// answered and billed for the tokens, so the exchange is logged with what
	// arrived; only an upstream failure (isErr) leaves it out. The /ai/
	// loopback makes this ordinary rather than rare: its driver closes the
	// connection as soon as it has the finish event, so the last write here
	// routinely fails after a complete response.
	clientGone := false
	// upstreamBroke is set when the upstream's connection failed, or a gateway
	// limit passed, in the middle of the stream. The client's then ends the
	// same way (abortStream).
	upstreamBroke := false
	end := streamCompleted
	chunkIndex := 0
	framer := newEventFramer(resp.Header.Get("Content-Type"))
	// sent: how much of the stream the client has. blockEnding ends the
	// stream it was written to; cause is why the filters could not read the
	// answer, or nil (blockIsFinal).
	sent := 0
	// An error answer goes out as it came: it is no reply for the filters.
	screened := hasResponseFilters && screenedStatus(resp.StatusCode)
	soFar := sync.OnceValue(func() *streamSoFar {
		return dialect.readSoFar(resp.Header.Get("Content-Type"), kept.bytes(), sent, screened)
	})
	blockEnding := func(msg string, cause error) []byte {
		var so *streamSoFar
		// What the client has open can't be told from a part of the stream.
		if !kept.past && (cause != nil || framer.wire == wireSSE && !IsInternalHop(r)) {
			so = soFar()
		}
		final := blockIsFinal(so, cause)
		if IsInternalHop(r) {
			so = nil // the outer hop ends the client's stream
		}
		if sent == 0 {
			framer.opened = false // the client has no part of a JSON array
		}
		return dialect.blockEvent(framer, msg, so, final)
	}
	// The text the response filters read, and what they could not.
	textBuffer := newStreamText(dialect)
	r = withStreamChecks(r)
	// A stream cut short is charged from what arrived (analyzeCutStream).
	cut := cutStream{upstreamStatus: resp.StatusCode, contentType: resp.Header.Get("Content-Type"), contentEncoding: resp.Header.Get("Content-Encoding"), dialect: dialect}
	// leftMidStream: the client hung up before the answer's end arrived. Then
	// nothing more is sent, and only the text it was sent is still checked
	// (ExecuteLeftResponseFilters). A client that hung up after the end has the
	// answer, whose last check is still due.
	leftMidStream := func() bool {
		return (clientGone || errors.Is(r.Context().Err(), context.Canceled)) && !kept.ended(cut)
	}
	// checkRest is for a stream that a block or the upstream ends: the text the
	// client has may be more than each guardrail has read (goCheckRest).
	checkRest := func() { p.goCheckRest(llm, resp.StatusCode, chunkIndex, textBuffer, upstreamBroke, r) }
	// Streamed tool calls are held until classified only when a response
	// guardrail scans tool calls (stream_toolcalls.go).
	var hold *toolCallHold
	if hasResponseFilters && responseFiltersScanToolCalls(llm) {
		hold = newToolCallHold(dialect)
		hold.chat.Limit = limit
	}

	for {
		n, readErr := resp.Body.Read(buffer)
		if n > 0 {
			readAt := time.Now()
			// The first chunk off the upstream is the first token as far as the
			// caller is concerned; markFirstChunk ignores every later call.
			if timing.markFirstChunk(readAt); chunkIndex == 0 {
				if ttft, ok := timing.timeToFirstToken(); ok {
					noteFirstToken(r, ttft)
				}
			}

			chunk := buffer[:n]
			lastRead = append(lastRead[:0], chunk...)
			kept.add(chunk)
			if kept.past {
				cut.past, cut.text, sc.truncated = true, kept.text, true
			}
			// What the read's events carry, for the caller side once it is
			// relayed (pass-through only).
			var tokens tokenMask

			// With response filters, only whole events go on, once the
			// filters have seen their text (see stream_events.go).
			if !hasResponseFilters && kept.tooLargeToCollect() {
				end, isErr, upstreamBroke = streamTooLarge, true, true
				break
			}
			if hasResponseFilters {
				events := framer.feed(chunk)
				landmarks.observeEvents(events, readAt)
				if leftMidStream() {
					for _, ev := range events {
						textBuffer.observe(ev)
					}
					clientGone, end = true, goneStreamEnd(r)
					break
				}
				chunk = nil
				var delta strings.Builder
				var release []byte
				for _, ev := range events {
					delta.WriteString(textBuffer.observe(ev))
					if screened {
						ev, _ = screenFailure(framer.wire, ev)
					}
					if hold == nil {
						textBuffer.pass(nil)
						release = append(release, ev.raw...)
						continue
					}
					now, ready := hold.observe(ev)
					release = append(release, now...)
					if !ready {
						textBuffer.pass(hold)
						continue
					}
					held, calls, overflow := hold.take()
					tcBlocked, tcMsg, tcErr := classifyHeldCalls(llm, p.gatewayService, calls, overflow, reqBody, string(dialect), resp.StatusCode, r)
					if tcErr != nil {
						logger.Log.Error().Ctx(r.Context()).
							Msgf("Tool call filter error on a stream: %v", tcErr)
					}
					if tcBlocked {
						// The flagged call's events are never sent, those before it are.
						recordPolicyBlock(r.Context(), "response_filter", "filter")
						logger.Log.Warn().Ctx(r.Context()).
							Msgf("Streamed tool call blocked by filter: %s", tcMsg)
						if release = releaseBeforeBlock(llm, textBuffer, release, resp.StatusCode, r); len(release) > 0 {
							w.Write(release)
							sent += len(release)
						}
						markStreamBlocked(w, r, tcMsg)
						w.Write(blockEnding(tcMsg, nil))
						if f, ok := w.(http.Flusher); ok {
							f.Flush()
						}
						isErr = true
						blockedResponseBody := buildFilterBlockedAnalyticsBody(tcMsg, chunkIndex, string(kept.bytes()))
						p.goAnalyzeFor(r, func() {
							p.analyzeCutStream(llm, app, upstreamReq, cut.because(cutBlocked), http.StatusBadRequest, blockedResponseBody, kept.bytes(), reqBody, [][]byte{lastRead})
						})
						checkRest()
						sc.complete(http.StatusBadRequest, resp.Header, kept.bytes(), chunkIndex)
						return
					}
					textBuffer.pass(hold)
					release = append(release, held...)
				}
				if heldToScreen(textBuffer, hold, framer) > limit || kept.tooLargeToCollect() {
					// What the filters can't be given is not sent either.
					end, isErr, upstreamBroke = streamTooLarge, true, true
					break
				}
				blocked, blockMsg, filterErr := false, "", error(nil)
				var unread error
				if len(events) > 0 {
					unread = textBuffer.unreadableNow()
					blocked, blockMsg, filterErr = ExecuteStreamTextFilters(llm, p.gatewayService, delta.String(), unread, resp.StatusCode, chunkIndex, textBuffer.String(), r)
				}
				if filterErr != nil {
					logger.Log.Error().Ctx(r.Context()).
						Msgf("Response filter execution error on chunk %d: %v", chunkIndex, filterErr)
					// Fail open on error - continue streaming
				} else if blocked {
					recordPolicyBlock(r.Context(), "response_filter", "filter")
					// Blocked mid-stream: nothing of this read is sent, neither
					// the event that tripped it nor a clean one before it; the
					// stream ends with the vendor's error event.
					logger.Log.Warn().Ctx(r.Context()).
						Msgf("Streaming response blocked by filter at chunk %d: %s", chunkIndex, blockMsg)
					markStreamBlocked(w, r, blockMsg)
					w.Write(blockEnding(blockMsg, unread))
					if f, ok := w.(http.Flusher); ok {
						f.Flush()
					}
					isErr = true
					// Log with 400 status and include both the block reason and partial LLM response for audit trail
					blockedResponseBody := buildFilterBlockedAnalyticsBody(blockMsg, chunkIndex, string(kept.bytes()))
					p.goAnalyzeFor(r, func() {
						p.analyzeCutStream(llm, app, upstreamReq, cut.because(cutBlocked), http.StatusBadRequest, blockedResponseBody, kept.bytes(), reqBody, [][]byte{lastRead})
					})
					checkRest()
					sc.complete(http.StatusBadRequest, resp.Header, kept.bytes(), chunkIndex)
					return
				}
				chunk = textBuffer.release(release)
			} else {
				if kept.past {
					landmarks = nil // they read the whole stream: not measured
				}
				if landmarks != nil {
					tokens = landmarks.observeBody(kept.bytes(), readAt)
				}
			}

			// Filter passed or no filters - write chunk to client
			if len(chunk) > 0 {
				textBuffer.sent = textBuffer.passed // a write that fails may have sent some of it
				if _, werr := w.Write(chunk); werr != nil {
					clientGone, end = true, goneStreamEnd(r)
					break
				}
				sent += len(chunk)
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				timing.markCaller(tokens, time.Now())
				chunkIndex++
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			end = failedStreamEnd(r, readErr)
			if end == streamClientLeft || end.timedOut() && errors.Is(r.Context().Err(), context.Canceled) {
				// The caller hung up: the server cancelled the request
				// context, which cancelled the upstream read with it. That is
				// the usual way a departed client shows up here, before any
				// write to it has a chance to fail.
				clientGone = true
			} else {
				isErr, upstreamBroke = true, true
			}
			break
		}
	}
	// The stream is complete: evaluate the whole response once. Per-chunk
	// runs can skip a short response entirely (a script's buffer threshold, a
	// guardrail's cadence), and a credential in a two-chunk answer is still a
	// leak worth recording. Everything is already with the client, so a block
	// here ends the stream with an error event and logs a blocked response.
	// A last event with no terminator is read now, and released only if the
	// final evaluation passes.
	var tail []byte
	if !hasResponseFilters {
		// A last event with no terminator was relayed with its read.
		now := time.Now()
		timing.markCaller(landmarks.finish(kept.bytes(), now), now)
	}
	if hasResponseFilters {
		if ev := framer.flush(); ev != nil {
			landmarks.observeEvents([]streamEvent{*ev}, time.Now())
			textBuffer.observe(*ev)
			last := *ev
			if screened {
				last, _ = screenFailure(framer.wire, last)
			}
			tail = last.raw
			if hold != nil {
				tail, _ = hold.observe(last)
			}
		}
	}
	unsent := upstreamBroke && (end == streamTooLarge || unsentEvents(framer, hold, textBuffer, tail))
	unfinished := hasResponseFilters && leftMidStream()
	// Calls still held when the stream ends are classified now; after an
	// upstream failure they are not released at all.
	if hold != nil && hold.holding {
		held, calls, overflow := hold.take()
		if !isErr && !unfinished {
			tcBlocked, tcMsg, tcErr := classifyHeldCalls(llm, p.gatewayService, calls, overflow, reqBody, string(dialect), resp.StatusCode, r)
			if tcErr != nil {
				logger.Log.Error().Ctx(r.Context()).Msgf("Tool call filter error at end of stream: %v", tcErr)
			}
			if tcBlocked {
				recordPolicyBlock(r.Context(), "response_filter", "filter")
				if !clientGone {
					markStreamBlocked(w, r, tcMsg)
					w.Write(blockEnding(tcMsg, nil))
					if f, ok := w.(http.Flusher); ok {
						f.Flush()
					}
				}
				blockedResponseBody := buildFilterBlockedAnalyticsBody(tcMsg, chunkIndex, string(kept.bytes()))
				p.goAnalyzeFor(r, func() {
					p.analyzeCutStream(llm, app, upstreamReq, cut.because(cutBlocked), http.StatusBadRequest, blockedResponseBody, kept.bytes(), reqBody, [][]byte{lastRead})
				})
				checkRest()
				sc.complete(http.StatusBadRequest, resp.Header, kept.bytes(), chunkIndex)
				return
			}
			tail = append(held, tail...)
		}
	}
	if !isErr && hasResponseFilters {
		unread := textBuffer.unreadableAtEnd()
		if unread != nil && screened && !unfinished {
			if failure := soFar().vendorFailure(unread); failure != nil {
				// The upstream failed before it showed anything: its own
				// error ends the stream, and nothing is blocked. What was
				// held and not read stays back when a guardrail fails closed.
				failsClosed := responseGuardrailFailsClosed(llm, resp.StatusCode, unread)
				unread = nil
				if failsClosed {
					textBuffer.takeHeld()
					tail = failure
				}
			}
		}
		blocked, blockMsg, filterErr := false, "", error(nil)
		if unfinished {
			_ = resp.Body.Close() // the vendor need not go on meanwhile
			blocked, blockMsg, filterErr = ExecuteLeftResponseFilters(llm, p.gatewayService, resp.StatusCode, chunkIndex, textBuffer, r)
		} else {
			blocked, blockMsg, filterErr = ExecuteFinalResponseFilters(llm, p.gatewayService, resp.StatusCode, chunkIndex, textBuffer.String(), unread, r)
		}
		if filterErr != nil {
			logger.Log.Error().Ctx(r.Context()).
				Msgf("Response filter execution error at end of stream: %v", filterErr)
		} else if blocked {
			recordPolicyBlock(r.Context(), "response_filter", "filter")
			logger.Log.Warn().Ctx(r.Context()).
				Msgf("Streaming response blocked by filter at end of stream: %s", blockMsg)
			if !clientGone {
				markStreamBlocked(w, r, blockMsg)
				w.Write(blockEnding(blockMsg, unread))
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
			}
			isErr = true
			blockedResponseBody := buildFilterBlockedAnalyticsBody(blockMsg, chunkIndex, string(kept.bytes()))
			p.goAnalyzeFor(r, func() {
				p.analyzeCutStream(llm, app, upstreamReq, cut.because(cutBlocked), http.StatusBadRequest, blockedResponseBody, kept.bytes(), reqBody, [][]byte{lastRead})
			})
			if !unfinished { // else it was just done
				checkRest()
			}
			sc.complete(http.StatusBadRequest, resp.Header, kept.bytes(), chunkIndex)
			return
		}
	}
	if !isErr && hasResponseFilters {
		// Events held because the stream showed no text go out once the
		// final pass has passed them.
		tail = append(textBuffer.takeHeld(), tail...)
	}
	if unsent {
		// The filters have not read what is left.
		tail = nil
	}
	if upstreamBroke {
		checkRest()
	}
	if len(tail) > 0 && !clientGone {
		w.Write(tail)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
	// A client that has the whole answer, its end included, has lost nothing.
	lost := false
	if upstreamBroke {
		lost = unsent || !streamWhole(kept.bytes(), cut)
	} else if !kept.ended(cut) {
		if !clientGone {
			// The upstream closed the stream cleanly but before its end event:
			// it was cut short, as if the connection had broken.
			end = streamVendorBroke
		}
		isErr = end.cutOff()
		lost = isErr
	} else {
		end = streamCompleted
	}
	noteStreamEnd(r, string(llm.Vendor), end)
	if lost {
		tellOuterHop(r, end)
	}
	if !isErr {
		markStreamTokensUsed(w, r, string(llm.Vendor), resp.Header.Get("Content-Encoding"), kept.bytes())
		p.goAnalyzeFor(r, func() {
			if clientGone {
				// The caller hung up, and the upstream was not read to its
				// end: its usage event may not have arrived.
				p.analyzeCutStream(llm, app, withUpstreamContentType(upstreamReq, resp), cut.because(cutClientGone), resp.StatusCode, nil, kept.bytes(), reqBody, [][]byte{lastRead})
				return
			}
			analyzeEndedStream(p.gatewayService, llm, app, cut, kept.bytes(), reqBody, withUpstreamContentType(upstreamReq, resp), [][]byte{lastRead}, time.Now())
		})

		// Execute OnStreamComplete hook for plugins (e.g., caching)
		sc.complete(resp.StatusCode, resp.Header, kept.bytes(), chunkIndex)
	} else {
		// The upstream broke off mid-stream, or a limit passed: the client has
		// a truncated stream, which no cache may store. What it generated so
		// far is still billed by the vendor, and charged here.
		p.goAnalyzeFor(r, func() {
			p.analyzeCutStream(llm, app, withUpstreamContentType(upstreamReq, resp), cut.because(end.cutReason()), end.logStatus(), nil, kept.bytes(), reqBody, [][]byte{lastRead})
		})
		sc.complete(end.logStatus(), resp.Header, kept.bytes(), chunkIndex)
	}
	if upstreamBroke && lost {
		abortStream(w, r)
	}
}

// buildFilterBlockedErrorChunk builds the JSON error chunk sent to the client
// when a response filter blocks a stream. Constructed via encoding/json so
// filter messages containing quotes cannot break the payload.
func buildFilterBlockedErrorChunk(blockMsg string) []byte {
	chunk, err := json.Marshal(map[string]string{
		"error": blockText(blockMsg),
	})
	if err != nil {
		return []byte(`{"error":"Response blocked by filter"}`)
	}
	return chunk
}

// buildFilterBlockedAnalyticsBody builds the analytics/audit payload recorded
// when a streaming response is blocked mid-stream. The partial response is
// encoded as a JSON string — it is usually raw SSE text, not JSON.
func buildFilterBlockedAnalyticsBody(blockMsg string, chunkIndex int, partialResponse string) []byte {
	body, err := json.Marshal(map[string]interface{}{
		"filter_blocked":   true,
		"block_reason":     blockMsg,
		"chunk_index":      chunkIndex,
		"partial_response": partialResponse,
	})
	if err != nil {
		return []byte(`{"filter_blocked":true}`)
	}
	return body
}

// executeOnStreamComplete calls the OnStreamComplete hook for streaming responses
func (p *Proxy) executeOnStreamComplete(r *http.Request, resp *http.Response, llm *models.LLM, app *models.App, accumulatedResponse []byte, truncated bool, reqBody []byte, chunkCount int) {
	// Get canonical request ID from context
	requestID := ""
	if reqID := r.Context().Value("request_id"); reqID != nil {
		requestID = reqID.(string)
	}

	pluginCtx := responsePluginContext(requestID, r, llm, app)

	// Add vendor to metadata for SSE format detection
	pluginCtx.Metadata["vendor"] = string(llm.Vendor)
	if truncated {
		// Over Config.MaxResponseBytes: the plugin gets no body.
		pluginCtx.Metadata["response_truncated"] = "true"
	}

	// Convert response headers to map
	headers := make(map[string]string)
	for key, values := range resp.Header {
		if len(values) > 0 {
			headers[key] = values[0]
		}
	}

	// Create stream complete request
	streamReq := &StreamCompleteRequest{
		AccumulatedResponse: accumulatedResponse,
		Headers:             headers,
		StatusCode:          resp.StatusCode,
		Context:             pluginCtx,
		ChunkCount:          chunkCount,
		RequestBody:         reqBody,
	}

	// The request's values (its trace, for log correlation) without its
	// cancellation, which the hooks never had.
	ctx := context.WithoutCancel(r.Context())
	streamResp, err := p.responseHookManager.ExecuteOnStreamComplete(ctx, streamReq)
	if err != nil {
		logger.Log.Error().Ctx(r.Context()).Msgf("Stream complete hook failed: %v", err)
		return
	}

	if streamResp.Cached {
		logger.Log.Debug().Ctx(r.Context()).Msgf("Streaming response cached for request %s", requestID)
	}
}

// handleUnifiedLLMRequest is a unified handler that automatically routes to either
// handleLLMRequest (REST) or handleStreamingLLMRequest (streaming) based on the
// streaming intent detected by streamDetectionMiddleware
func (p *Proxy) handleUnifiedLLMRequest(w http.ResponseWriter, r *http.Request) {
	// Get streaming decision from context (set by streamDetectionMiddleware)
	isStreaming, ok := r.Context().Value("is_streaming_request").(bool)
	if !ok {
		// This should never happen if middleware is properly configured
		log.Error().Ctx(r.Context()).Msg("Streaming detection context missing in unified handler")
		respondWithError(w, http.StatusInternalServerError, "Internal routing error", nil, false)
		return
	}

	// Rewrite the URL path from /llm/call/{slug}/... to /llm/rest/{slug}/... or /llm/stream/{slug}/...
	// This allows the existing handlers to correctly strip the prefix when forwarding to vendors
	vars := mux.Vars(r)
	llmSlug := vars["llmSlug"]

	// Clone the request to avoid modifying the original
	r = r.Clone(r.Context())

	originalPath := r.URL.Path
	if isStreaming {
		// Rewrite path from /llm/call/{slug}/... to /llm/stream/{slug}/...
		rewriteLLMPathPrefix(r.URL, fmt.Sprintf("/llm/call/%s", llmSlug), fmt.Sprintf("/llm/stream/%s", llmSlug))
		log.Debug().Ctx(r.Context()).
			Str("original_path", originalPath).Str("rewritten_path", r.URL.Path).Str("llm_slug", llmSlug).
			Msg("Unified handler routing to streaming")
		p.handleStreamingLLMRequest(w, r)
	} else {
		// Rewrite path from /llm/call/{slug}/... to /llm/rest/{slug}/...
		rewriteLLMPathPrefix(r.URL, fmt.Sprintf("/llm/call/%s", llmSlug), fmt.Sprintf("/llm/rest/%s", llmSlug))
		log.Debug().Ctx(r.Context()).
			Str("original_path", originalPath).Str("rewritten_path", r.URL.Path).Str("llm_slug", llmSlug).
			Msg("Unified handler routing to REST")
		p.handleLLMRequest(w, r)
	}
}

// goCheckRest is checkRest for a stream that a filter blocked, and
// ExecuteLeftResponseFilters for one the upstream broke off. It does not hold
// up the client, whose stream ends when the handler returns. What it finds is
// recorded; the call stays what it is. The stream's handler calls it once at
// most: two at a time would share what is noted as checked.
func (p *Proxy) goCheckRest(llm *models.LLM, statusCode, chunkIndex int, text *streamText, broke bool, r *http.Request) {
	if !hasResponseFilterList(llm) || text.Len() == 0 {
		return
	}
	p.goAnalyzeFor(r, func() {
		var blocked bool
		var msg string
		var err error
		if broke {
			blocked, msg, err = ExecuteLeftResponseFilters(llm, p.gatewayService, statusCode, chunkIndex, text, r)
		} else {
			blocked, msg = checkRest(llm, p.gatewayService, statusCode, chunkIndex, text.sentText(), r)
		}
		if err != nil {
			log.Error().Ctx(r.Context()).Err(err).Msg("Response filter error after the stream ended")
		}
		if blocked {
			log.Warn().Ctx(r.Context()).Str("reason", msg).Msg("Text sent before the stream ended is blocked by filter")
		}
	})
}

// goAnalyze runs post-response analysis (proxy logs, chat records, budget
// tracking) in the background and tracks it, so a shutdown or a test can wait
// for in-flight analysis with waitForAnalyzers instead of guessing with a
// sleep. The analytics handler is process-global, and a goroutine that is still
// recording when that handler is replaced or stopped is a data race.
func (p *Proxy) goAnalyze(fn func()) {
	p.analyzers.Add(1)
	go func() {
		defer p.analyzers.Done()
		fn()
	}()
}

// waitForAnalyzers blocks until every analysis goroutine started with goAnalyze
// has finished.
func (p *Proxy) waitForAnalyzers() {
	p.analyzers.Wait()
}

// WaitForAnalytics waits until the analysis of every response written so far
// has finished, or ctx is done. It runs after the response is sent, so a host
// shutting down calls it after draining its HTTP server and before stopping
// whatever the analysis records into (the analytics handler, data collection
// plugins such as the edge's analytics pulse). The hits of log-only budgets
// not recorded yet are recorded first.
func (p *Proxy) WaitForAnalytics(ctx context.Context) error {
	p.logOnlyBudgets.flush()
	done := make(chan struct{})
	go func() {
		p.analyzers.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Proxy) analyzeResponse(llm *models.LLM, app *models.App, statusCode int, body []byte, reqBody []byte, r *http.Request) {
	AnalyzeResponse(p.gatewayService, llm, app, statusCode, body, reqBody, r)
}

// vendorCredentialErrorMessage is the client message for an upstream auth
// error that means the LLM's credential is missing, refused or could not be
// turned into a token (Google's token endpoint failed), with ok false for
// any other error. These errors carry no key material and name the fix
// (the credential JSON, AI_STUDIO_VERTEX_ADC), and the /ai/ and /v1
// bridges relay only the message, so it includes the error text. Every
// gateway route answers it with 502.
func vendorCredentialErrorMessage(err error) (string, bool) {
	if errors.Is(err, vertexVendor.ErrTokenMint) || errors.Is(err, vertexVendor.ErrNoCredential) ||
		errors.Is(err, vertexVendor.ErrInvalidCredential) {
		return "LLM credential not usable: " + err.Error(), true
	}
	return "", false
}

// authAtRoundTrip reports whether the vendor's auth header is set by the
// transport instead of the REST director. Bedrock signs the final request
// (SigV4). Vertex mints a Google access token, which can fail; the director
// cannot answer an error, so a failure there would send the request
// unauthenticated, while the transport's error answers 502.
func authAtRoundTrip(llm *models.LLM) bool {
	return llm.Vendor == models.BEDROCK || llm.Vendor == models.VERTEX
}

func (p *Proxy) setVendorAuthHeader(r *http.Request, llm *models.LLM) error {
	return switches.SetVendorAuthHeader(r, llm)
}
func (p *Proxy) GetDatasource(name string) (*models.Datasource, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	ds, ok := p.datasources[name]
	return ds, ok
}
func (p *Proxy) GetLLM(name string) (*models.LLM, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	llm, ok := p.llms[name]
	return llm, ok
}
// screenProxyRequestByVendor runs the LLM's request filters over the native
// pass-through request and then the vendor's own screening. On success r.Body
// holds the body as the filters left it, so anything that logs the request
// afterwards must re-read it rather than reuse a copy taken before this call.
func (p *Proxy) screenProxyRequestByVendor(llm *models.LLM, r *http.Request, isStreamingChannel bool) error {
	bodyBytes, err := helpers.CopyRequestBody(r)
	if err != nil {
		return err
	}

	// Extract model from context (set by modelValidationMiddleware)
	modelName, _ := r.Context().Value("model_name").(string)

	format := requestFilterFormatFor(r, llm)
	bodyBytes, err = p.runRequestFilters(llm, r, bodyBytes, format, modelName)
	if err != nil {
		return err
	}

	// Update request body with final modified payload
	r.Body = io.NopCloser(bytes.NewBuffer(bodyBytes))
	r.ContentLength = int64(len(bodyBytes))

	v, ok := switches.VendorMap[llm.Vendor]
	if !ok {
		return fmt.Errorf("vendor not found")
	}
	return v().ProxyScreenRequest(llm, r, isStreamingChannel)
}

// requestFilterFormat names the wire shape of a request body for the message
// extractor and reconstructor registries. The native /llm/ pass-through uses
// the LLM's own vendor name; the /ai/ and /anthropic/ bridges carry OpenAI- and
// Anthropic-shaped bodies to a Bedrock LLM and must say so, or the filters
// would be handed a Converse-format extractor for an OpenAI body.
const (
	requestFilterFormatOpenAI    = requestformat.OpenAI
	requestFilterFormatAnthropic = requestformat.Anthropic
)

// requestFilterFormatFor is the filter format of a request on the native
// pass-through: the LLM's vendor, a decision format for a decision request
// (not chat-shaped whatever its vendor; see decisions_filters.go), or the
// format a native chain hook names when the body is not the vendor's chat
// shape (OpenAI's Responses API). A buffered response is read in the same
// format. requestformat.For decides, so gateway plugins resolve the same
// format from the vendor, method, path and endpoint.
func requestFilterFormatFor(r *http.Request, llm *models.LLM) string {
	return requestformat.For(string(llm.Vendor), r.Method, r.URL.Path, switches.UpstreamEndpoint(llm))
}

// hasRequestFilters reports whether llm has at least one request-side filter.
func (p *Proxy) hasRequestFilters(llm *models.LLM) bool {
	return llm.HasRequestFilters()
}

// runRequestFilters runs llm's request filters (response filters are skipped)
// in chain over bodyBytes, which is shaped as format, and returns the body as
// the last filter left it. A block or a script error is returned as an error:
// request filters fail closed. The request itself is not modified; callers
// decide what to do with the returned body.
func (p *Proxy) runRequestFilters(llm *models.LLM, r *http.Request, bodyBytes []byte, format, modelName string) ([]byte, error) {
	return p.runRequestFiltersWith(requestFilterRunners(llm), llm, r, bodyBytes, format, modelName, nil)
}

// requestFilterRunner is one of an LLM's request filters, ready to run.
type requestFilterRunner struct {
	filter *models.Filter
	runner scripting.FilterRunner
}

// filterRequestID is the request id filters see: the gateway's own
// (pkg/requestid, answered in X-Tyk-AI-Request-ID), so a compliance event and
// a guardrail provider's log name the request the client saw.
func filterRequestID(r *http.Request) string {
	id, _ := RequestIDs(r)
	return id
}

func filtersIn(runners []requestFilterRunner) []*models.Filter {
	out := make([]*models.Filter, len(runners))
	for i, rf := range runners {
		out[i] = rf.filter
	}
	return out
}

// enforces reports whether one of runners can refuse or change a request.
func enforces(runners []requestFilterRunner) bool {
	return slices.ContainsFunc(runners, func(rf requestFilterRunner) bool { return !rf.filter.LogOnly() })
}

// requestFilterRunners builds llm's request filters (response filters are
// skipped) in chain order. The runners may be built once and reused for many
// bodies, including from several goroutines at once, such as for every item of
// a batch.
func requestFilterRunners(llm *models.LLM) []requestFilterRunner {
	var runners []requestFilterRunner
	for _, filter := range llm.Filters {
		// Skip response filters - they only execute on responses
		if filter.ResponseFilter {
			continue
		}
		runners = append(runners, requestFilterRunner{filter: filter, runner: scripting.NewFilterRunner(filter)})
	}
	return runners
}

// runRequestFiltersWith is runRequestFilters with the runners built by the
// caller (see requestFilterRunners). extraCtx entries are added to the
// script context, such as a batch item's custom_id; they never replace the
// entries the gateway sets.
func (p *Proxy) runRequestFiltersWith(runners []requestFilterRunner, llm *models.LLM, r *http.Request, bodyBytes []byte, format, modelName string, extraCtx map[string]interface{}) (_ []byte, err error) {
	if len(runners) == 0 {
		return bodyBytes, nil
	}
	_, span := startPhase(r.Context(), spanFilters)
	defer streamTimingFrom(r.Context()).timePhase(phaseFilters, time.Now())
	defer func() { endFiltersPhase(span, len(runners), err) }()

	// A JSON body with a repeated key reads differently to different parsers
	// (Go keeps the last copy, a vendor may keep the first), so no filter can
	// know which copy the vendor reads. Every entry point that screens a body
	// (the pass-through, the Bedrock bridges, native API items, the edge)
	// comes through here.
	if err := segments.CheckKeys(bodyBytes); errors.Is(err, segments.ErrDuplicateKey) {
		if !enforces(runners) {
			recordUnscreened(r, llm, filtersIn(runners), "proxy_request", "a JSON object in the request repeats a key", true)
			return bodyBytes, nil
		}
		return nil, fmt.Errorf("Policy error: the request could not be read for screening: %v", err)
	}

	// Extract messages using the message extractor registry
	messages, err := p.messageExtractorRegistry.Extract(format, r, bodyBytes)
	failsClosed := p.messageExtractorRegistry.FailsClosed(format)
	if err != nil {
		if failsClosed || errors.Is(err, errUnreadableMessages) {
			if !enforces(runners) {
				recordUnscreened(r, llm, filtersIn(runners), "proxy_request", "the request could not be read", true)
				return bodyBytes, nil
			}
			// Screening an empty prompt would let the whole request through.
			return nil, fmt.Errorf("Policy error: the request could not be read for screening: %v", err)
		}
		log.Warn().Ctx(r.Context()).
			Fields([]any{"vendor", llm.Vendor, "format", format, "error", err}).
			Msg("Failed to extract messages for filter")
		messages = []llms.MessageContent{} // Continue with empty messages
	}

	// Get app from context if available
	var appID uint
	if app, ok := r.Context().Value("app").(*models.App); ok {
		appID = app.ID
	}

	scriptCtx := make(map[string]interface{}, len(extraCtx)+4)
	for k, v := range extraCtx {
		scriptCtx[k] = v
	}
	scriptCtx["llm_id"] = int64(llm.ID) // Convert uint to int64 for Tengo
	scriptCtx["app_id"] = int64(appID)  // Convert uint to int64 for Tengo
	scriptCtx["request_id"] = filterRequestID(r)
	scriptCtx["client_request_id"] = requestid.ClientFromContext(r.Context())
	// Guardrail compliance events carry no excerpt of a body the LLM keeps out of the logs.
	scriptCtx["dont_log_bodies"] = llm.DontLogBodies
	// "decision" for decision-model requests, "" otherwise.
	scriptCtx["request_kind"] = string(requestKindForPath(r.URL.Path))

	// Build script input with rich context
	scriptInput := &scripting.ScriptInput{
		RawInput:   string(bodyBytes),
		Messages:   messages,
		VendorName: string(llm.Vendor),
		ModelName:  modelName,
		Context:    scriptCtx,
		IsChat:     false,
		Format:     format,
		// The caller's X-Tyk-Prompt-Template hint, for the guardrails'
		// template matching; it only orders the search.
		Ctx: templates.WithHint(r.Context(), r.Header.Get(templates.HintHeader)),
		// Shadow guardrails record their events later through this.
		RecordEvents: scripting.EventRecorder("proxy_request", appID, 0, llm.ID, string(llm.Vendor), modelName),
	}
	if len(messages) > 0 {
		scriptInput.MessageTools = p.messageExtractorRegistry.MessageTools(format, bodyBytes)
	}

	// Run REQUEST filters in chain
	var view *scriptMessages // of bodyBytes, once a script needs it
	for i, rf := range runners {
		filter := rf.filter
		in := scriptInput
		if !filter.IsGuardrail() {
			if view == nil {
				view = p.readScriptMessages(r, format, bodyBytes, scriptInput.Messages)
			}
			if view.unreadable != "" {
				if rest := runners[i:]; !enforces(rest) {
					recordUnscreened(r, llm, filtersIn(rest), "proxy_request", "the request could not be read", true)
					return bodyBytes, nil
				}
				return nil, fmt.Errorf("Policy error: the request could not be read for screening: %s", view.unreadable)
			}
			scripted := *scriptInput
			scripted.Messages, scripted.MessagesComplete, scripted.MessageTools = view.contents(), view.complete, nil
			if filter.LogOnly() {
				shown, body := view, bodyBytes
				found := len(scriptInput.Messages) > 0
				scripted.Rewritten = func(out *scripting.ScriptOutput) (string, string) {
					if !shown.usesMessages(out, body, found) {
						return out.Payload, ""
					}
					written, err := p.writeScriptMessages(r, format, shown, out.Messages, body)
					if err != nil {
						noteEditNotApplied(r, llm, filter, format, shown, out.Messages, err, true)
						return "", scriptEditNotApplied
					}
					return string(written), ""
				}
			}
			in = &scripted
		}
		output, err := rf.runner.RunScript(in, p.gatewayService)
		if err != nil {
			return nil, fmt.Errorf("script error in filter '%s': %w", filter.Name, err)
		}

		// Record any compliance events reported by the script
		scripting.RecordComplianceEvents(r.Context(), output, filter.Name, "proxy_request", appID, 0, llm.ID, string(llm.Vendor), modelName)
		recordFilterOutcome(r.Context(), filter, output)

		// Check if request should be blocked
		if output.Block {
			return nil, newPolicyBlock(r, filter.Name, output)
		}

		// Apply modifications to the request body for next filter
		// Prefer Messages array if provided, otherwise use Payload (a script's
		// payload also in the cases of usesMessages)
		if len(output.Messages) > 0 && (filter.IsGuardrail() || view.usesMessages(output, bodyBytes, len(scriptInput.Messages) > 0)) {
			var reconstructed []byte
			var err error
			if filter.IsGuardrail() {
				// Use message reconstructor to rebuild vendor-specific JSON
				reconstructed, err = p.messageReconstructorRegistry.Reconstruct(format, output.Messages, bodyBytes)
			} else if reconstructed, err = p.writeScriptMessages(r, format, view, output.Messages, bodyBytes); err != nil {
				noteEditNotApplied(r, llm, filter, format, view, output.Messages, err, false)
				refusal := editNotApplied(r, filter)
				scripting.RecordComplianceEvents(r.Context(), refusal, filter.Name, "proxy_request", appID, 0, llm.ID, string(llm.Vendor), modelName)
				recordFilterOutcome(r.Context(), filter, refusal)
				return nil, newPolicyBlock(r, filter.Name, refusal)
			}
			if err != nil {
				return nil, fmt.Errorf("failed to reconstruct request in filter '%s': %v", filter.Name, err)
			}
			if bytes.Equal(reconstructed, bodyBytes) {
				continue
			}
			scriptInput.RawInput = string(reconstructed)
			bodyBytes = reconstructed
		} else if output.Payload != "" && output.Payload != scriptInput.RawInput {
			scriptInput.RawInput = output.Payload
			bodyBytes = []byte(output.Payload)
		} else {
			continue
		}

		view = nil

		// Re-extract the messages from the new body for the filters after
		// this one, if any.
		rest := runners[i+1:]
		if len(rest) == 0 {
			break
		}
		newMessages, err := p.messageExtractorRegistry.Extract(format, r, bodyBytes)
		if err != nil && (len(scriptInput.Messages) > 0 || failsClosed || errors.Is(err, errUnreadableMessages)) {
			// The old messages are not what is sent, and a filter that
			// returns them would undo the change.
			if !enforces(rest) {
				recordUnscreened(r, llm, filtersIn(rest), "proxy_request", "the request could not be read", true)
				return bodyBytes, nil
			}
			return nil, fmt.Errorf("Policy error: the request could not be read for screening after filter '%s' changed it: %v", filter.Name, err)
		}
		scriptInput.Messages = newMessages
		scriptInput.MessageTools = p.messageExtractorRegistry.MessageTools(format, bodyBytes)
	}

	return bodyBytes, nil
}
func (p *Proxy) analyzeStreamingResponse(llm *models.LLM, app *models.App, req *http.Request, code int, fullResponse []byte, reqBody []byte, chunks [][]byte, timestamp time.Time, contentEncoding string) {
	AnalyzeStreamingResponse(p.gatewayService, llm, app, code, fullResponse, reqBody, req, chunks, timestamp, contentEncoding)
}

// analyzeCutStream records a stream the gateway stopped reading before its
// end (stream_usage.go): raw is what arrived, logCode and logBody what the
// proxy log shows (logBody nil: the stream as it arrived).
func (p *Proxy) analyzeCutStream(llm *models.LLM, app *models.App, req *http.Request, cut cutStream, logCode int, logBody, raw, reqBody []byte, chunks [][]byte) {
	analyzeCutStream(p.gatewayService, llm, app, cut, logCode, logBody, raw, reqBody, req, chunks, time.Now())
}
func readBodyWithoutConsuming(r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	r.Body = io.NopCloser(bytes.NewBuffer(body))
	return body, nil
}
func (p *Proxy) getParsedOpenAPISpec(toolModel *models.Tool) (*universalclient.Client, []string, error) {
	if toolModel.OASSpec == "" {
		return nil, nil, fmt.Errorf("tool has no OpenAPI specification")
	}

	cacheKey := fmt.Sprintf("tool_%d", toolModel.ID)

	// Check cache first
	p.openAPICacheMu.RLock()
	cache, exists := p.openAPICache[cacheKey]
	p.openAPICacheMu.RUnlock()

	// Check if cache is valid (tool version matches and cache is recent)
	cacheExpiry := 30 * time.Minute
	if exists && cache.ToolVersion == p.toolCacheVersion(toolModel) &&
		time.Since(cache.CreatedAt) < cacheExpiry {
		// Create client from cached document
		decodedSpec, err := base64.StdEncoding.DecodeString(toolModel.OASSpec)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to decode Base64 OpenAPI spec: %w", err)
		}

		client, err := universalclient.NewClient(decodedSpec, "", universalclient.WithAllowInternalHost(toolModel.AllowInternalHost))
		if err != nil {
			return nil, nil, fmt.Errorf("failed to create universalclient: %w", err)
		}

		return client, cache.Operations, nil
	}

	// Cache miss or expired - parse the spec
	decodedSpec, err := base64.StdEncoding.DecodeString(toolModel.OASSpec)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to decode Base64 OpenAPI spec: %w", err)
	}

	client, err := universalclient.NewClient(decodedSpec, "", universalclient.WithAllowInternalHost(toolModel.AllowInternalHost))
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create universalclient: %w", err)
	}

	operations, err := client.ListOperations()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list operations: %w", err)
	}

	// Update cache
	p.openAPICacheMu.Lock()
	p.openAPICache[cacheKey] = &OpenAPICache{
		Operations:  operations,
		ToolVersion: p.toolCacheVersion(toolModel),
		CreatedAt:   time.Now(),
	}
	p.openAPICacheMu.Unlock()

	return client, operations, nil
}

// toolCacheVersion fingerprints everything the cached MCP server and parsed
// spec are derived from. UpdatedAt alone is not enough: a data plane builds
// models.Tool by hand from local SQLite, and any converter that forgets the
// timestamps leaves it at the zero time, in which case a timestamp comparison
// always matches and the entry is never invalidated. Hashing the spec and the
// whitelisted operations makes the check correct regardless.
func (p *Proxy) toolCacheVersion(toolModel *models.Tool) string {
	h := sha256.New()
	fmt.Fprintf(h, "%d\x00%d\x00", toolModel.ID, toolModel.UpdatedAt.UnixNano())
	h.Write([]byte(toolModel.OASSpec))
	h.Write([]byte("\x00"))
	h.Write([]byte(strings.Join(toolModel.GetOperations(), ",")))
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (p *Proxy) generateOperationHash(toolModel *models.Tool) string {
	// Use a simple hash of the tool version and allowed operations
	// This is much faster than parsing the entire spec
	allowedOps := toolModel.GetOperations()
	if len(allowedOps) == 0 {
		return ""
	}

	// Create hash from tool version + allowed operations, and the versions
	// of the guardrails that screen its definitions, so editing one
	// rebuilds (and rescreens) the MCP server.
	hashData := fmt.Sprintf("%s:%s", p.toolCacheVersion(toolModel), strings.Join(allowedOps, ","))
	for _, f := range scripting.DefinitionScreeners(toolFilterPointers(toolModel)) {
		hashData += fmt.Sprintf(":%d@%d", f.ID, f.UpdatedAt.UnixNano())
	}
	h := sha256.New()
	h.Write([]byte(hashData))
	return fmt.Sprintf("%x", h.Sum(nil))
}
func parseNumber(val string) (interface{}, error) {
	// Try to parse as integer first
	if intVal, err := strconv.Atoi(val); err == nil {
		return intVal, nil
	}
	// Try to parse as float
	if floatVal, err := strconv.ParseFloat(val, 64); err == nil {
		return floatVal, nil
	}
	return nil, fmt.Errorf("not a valid number: %s", val)
}

func convertMCPParameterValue(val string, paramType string) interface{} {
	switch paramType {
	case "number", "integer":
		if num, err := parseNumber(val); err == nil {
			return num
		}
		return val
	case "boolean":
		if boolVal, err := strconv.ParseBool(val); err == nil {
			return boolVal
		}
		return val
	default:
		return val
	}
}

// schemaRequiredNames reads a JSON Schema "required" list. The list arrives as
// a []string when the schema was built in Go (universalclient.buildParametersSchema
// and SchemaToMap both emit that) and as a []interface{} when it came back
// through a JSON round trip. Asserting only one of the two silently dropped
// every required marker, so an MCP client saw no required parameters at all.
func schemaRequiredNames(value interface{}) []string {
	switch list := value.(type) {
	case []string:
		return list
	case []interface{}:
		names := make([]string, 0, len(list))
		for _, item := range list {
			if name, ok := item.(string); ok {
				names = append(names, name)
			}
		}
		return names
	default:
		return nil
	}
}

func flattenSchemaProperties(properties map[string]interface{}, required []string, prefix string) (map[string]map[string]interface{}, []string) {
	flattened := make(map[string]map[string]interface{})
	flattenedRequired := []string{}
	requiredSet := make(map[string]bool)

	for _, req := range required {
		requiredSet[req] = true
	}

	for key, paramDef := range properties {
		if paramDefMap, ok := paramDef.(map[string]interface{}); ok {
			paramType, _ := paramDefMap["type"].(string)
			description, _ := paramDefMap["description"].(string)

			paramName := key
			if prefix != "" {
				paramName = prefix + "_" + key
			}

			if paramType == "object" {
				// Recursively flatten nested objects
				if nestedProps, ok := paramDefMap["properties"].(map[string]interface{}); ok {
					nestedRequired := schemaRequiredNames(paramDefMap["required"])

					nestedFlattened, nestedFlattenedRequired := flattenSchemaProperties(nestedProps, nestedRequired, paramName)
					for k, v := range nestedFlattened {
						flattened[k] = v
					}

					// If parent is required, all required children become required
					if requiredSet[key] {
						flattenedRequired = append(flattenedRequired, nestedFlattenedRequired...)
					}
				}
			} else {
				// Add regular parameter
				flattened[paramName] = map[string]interface{}{
					"type":        paramType,
					"description": description,
				}

				if requiredSet[key] {
					flattenedRequired = append(flattenedRequired, paramName)
				}
			}
		}
	}

	return flattened, flattenedRequired
}

// mcpParameterOptions turns the JSON Schema an llms.Tool carries into MCP tool
// options, flattening nested objects and preserving which parameters the
// OpenAPI document marks required.
func mcpParameterOptions(parameters interface{}) []mcp.ToolOption {
	parametersSchema, ok := parameters.(map[string]interface{})
	if !ok {
		return nil
	}
	properties, ok := parametersSchema["properties"].(map[string]interface{})
	if !ok {
		return nil
	}

	required := schemaRequiredNames(parametersSchema["required"])

	// Flatten all properties (including nested objects) for MCP exposure
	flattenedParams, flattenedRequired := flattenSchemaProperties(properties, required, "")
	flattenedRequiredSet := make(map[string]bool, len(flattenedRequired))
	for _, req := range flattenedRequired {
		flattenedRequiredSet[req] = true
	}

	options := make([]mcp.ToolOption, 0, len(flattenedParams))
	for paramName, paramSchema := range flattenedParams {
		options = append(options, addMCPToolParameter(paramName, paramSchema, flattenedRequiredSet[paramName]))
	}
	return options
}

func addMCPToolParameter(paramName string, paramSchema map[string]interface{}, isRequired bool) mcp.ToolOption {
	paramType, _ := paramSchema["type"].(string)
	description, _ := paramSchema["description"].(string)

	// mcp.Description sets the key unconditionally, so passing an empty string
	// would publish `"description": ""` on every parameter that has none.
	opts := []mcp.PropertyOption{}
	if isRequired {
		opts = append(opts, mcp.Required())
	}
	if description != "" {
		opts = append(opts, mcp.Description(description))
	}

	switch paramType {
	case "number", "integer":
		return mcp.WithNumber(paramName, opts...)
	case "boolean":
		return mcp.WithBoolean(paramName, opts...)
	case "string":
		return mcp.WithString(paramName, opts...)
	default:
		// Default to string
		return mcp.WithString(paramName, opts...)
	}
}

func reconstructNestedObject(request mcp.CallToolRequest, prefix string, schema map[string]interface{}) map[string]interface{} {
	result := make(map[string]interface{})

	if properties, ok := schema["properties"].(map[string]interface{}); ok {
		for key, paramDef := range properties {
			if paramDefMap, ok := paramDef.(map[string]interface{}); ok {
				paramType, _ := paramDefMap["type"].(string)
				paramName := prefix + "_" + key

				if paramType == "object" {
					// Recursively reconstruct nested objects
					nestedObj := reconstructNestedObject(request, paramName, paramDefMap)
					if len(nestedObj) > 0 {
						result[key] = nestedObj
					}
				} else {
					// Try to get the parameter value
					if val, err := request.RequireString(paramName); err == nil {
						result[key] = convertMCPParameterValue(val, paramType)
					}
				}
			}
		}
	}

	return result
}

// The MCP annotations of an OpenAPI operation are derived in
// pkg/mcpannotations, shared with the app guardrail capability suggestion
// (services/app_capability.go).
const (
	extReadOnlyHint    = mcpannotations.ExtReadOnlyHint
	extDestructiveHint = mcpannotations.ExtDestructiveHint
	extIdempotentHint  = mcpannotations.ExtIdempotentHint
	extOpenWorldHint   = mcpannotations.ExtOpenWorldHint
)

var (
	mcpAnnotationsForMethod     = mcpannotations.ForMethod
	applyMCPAnnotationOverrides = mcpannotations.ApplyOverrides
	mcpAnnotationsForOperation  = mcpannotations.ForOperation
)

// mcpToolResultFromValue renders a tool operation result as MCP text content.
//
// universalclient.parseResponse returns a string when the operation documents
// no response schema for the status code, and a map or slice when it does. The
// map/slice case used to go through fmt's %v, which prints Go's map syntax:
// not JSON, not documented anywhere, and in map-iteration order, so it was not
// even stable between calls. Anything that is not already a string is now
// marshalled as JSON, so MCP clients see the same payload the REST endpoint
// returns for the same operation.
func mcpToolResultFromValue(operationID string, result interface{}) *mcp.CallToolResult {
	if str, ok := result.(string); ok {
		return mcp.NewToolResultText(str)
	}

	jsonData, err := json.Marshal(result)
	if err != nil {
		logger.Warnf("MCP operation %s: could not marshal result as JSON, falling back to Go formatting: %v", operationID, err)
		return mcp.NewToolResultText(fmt.Sprintf("%v", result))
	}
	return mcp.NewToolResultText(string(jsonData))
}

func (p *Proxy) getMCPServerForTool(toolModel *models.Tool, r *http.Request) (*MCPServerCache, error) {
	// Create a hash of the tool operations to detect changes
	currentOpHash := p.generateOperationHash(toolModel)
	currentVersion := p.toolCacheVersion(toolModel)

	// The slug is the public path segment (/tools/{slug}/mcp), so the SSE
	// server's base path is built from it. The cache is keyed on the tool ID
	// instead: a slug is not stable across a delete and recreate, and the
	// cached handler closures capture the tool ID, so a slug-keyed entry could
	// outlive its tool and keep calling an ID that no longer exists.
	toolSlug := slug.Make(toolModel.Name)
	cacheKey := fmt.Sprintf("%d", toolModel.ID)

	p.mcpServersMu.RLock()
	cache, exists := p.mcpServers[cacheKey]
	p.mcpServersMu.RUnlock()

	// Check if we have a valid cached server
	if exists {
		if cache.ToolVersion == currentVersion && cache.OperationHash == currentOpHash {
			// Tool hasn't changed, return cached server
			return cache, nil
		}
		// Tool has changed, we'll recreate the server below
		logger.Log.Debug().Ctx(r.Context()).
			Msgf("Tool %s (ID: %d) has changed, recreating MCP server", toolModel.Name, toolModel.ID)
	}

	// Create new MCP server if it doesn't exist or if tool has changed
	p.mcpServersMu.Lock()
	defer p.mcpServersMu.Unlock()

	// Check again in case another goroutine updated it
	cache, exists = p.mcpServers[cacheKey]
	if exists && cache.ToolVersion == currentVersion && cache.OperationHash == currentOpHash {
		return cache, nil
	}

	// Use cached parsing for better performance
	client, allOperations, err := p.getParsedOpenAPISpec(toolModel)
	if err != nil {
		return nil, err
	}

	// Filter to only allowed operations
	allowedOps := toolModel.GetOperations()
	if len(allowedOps) == 0 {
		return nil, fmt.Errorf("tool has no whitelisted operations")
	}

	// Create a set for fast lookup
	allowedSet := make(map[string]bool)
	for _, op := range allowedOps {
		allowedSet[op] = true
	}

	// Filter operations to only those that are whitelisted
	var operations []string
	for _, op := range allOperations {
		if allowedSet[op] {
			operations = append(operations, op)
		}
	}

	if len(operations) == 0 {
		return nil, fmt.Errorf("no whitelisted operations found in swagger spec")
	}

	// Get tool definitions using AsTool
	tools, err := client.AsTool(operations...)
	if err != nil {
		return nil, fmt.Errorf("failed to convert operations to tools: %w", err)
	}

	// The spec may be a third party's: the tool's request guardrails that
	// scan tool definitions screen the list once, here, where it is built
	// (the server is cached until the tool or those filters change). A
	// flagged operation is left out of tools/list, or the server refused.
	tools, operations, err = p.screenMCPToolDefinitions(r, toolModel, tools, operations)
	if err != nil {
		return nil, err
	}

	// Create a new MCP server for this tool
	mcpServer := server.NewMCPServer(
		toolModel.Name,
		"1.0.0", // Version could be pulled from the tool if available
		server.WithToolCapabilities(true),
	)

	// Convert each llms.Tool to MCP tool
	for i, llmsTool := range tools {
		operationID := operations[i]

		// Create a new MCP tool with the operation name and description
		toolOptions := []mcp.ToolOption{
			mcp.WithDescription(llmsTool.Function.Description),
			mcp.WithToolAnnotation(mcpAnnotationsForOperation(client, operationID)),
		}
		toolOptions = append(toolOptions, mcpParameterOptions(llmsTool.Function.Parameters)...)

		mcpTool := mcp.NewTool(llmsTool.Function.Name, toolOptions...)

		// Create a handler that forwards the call to our existing tool operation
		// With agent tracing on, the call is captured as a tool_call
		// whichever way it ends (spec §3.2).
		mcpServer.AddTool(mcpTool, p.withMCPToolCapture(toolModel, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			// Record start time for analytics
			t0 := time.Now()

			// Convert MCP request parameters to CallToolOperation format
			params := make(map[string][]string)
			payload := make(map[string]interface{})

			// Get parameters from the request using the correct MCP API
			// Reconstruct original parameter structure from flattened MCP parameters
			if parametersSchema, ok := llmsTool.Function.Parameters.(map[string]interface{}); ok {
				if properties, ok := parametersSchema["properties"].(map[string]interface{}); ok {

					// Process all top-level properties
					for key, paramDef := range properties {
						if paramDefMap, ok := paramDef.(map[string]interface{}); ok {
							paramType, _ := paramDefMap["type"].(string)

							if paramType == "object" {
								// Reconstruct nested object from flattened parameters
								reconstructed := reconstructNestedObject(request, key, paramDefMap)
								if len(reconstructed) > 0 {
									if key == "body" {
										// Body parameters go to payload
										payload = reconstructed
									} else {
										// Other objects might be complex query parameters (rare, but possible)
										// For now, just try to get them as strings
										if val, err := request.RequireString(key); err == nil {
											params[key] = []string{val}
										}
									}
								}
							} else {
								// Regular parameter - try to get it directly
								if val, err := request.RequireString(key); err == nil {
									params[key] = []string{val}
								}
							}
						}
					}
				}
			}

			// Govern the call with the filters attached to the tool as it
			// stands now, not as it stood when this MCP server was cached.
			// The arguments are presented in the same envelope the REST tool
			// endpoint uses, so one filter script covers both transports.
			filterTool := resolvedToolFromContext(ctx, toolModel)
			identity := toolFilterIdentity(ctx, filterTool)
			args := scripting.ToolCallArgs{
				OperationID: operationID,
				Parameters:  params,
				Payload:     payload,
			}

			args, block, err := scripting.RunToolInputFilters(ctx, filterTool.Filters, p.gatewayService, args, identity)
			if block != nil || err != nil {
				recordToolPolicyBlock(ctx, scripting.ToolInputScope)
				log.Info().Ctx(ctx).
					Fields([]any{"tool", filterTool.Name, "operation", operationID, "error", err, "block", block}).
					Msg("mcp tool call blocked before dispatch")
				return mcp.NewToolResultError(toolBlockedMessage), nil
			}
			params, payload = args.Parameters, args.Payload

			// Call the operation using our existing service
			result, err := p.callToolOperation(ctx,
				toolModel.ID,
				operationID,
				params,
				payload,
				args.Headers,
			)

			// Record end time and log analytics
			t1 := time.Now()

			if err != nil {
				// Record failed tool call
				analytics.RecordToolCall(
					ctx,
					operationID,
					time.Now(),
					int(t1.Sub(t0).Milliseconds()),
					toolModel.ID,
				)
				return mcp.NewToolResultError(err.Error()), nil
			}

			// Record successful tool call
			analytics.RecordToolCall(
				ctx,
				operationID,
				time.Now(),
				int(t1.Sub(t0).Milliseconds()),
				toolModel.ID,
			)

			if hasToolOutputFilters(filterTool) {
				body, err := toolResultBody(result)
				if err != nil {
					log.Error().Ctx(ctx).
						Fields([]any{"tool", filterTool.Name, "operation", operationID, "error", err}).
						Msg("failed to read mcp tool response for filtering")
					return mcp.NewToolResultError(toolBlockedMessage), nil
				}

				filtered, block, err := scripting.RunToolOutputFilters(ctx, filterTool.Filters, p.gatewayService, body, identity)
				if block != nil || err != nil {
					recordToolPolicyBlock(ctx, scripting.ToolOutputScope)
					log.Info().Ctx(ctx).
						Fields([]any{"tool", filterTool.Name, "operation", operationID, "error", err, "block", block}).
						Msg("mcp tool response blocked")
					return mcp.NewToolResultError(toolBlockedMessage), nil
				}
				result = applyFilteredToolResult(result, body, filtered)
			}

			// Convert the result to MCP format
			return mcpToolResultFromValue(operationID, result), nil
		}))
	}

	// Create both SSE and StreamableHTTP servers that will handle this tool's MCP format.
	// The SSE endpoint event is a relative URL, which the client resolves
	// against the URL it connected to. The server is cached per tool, so a
	// base URL taken from the first caller's Host would be handed to every
	// later client (TAS-91, C-M8).
	//
	// mcp-go's DNS rebinding protection is off on both servers: it guards
	// unauthenticated MCP servers on a developer's machine, while these
	// routes require an App credential, and it would refuse every request a
	// reverse proxy or sidecar on the same host forwards over loopback with
	// the public Host header.
	sseServer := server.NewSSEServer(mcpServer,
		server.WithUseFullURLForMessageEndpoint(false),
		server.WithSSEDisableLocalhostProtection(true),
		server.WithDynamicBasePath(func(req *http.Request, sessionID string) string {
			// This tells the server that its base path is /tools/{toolSlug}/mcp
			return fmt.Sprintf("/tools/%s/mcp", toolSlug)
		}),
	)

	// Create StreamableHTTP server for modern support
	streamableServer := server.NewStreamableHTTPServer(mcpServer, server.WithDisableLocalhostProtection(true))

	// Store in cache with version information
	p.mcpServers[cacheKey] = &MCPServerCache{
		SSEServer:        sseServer,
		StreamableServer: streamableServer,
		MCPServer:        mcpServer,
		ToolVersion:      currentVersion,
		OperationHash:    currentOpHash,
	}

	return p.mcpServers[cacheKey], nil
}

// authorizedMCPTool returns the tool the caller has been authorised for, or nil
// after writing a 401.
//
// The MCP handlers used to resolve the tool from the URL slug alone and read
// nothing from the request context. That made the credential middleware's
// path-string check the only thing standing between a caller and any tool's MCP
// server: a branch that authenticated without running the tool ACL - as the OAuth
// branch did - handed over every tool in the system. handleToolRequest has always
// required the context tool; these handlers now do the same, so an auth branch
// that forgets the check fails closed here instead of granting access.
//
// The slug is re-checked against the authorised tool so a context tool from one
// path cannot be used to serve another.
func (p *Proxy) authorizedMCPTool(w http.ResponseWriter, r *http.Request) *models.Tool {
	toolCtx := r.Context().Value("tool")
	if toolCtx == nil {
		respondWithError(w, http.StatusUnauthorized, "Tool context not found, authentication likely failed.", nil, true)
		return nil
	}

	tool, ok := toolCtx.(*models.Tool)
	if !ok || tool == nil {
		respondWithError(w, http.StatusInternalServerError, "invalid tool type in context", nil, false)
		return nil
	}

	if toolSlug := mux.Vars(r)["toolSlug"]; toolSlug != "" && toolSlug != tool.Slug {
		logger.Log.Debug().Ctx(r.Context()).
			Msgf("MCP request for tool slug %q authorized only for %q", toolSlug, tool.Slug)
		respondWithError(w, http.StatusUnauthorized, "invalid credential", nil, true)
		return nil
	}

	// The access-method switch is read from the tool loaded for this request,
	// not from the cached MCP server, so turning MCP off takes effect on the
	// next request. It answers 403 rather than the uniform 401: the caller has
	// already passed the App ACL, a 401 would send an MCP client into an OAuth
	// re-authorisation loop, and a 404 makes clients probe the SSE transport.
	if !tool.MCPAccessEnabled() {
		respondWithError(w, http.StatusForbidden, toolMCPAccessDisabledMessage, nil, false)
		return nil
	}

	return tool
}

func (p *Proxy) handleMCPToolSSE(w http.ResponseWriter, r *http.Request) {
	tool := p.authorizedMCPTool(w, r)
	if tool == nil {
		return
	}
	cache, err := p.getMCPServerForTool(tool, r)
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "failed to initialize MCP server", err, false)
		return
	}
	// Hand the handler the tool as loaded for this request, so filters
	// never run from the copy captured when the MCP server was cached.
	cache.SSEServer.SSEHandler().ServeHTTP(w, withResolvedTool(r, tool))
}
func (p *Proxy) handleMCPToolMessage(w http.ResponseWriter, r *http.Request) {
	tool := p.authorizedMCPTool(w, r)
	if tool == nil {
		return
	}
	cache, err := p.getMCPServerForTool(tool, r)
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "failed to initialize MCP server", err, false)
		return
	}
	// Hand the handler the tool as loaded for this request, so filters
	// never run from the copy captured when the MCP server was cached.
	cache.SSEServer.MessageHandler().ServeHTTP(w, markMCPDetached(withResolvedTool(r, tool)))
}
func (p *Proxy) handleMCPToolStreamable(w http.ResponseWriter, r *http.Request) {
	tool := p.authorizedMCPTool(w, r)
	if tool == nil {
		return
	}
	cache, err := p.getMCPServerForTool(tool, r)
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "failed to initialize MCP server", err, false)
		return
	}
	// Hand the handler the tool as loaded for this request, so filters
	// never run from the copy captured when the MCP server was cached.
	cache.StreamableServer.ServeHTTP(w, withResolvedTool(r, tool))
}

// Definitions for APIError, OAIErrorResponse, responseCapture, truncateString, maxBodySize
// should be in their respective files (oai_error.go, analyze_utils.go, response_capture.go)
// and NOT duplicated here in proxy.go to avoid redeclaration errors.
// For this overwrite, I am assuming they are NOT here.
// If they were accidentally included in the previous overwrite, this full overwrite will remove them from proxy.go.
// (Adding them for completeness of what proxy.go might look like if they were here, but they should be removed)
/*
type APIError struct { Code interface{} `json:"code"`; Message string `json:"message"`; Param *string `json:"param,omitempty"`; Type string `json:"type,omitempty"`; HTTPStatus string `json:"-"`; HTTPStatusCode int `json:"-"` }
type OAIErrorResponse struct { Error *APIError `json:"error,omitempty"`}
type responseCapture struct { http.ResponseWriter; statusCode int; buffer bytes.Buffer }
func newResponseCapture(w http.ResponseWriter) *responseCapture { return &responseCapture{ResponseWriter: w, statusCode: http.StatusOK}}
func (rc *responseCapture) WriteHeader(statusCode int) { rc.statusCode = statusCode; rc.ResponseWriter.WriteHeader(statusCode)}
func (rc *responseCapture) Write(b []byte) (int, error) { rc.buffer.Write(b); return rc.ResponseWriter.Write(b)}
func truncateString(s string, num int) string { if len(s) > num { return s[:num] + "..." }; return s }
const maxBodySize = 512 * 1024
*/
