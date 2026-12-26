// Package aigateway provides a simple interface to use the Midsommar AI Gateway
// as an importable library in standalone applications.
package aigateway

import (
	"context"
	"net/http"
	"time"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// Gateway represents an AI Gateway instance that can proxy requests to LLM providers,
// enforce authentication, budgets, and policies, and provide analytics.
type Gateway interface {
	// Start starts the gateway as an HTTP server on the configured port
	Start() error

	// Stop gracefully stops the gateway server
	Stop(ctx context.Context) error

	// Handler returns an http.Handler that can be integrated into existing HTTP servers
	Handler() http.Handler

	// UnifiedRouterBasePath reports the path prefix the OpenRouter-style unified
	// ingress is served under ("/v1" by default), or "" when it is disabled.
	// Hosts mounting Handler() behind their own router forward this prefix.
	UnifiedRouterBasePath() string

	// Reload reloads the gateway configuration (LLMs, datasources, filters)
	Reload() error

	// AddResponseHook adds a response hook for REST request processing (REST-only, not streaming)
	AddResponseHook(hook proxy.ResponseHook)

	// SetAuthHooks sets authentication lifecycle hooks (replaces SetPostAuthCallback)
	SetAuthHooks(hooks *proxy.AuthHooks)

	// SetPostAuthCallback is deprecated, use SetAuthHooks instead
	SetPostAuthCallback(callback proxy.PostAuthCallback)

	// SetRouteResolver installs the router implementation for the /ai/ chain
	// and the unified ingress (Model Routers). Nil disables routers.
	SetRouteResolver(resolver proxy.RouteResolver)

	// SetRateLimiter installs the built-in rate limiter (TAS-50), checked
	// beside the budget on the /llm/ hop. The Microgateway sets one; nil
	// disables rate limiting.
	SetRateLimiter(rl proxy.RateLimiter)
}

// gateway wraps the existing proxy.Proxy to provide a cleaner API
type gateway struct {
	proxy *proxy.Proxy
}

// Config represents the configuration for the AI Gateway
type Config struct {
	Port int

	// TLSEnabled must be set when the host serves this gateway over HTTPS on
	// Port. The OpenAI-compatible endpoints (/ai/ and the unified router) call
	// back into /llm/call/ over a loopback connection to Port, and that hop has
	// to match the listener's scheme or the server rejects it as plain HTTP.
	TLSEnabled bool

	// LLMTimeout is the timeout for upstream LLM HTTP requests that are not
	// streamed. Defaults to 5 minutes if zero, suitable for long-running agentic
	// workloads.
	LLMTimeout time.Duration

	// StreamIdleTimeout ends a stream whose vendor sends nothing for that long.
	// Defaults to 5 minutes if zero.
	StreamIdleTimeout time.Duration

	// StreamMaxDuration ends a stream that is still going after that long.
	// Defaults to 30 minutes if zero.
	StreamMaxDuration time.Duration

	// WriteTimeout is the WriteTimeout of the server the gateway is mounted
	// into. On the LLM routes it limits the time spent sending to the client,
	// not the wait for the vendor. Defaults to 10 minutes if zero.
	WriteTimeout time.Duration

	// UnifiedRouterBasePath moves the OpenRouter-style single-endpoint ingress
	// ({base}/chat/completions, {base}/completions, {base}/models) off its default
	// "/v1". Set it when embedding the gateway in a host that already owns "/v1",
	// or that mounts this handler under a prefix of its own.
	UnifiedRouterBasePath string

	// DisableUnifiedRouter turns the unified ingress off entirely. The per-route
	// endpoints (/ai/, /llm/, /anthropic/) are unaffected.
	DisableUnifiedRouter bool

	// ServerTiming adds Server-Timing headers/trailers splitting each LLM
	// request into gateway and upstream time. Off by default.
	ServerTiming bool

	// NativePublicURL is the absolute base URL clients reach the gateway at,
	// for the URLs native API extensions hand out (proxy.Config.NativePublicURL).
	NativePublicURL string

	// MaxRequestBodyBytes and StripClientHeaders: see the proxy.Config
	// fields of the same names.
	MaxRequestBodyBytes int64
	StripClientHeaders  []string
	// MaxResponseBytes: see proxy.Config.
	MaxResponseBytes int64

	// Native API extension limits; zero keeps the default. See the
	// proxy.Config fields of the same names.
	NativeMaxBodyBytes         int64
	NativeMaxConcurrentCreates int
	NativeMaxFilteredItems     int
	NativeMaxGuardrailCalls    int
	NativeMaxInProgressPerApp  int

	// Native resource reconciler timings; zero keeps the default. See the
	// proxy.Config fields of the same names.
	NativeReconcileInterval time.Duration
	NativeReconcileBatch    int
	NativeReconcileWorkers  int
	NativePollInterval      time.Duration
	NativePollMaxBackoff    time.Duration

	// VendorEndUserKey keys the vendor end-user field (see the proxy.Config
	// field of the same name); empty sends none.
	VendorEndUserKey string

	// SignInTokensOnLLMRoutes serves sign-in tokens on LLM routes (see the
	// proxy.Config field of the same name). Only the Microgateway sets it.
	SignInTokensOnLLMRoutes bool
}

// New creates a new Gateway instance using the unified services interface with default database analytics.
// This approach allows for flexible backend implementations (database, file, API, etc.).
//
// Parameters:
//   - gatewayService: Service interface for configuration, authentication, and pricing
//   - budgetService: Budget interface for spending validation and tracking
//   - config: Gateway configuration including port settings
//
// Example with database backend:
//
//	db := setupDatabase()
//	service := services.NewService(db)
//	budgetService := services.NewBudgetService(db, service)
//
//	gateway := aigateway.New(
//		service,           // directly use services.Service
//		budgetService,     // directly use services.BudgetService
//		&aigateway.Config{Port: 9090},
//	)
//	gateway.Start()
//
// Example with file-based backend:
//
//	gateway := aigateway.New(
//		fileGatewayService,    // implements services.ServiceInterface
//		fileBudgetService,     // implements services.BudgetServiceInterface
//		&aigateway.Config{Port: 9090},
//	)
func New(
	gatewayService services.ServiceInterface,
	budgetService services.BudgetServiceInterface,
	config *Config,
) Gateway {
	// Use default database analytics handler (assumes analytics.Init was called)
	return NewWithAnalytics(gatewayService, budgetService, nil, config)
}

// NewWithAnalytics creates a new Gateway instance with a custom analytics handler.
// This allows full control over where analytics data is sent (HTTP API, message queue, etc.).
//
// Parameters:
//   - gatewayService: Service interface for configuration, authentication, and pricing
//   - budgetService: Budget service interface for spending validation and tracking
//   - analyticsHandler: Analytics handler for recording usage data (nil uses existing global handler)
//   - config: Gateway configuration including port settings
//
// Example with HTTP analytics:
//
//	gateway := aigateway.NewWithAnalytics(
//		service,           // implements services.ServiceInterface
//		budgetService,     // implements services.BudgetServiceInterface
//		aigateway.NewHTTPAnalyticsHandler("https://my-control-plane/api"),
//		&aigateway.Config{Port: 9090},
//	)
func NewWithAnalytics(
	gatewayService services.ServiceInterface,
	budgetService services.BudgetServiceInterface,
	analyticsHandler analytics.AnalyticsHandler,
	config *Config,
) Gateway {
	// Set the global analytics handler if provided
	if analyticsHandler != nil {
		analyticsHandler.SetAsGlobalHandler()
	}

	proxyConfig := &proxy.Config{
		Port:                  config.Port,
		TLSEnabled:            config.TLSEnabled,
		LLMTimeout:            config.LLMTimeout,
		StreamIdleTimeout:     config.StreamIdleTimeout,
		StreamMaxDuration:     config.StreamMaxDuration,
		ServerWriteTimeout:    config.WriteTimeout,
		UnifiedRouterBasePath: config.UnifiedRouterBasePath,
		DisableUnifiedRouter:  config.DisableUnifiedRouter,
		ServerTiming:          config.ServerTiming,
		NativePublicURL:       config.NativePublicURL,
		MaxRequestBodyBytes:   config.MaxRequestBodyBytes,
		MaxResponseBytes:      config.MaxResponseBytes,
		StripClientHeaders:    config.StripClientHeaders,

		NativeMaxBodyBytes:         config.NativeMaxBodyBytes,
		NativeMaxConcurrentCreates: config.NativeMaxConcurrentCreates,
		NativeMaxFilteredItems:     config.NativeMaxFilteredItems,
		NativeMaxGuardrailCalls:    config.NativeMaxGuardrailCalls,
		NativeMaxInProgressPerApp:  config.NativeMaxInProgressPerApp,

		NativeReconcileInterval: config.NativeReconcileInterval,
		NativeReconcileBatch:    config.NativeReconcileBatch,
		NativeReconcileWorkers:  config.NativeReconcileWorkers,
		NativePollInterval:      config.NativePollInterval,
		NativePollMaxBackoff:    config.NativePollMaxBackoff,

		VendorEndUserKey: config.VendorEndUserKey,

		SignInTokensOnLLMRoutes: config.SignInTokensOnLLMRoutes,
	}
	proxyInstance := proxy.New(gatewayService, budgetService, proxyConfig)
	return &gateway{
		proxy: proxyInstance,
	}
}

// Start starts the gateway as an HTTP server
func (g *gateway) Start() error {
	return g.proxy.Start()
}

// Stop gracefully stops the gateway server
func (g *gateway) Stop(ctx context.Context) error {
	return g.proxy.Stop(ctx)
}

// WaitForAnalytics waits for the analysis of responses already written (see
// proxy.WaitForAnalytics). Hosts that mount Handler() call it on shutdown,
// after draining their server.
func (g *gateway) WaitForAnalytics(ctx context.Context) error {
	return g.proxy.WaitForAnalytics(ctx)
}

// StartNativeWorkers starts the native resource reconciler (see
// proxy.StartNativeWorkers). Hosts stop it before WaitForAnalytics.
func (g *gateway) StartNativeWorkers(ctx context.Context, gate func() bool) (stop func()) {
	return g.proxy.StartNativeWorkers(ctx, gate)
}

// Handler returns the HTTP handler for integration with existing servers
func (g *gateway) Handler() http.Handler {
	return g.proxy.Handler()
}

// UnifiedRouterBasePath returns the unified ingress prefix, or "" when disabled.
func (g *gateway) UnifiedRouterBasePath() string {
	return g.proxy.UnifiedRouterBasePath()
}

// Reload reloads the gateway configuration
func (g *gateway) Reload() error {
	return g.proxy.Reload()
}

// AddResponseHook adds a response hook for REST request processing
func (g *gateway) AddResponseHook(hook proxy.ResponseHook) {
	g.proxy.AddResponseHook(hook)
}

// SetAuthHooks sets authentication lifecycle hooks
func (g *gateway) SetAuthHooks(hooks *proxy.AuthHooks) {
	g.proxy.SetAuthHooks(hooks)
}

// SetRouteResolver installs the router implementation
func (g *gateway) SetRouteResolver(resolver proxy.RouteResolver) {
	g.proxy.SetRouteResolver(resolver)
}

// SetRateLimiter installs the built-in rate limiter
func (g *gateway) SetRateLimiter(rl proxy.RateLimiter) {
	g.proxy.SetRateLimiter(rl)
}

// SetPostAuthCallback is deprecated, use SetAuthHooks instead
func (g *gateway) SetPostAuthCallback(callback proxy.PostAuthCallback) {
	g.proxy.SetPostAuthCallback(callback)
}
