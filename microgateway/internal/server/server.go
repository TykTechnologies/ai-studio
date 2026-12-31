// internal/server/server.go
package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	aiconfig "github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/pkg/aigateway"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/clientip"
	"github.com/TykTechnologies/midsommar/v2/pkg/otelsetup"
	"github.com/TykTechnologies/midsommar/v2/pkg/tracing"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	aiservices "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/microgateway/internal/api"
	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/overload"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog/log"
)

// metricsFlushTimeout bounds the flush of the last OTLP metrics interval on
// shutdown.
const metricsFlushTimeout = 5 * time.Second

// Server represents the HTTP server
type Server struct {
	config        *config.Config
	services      *services.ServiceContainer
	gateway       aigateway.Gateway
	// gatewayServices is what the gateway reads its LLMs, prices and budgets from.
	gatewayServices aiservices.ServiceInterface
	pluginManager   *plugins.PluginManager
	router        *gin.Engine
	server        *http.Server
	traceShutdown tracing.Shutdown
	// metricsShutdown flushes the OTLP metrics push (nil without it).
	metricsShutdown metrics.Shutdown
	// overload refuses new proxy requests while the gateway is overloaded.
	overload     *overload.Manager
	stopOverload context.CancelFunc
	// routerConfig is the API router's configuration: every rebuild of the
	// router (SetReloadCoordinator) starts from it, so none drops a hook
	// such as token auth or auth plugins on the custom plugin endpoints.
	routerConfig *api.RouterConfig
	// rateLimiter is the built-in rate limiter; Shutdown closes its store.
	rateLimiter *services.EdgeRateLimiter

	// Build information
	version   string
	buildHash string
	buildTime string

	// nativeMu guards the native resource reconciler, which Start starts
	// and Shutdown stops (they run on different goroutines).
	nativeMu   sync.Mutex
	stopNative func()
	nativeDown bool
}

// nativeWorkerHost is the gateway's native resource reconciler
// (proxy.StartNativeWorkers).
type nativeWorkerHost interface {
	StartNativeWorkers(ctx context.Context, gate func() bool) (stop func())
}

// startNativeWorkers starts the reconciler of the batches this edge created.
// There is no gate: an edge's ledger is its own, and its CAS claims keep a
// results download and the reconciler from both accounting a batch.
func (s *Server) startNativeWorkers() {
	h, ok := s.gateway.(nativeWorkerHost)
	if !ok {
		return
	}
	s.nativeMu.Lock()
	defer s.nativeMu.Unlock()
	if s.nativeDown || s.stopNative != nil {
		return
	}
	s.stopNative = h.StartNativeWorkers(context.Background(), nil)
}

// stopNativeWorkers stops the reconciler, for good.
func (s *Server) stopNativeWorkers() {
	s.nativeMu.Lock()
	stop := s.stopNative
	s.stopNative, s.nativeDown = nil, true
	s.nativeMu.Unlock()
	if stop != nil {
		stop()
	}
}

// attachNativeResourceStore gives the gateway adapter the edge's native API
// resource ledger (message batches). It reads through the pool and writes
// through the writer handle, like the analytics rows.
func attachNativeResourceStore(adapter aiservices.ServiceInterface, sc *services.ServiceContainer) {
	if a, ok := adapter.(interface {
		SetNativeResourceStore(aiservices.NativeResourceStore)
	}); ok {
		a.SetNativeResourceStore(aiservices.NewNativeResourceStore(sc.DB, sc.Writer()))
	}
}

// attachProjects gives the gateway adapter the projects request path over
// the edge's database (TAS-78/79): X-Tyk-Project, personal keys and
// require_project, as on the hub.
func attachProjects(adapter aiservices.ServiceInterface, sc *services.ServiceContainer) {
	a, ok := adapter.(*services.GatewayServiceAdapter)
	if !ok || sc.DB == nil {
		return
	}
	a.SetProjects(services.NewEdgeProjects(sc.DB, a.GetAppByCredentialID)) // an edge App is loaded by its id, as for its key
}

// appProjectsOf is the gateway adapter as the custom endpoints' source for
// the project rules (its App reads and its projects service).
func appProjectsOf(adapter aiservices.ServiceInterface) api.AppProjectSource {
	if a, ok := adapter.(*services.GatewayServiceAdapter); ok {
		return a
	}
	return nil
}

// attachAccessTokenResolver has the adapter look up, on the control plane,
// MCP OAuth access tokens minted after the edge's last snapshot.
func attachAccessTokenResolver(adapter aiservices.ServiceInterface, sc *services.ServiceContainer) {
	if a, ok := adapter.(*services.GatewayServiceAdapter); ok && sc.AccessTokens != nil {
		a.SetAccessTokenResolver(sc.AccessTokens)
	}
}

// attachUserEntitlements has the adapter read users' entitlements from the
// token user links (TAS-84 znqr.25), for requests narrowed to them.
func attachUserEntitlements(adapter aiservices.ServiceInterface, sc *services.ServiceContainer) {
	if a, ok := adapter.(*services.GatewayServiceAdapter); ok && sc.TokenBindings != nil {
		a.SetUserEntitlements(sc.TokenBindings)
	}
}

// New creates a new server instance
func New(cfg *config.Config, serviceContainer *services.ServiceContainer, version, buildHash, buildTime string) (*Server, error) {
	if err := checkClientCertificates(cfg); err != nil {
		return nil, err
	}
	logTrustedHeader(cfg.Server)

	// Set gin mode based on log level
	if cfg.IsDevelopment() {
		gin.SetMode(gin.DebugMode)
	} else {
		gin.SetMode(gin.ReleaseMode)
	}

	// Create service adapters for AI Gateway integration
	gatewayServiceAdapter := services.NewGatewayServiceAdapter(
		serviceContainer.GatewayService,
		serviceContainer.Management,
		serviceContainer.AnalyticsService,
		serviceContainer.Crypto,
		serviceContainer.FilterService,
		serviceContainer.PluginService,
		serviceContainer.PluginManager,
		serviceContainer.DB,
	)

	attachNativeResourceStore(gatewayServiceAdapter, serviceContainer)
	attachProjects(gatewayServiceAdapter, serviceContainer)
	attachAccessTokenResolver(gatewayServiceAdapter, serviceContainer)
	attachUserEntitlements(gatewayServiceAdapter, serviceContainer)
	attachLLMBudgetChecker(gatewayServiceAdapter, serviceContainer.BudgetService)

	budgetServiceAdapter := services.NewBudgetServiceAdapter(
		serviceContainer.BudgetService,
		serviceContainer.GatewayService,
	)

	// Use plugin manager from service container (already loaded with global plugins)
	pluginManager := serviceContainer.PluginManager

	// Create analytics handler for microgateway with plugin manager that has loaded plugins
	analyticsHandler := services.NewMicrogatewaAnalyticsHandler(serviceContainer.Writer(), &cfg.Analytics, pluginManager, serviceContainer.BudgetService)
	if serviceContainer.AnalyticsWriter != nil {
		analyticsHandler.SetWriter(serviceContainer.AnalyticsWriter)
	}
	analyticsHandler.SetAsGlobalHandler()

	// Debug: Verify plugin manager state after service container initialization
	proxyPlugins := pluginManager.GetGlobalPluginsForHookType("proxy_log")
	analyticsPlugins := pluginManager.GetGlobalPluginsForHookType("analytics")
	budgetPlugins := pluginManager.GetGlobalPluginsForHookType("budget")
	
	log.Debug().
		Int("proxy_plugins", len(proxyPlugins)).
		Int("analytics_plugins", len(analyticsPlugins)).
		Int("budget_plugins", len(budgetPlugins)).
		Msg("Plugin manager state verification in server")

	log.Debug().Msg("Analytics handler configured with plugin manager")

	// Note: Response hooks are implemented directly in the AI Gateway, not in microgateway plugin system

	// Create AI Gateway instance for mounting (not standalone)
	log.Debug().Msg("Creating AI Gateway for mounting in management server")
	gateway := aigateway.NewWithAnalytics(
		gatewayServiceAdapter,
		budgetServiceAdapter,
		analyticsHandler, // Use microgateway analytics handler
		&aigateway.Config{
			Port:                  cfg.Server.Port,
			TLSEnabled:            cfg.Server.TLSEnabled,
			LLMTimeout:            cfg.Gateway.Timeout,
			StreamIdleTimeout:     cfg.Gateway.StreamIdleTimeout,
			StreamMaxDuration:     cfg.Gateway.StreamMaxDuration,
			WriteTimeout:          cfg.Server.WriteTimeout,
			UnifiedRouterBasePath: cfg.Gateway.UnifiedRouterPath,
			DisableUnifiedRouter:  cfg.Gateway.UnifiedRouterDisabled,
			ServerTiming:          cfg.Gateway.ServerTiming,
			NativePublicURL:       cfg.Gateway.PublicURL,
			MaxRequestBodyBytes:   cfg.Gateway.MaxRequestBodyBytes,
			MaxResponseBytes:      cfg.Gateway.MaxResponseSize,
			StripClientHeaders:    cfg.Gateway.StripClientHeaders,

			NativeMaxBodyBytes:         cfg.Gateway.NativeMaxBodyBytes,
			NativeMaxConcurrentCreates: cfg.Gateway.NativeMaxConcurrentCreates,
			NativeMaxFilteredItems:     cfg.Gateway.NativeMaxFilteredItems,
			NativeMaxGuardrailCalls:    cfg.Gateway.NativeMaxGuardrailCalls,
			NativeMaxInProgressPerApp:  cfg.Gateway.NativeMaxInProgressPerApp,

			NativeReconcileInterval: cfg.Gateway.NativeReconcileInterval,
			NativeReconcileBatch:    cfg.Gateway.NativeReconcileBatch,
			NativeReconcileWorkers:  cfg.Gateway.NativeReconcileWorkers,
			NativePollInterval:      cfg.Gateway.NativePollInterval,
			NativePollMaxBackoff:    cfg.Gateway.NativePollMaxBackoff,

			VendorEndUserKey: cfg.Security.EncryptionKey,

			// A coding agent's sign-in token is served on LLM routes here,
			// at the edge (znqr.33); Studio's embedded gateway refuses it.
			SignInTokensOnLLMRoutes: true,
		},
	)
	
	// Manually trigger resource loading since we're mounting, not calling Start()
	log.Debug().Msg("Loading AI Gateway resources...")
	if err := gateway.Reload(); err != nil {
		return nil, fmt.Errorf("failed to load AI Gateway resources: %w", err)
	}
	log.Debug().Msg("AI Gateway resources loaded successfully")

	// Create and register gRPC response plugin adapter with AI Gateway
	log.Debug().Msg("Setting up gRPC response plugin adapter")
	responsePluginAdapter := api.NewGRPCResponsePluginAdapter(serviceContainer, pluginManager)
	gateway.AddResponseHook(responsePluginAdapter)
	log.Debug().Msg("gRPC response plugin adapter registered with AI Gateway")

	// Register authentication hooks for executing pre-auth, auth, and post-auth plugins
	log.Debug().Msg("Setting up authentication hooks for plugin execution")
	authHooks := api.CreateAuthHooks(serviceContainer, pluginManager)
	authHooks.OnBehalfOfHint = authidentity.HintMode(cfg.Gateway.OnBehalfOfHint)
	gateway.SetAuthHooks(authHooks)
	log.Debug().Msg("Authentication hooks registered with AI Gateway")

	// Routers (Enterprise Model and Semantic Routers) are resolved inside the
	// gateway's /ai/ chain after authentication; the unified ingress and the
	// legacy /router/ endpoints both reach them there. A Semantic Router
	// reaches its embedding and judge LLMs through the gateway's own LLMs.
	if serviceContainer.SemanticRouterService != nil {
		serviceContainer.SemanticRouterService.SetLLMLookup(gatewayServiceAdapter.GetLLMByID)
		if serviceContainer.Crypto != nil {
			serviceContainer.SemanticRouterService.SetDecrypter(serviceContainer.Crypto.Decrypt)
		}
	}
	if serviceContainer.ModelRouterService != nil || serviceContainer.SemanticRouterService != nil {
		gateway.SetRouteResolver(services.NewRouterResolver(serviceContainer.ModelRouterService, serviceContainer.SemanticRouterService))
	}

	// Built-in rate limiting (TAS-50): the LLMs' rules from the hub, counted
	// in the store the installed settings name. Studio's embedded gateway
	// has no limiter.
	rateLimiter := services.NewEdgeRateLimiter(serviceContainer.Management.GetLLM, rateLimitDecrypter(serviceContainer.Crypto))
	gateway.SetRateLimiter(rateLimiter)

	// Metrics: the Prometheus reader when ENABLE_METRICS is on, OTLP push
	// when the OTEL_* environment turns it on, on one MeterProvider. Push
	// works with ENABLE_METRICS=false (no /metrics route then). A failure in
	// either leaves it off; the gateway keeps running.
	var metricsHandler http.Handler
	var metricsShutdown metrics.Shutdown
	otlpMetrics, err := metrics.OTLPOptions(context.Background(), otelsetup.Identity{
		Version:    version,
		InstanceID: cfg.HubSpoke.EdgeID,
		Edition:    otelsetup.Edition(aiconfig.IsEnterprise()),
		Plane:      otelsetup.PlaneEdge,
	})
	if err != nil {
		log.Warn().Err(err).Msg("OTLP metrics push disabled")
	}
	if cfg.Observability.EnableMetrics || len(otlpMetrics) > 0 {
		opts := otlpMetrics
		if !cfg.Observability.EnableMetrics {
			opts = append(opts, metrics.WithoutPrometheus())
		}
		h, shutdown, err := metrics.InitE(opts...)
		switch {
		case err != nil:
			log.Error().Err(err).Msg("Metrics disabled")
		case h != nil:
			metricsHandler = h
			// Prometheus collectors: served on /metrics only.
			registerDatabaseMetrics(cfg, serviceContainer)
			registerStorageFullMetrics()
			registerControlLinkMetric(cfg, serviceContainer)
			registerConfigSourceMetrics(cfg, serviceContainer)
			registerPulseDropMetric(cfg)
			registerCredentialSyncMetrics(cfg, serviceContainer)
			log.Info().Msg("Prometheus metrics enabled")
		}
		if err == nil && len(otlpMetrics) > 0 {
			metricsShutdown = shutdown
			log.Info().Msg("OTLP metrics push enabled")
		}
	}

	// Initialize tracing. Init runs even when export is disabled so the W3C
	// propagator is installed and an inbound traceparent still reaches the
	// upstream provider.
	traceShutdown, err := tracing.Init(context.Background(), tracing.Config{
		Enabled:        cfg.Observability.EnableTracing,
		Endpoint:       cfg.Observability.TracingEndpoint,
		ServiceName:    otelsetup.ServiceNameMicrogateway,
		ServiceVersion: version,
		InstanceID:     cfg.HubSpoke.EdgeID,
		Edition:        otelsetup.Edition(aiconfig.IsEnterprise()),
		Plane:          otelsetup.PlaneEdge,
	})
	if err != nil {
		log.Error().Err(err).Msg("Tracing disabled")
	}

	// Refuse new proxy requests while overloaded rather than run out of memory.
	overloadManager, stopOverload := newOverloadManager(cfg)

	clientAddress, err := clientip.Parse(cfg.Server.TrustedProxies)
	if err != nil {
		return nil, err
	}
	log.Info().Str("TRUSTED_PROXIES", clientAddress.String()).Msg("Trusted proxies")

	// Setup API router with mounted gateway
	routerConfig := &api.RouterConfig{
		AuthProvider:                serviceContainer.AuthProvider,
		Services:                    serviceContainer,
		Gateway:                     gateway, // Mount gateway back in router
		PluginManager:               api.NewPluginManagerAdapter(pluginManager),
		ReloadCoordinator:           nil, // Will be set for control instances
		ModelRouterService:          serviceContainer.ModelRouterService, // Enterprise: Model router
		DisableManagementAPI:        cfg.IsEdge(),
		EnableSwagger:               cfg.IsDevelopment(),
		EnableMetrics:               cfg.Observability.EnableMetrics,
		MetricsHandler:              metricsHandler,
		MetricsPath:                 cfg.Observability.MetricsPath,
		MetricsAuthToken:            cfg.Observability.MetricsAuthToken,
		MetricsAllowUnauthenticated: cfg.Observability.MetricsAllowUnauthenticated,
		ClientAddress:               clientAddress,
		PluginEndpointMaxBodySize:   cfg.Gateway.PluginEndpointMaxBodySize,
		PluginEndpointStreamTimeout: cfg.Gateway.PluginEndpointStreamTimeout,
		Version:                     version,
		BuildHash:                   buildHash,
		BuildTime:                   buildTime,
		Overload:                    overloadManager,
		PluginAuth:                  authHooks.CustomAuth,
		TokenAuth:                   authHooks.TokenAuth,
		OnBehalfOfHint:              authHooks.OnBehalfOfHint,
		AppProjects:                 appProjectsOf(gatewayServiceAdapter),
	}

	router := api.SetupRouter(routerConfig)

	// Create HTTP server
	server := newHTTPServer(cfg, router)

	srv := &Server{
		config:          cfg,
		services:        serviceContainer,
		gateway:         gateway,
		gatewayServices: gatewayServiceAdapter,
		pluginManager:   pluginManager,
		router:          router,
		server:          server,
		traceShutdown:   traceShutdown,
		metricsShutdown: metricsShutdown,
		overload:        overloadManager,
		stopOverload:    stopOverload,
		routerConfig:    routerConfig,
		rateLimiter:     rateLimiter,
		version:         version,
		buildHash:       buildHash,
		buildTime:       buildTime,
	}

	return srv, nil
}

// GatewayServices is what the gateway reads its LLMs, prices and budgets from.
func (s *Server) GatewayServices() aiservices.ServiceInterface { return s.gatewayServices }

// SetReloadCoordinator sets the reload coordinator for hub-and-spoke operations (control mode only)
func (s *Server) SetReloadCoordinator(reloadCoordinator *services.ReloadCoordinator) {
	// Since router is already created, we need to recreate it with the reload coordinator
	log.Debug().Msg("Recreating router with reload coordinator for hub-and-spoke endpoints")
	
	// The router's configuration with the reload coordinator added: the
	// same hooks and settings as the router New built.
	routerConfig := *s.routerConfig
	routerConfig.ReloadCoordinator = reloadCoordinator
	s.routerConfig = &routerConfig

	// Recreate router with reload coordinator
	s.router = api.SetupRouter(s.routerConfig)
	s.server.Handler = withClientCertificates(s.config, s.router)
	
	log.Debug().Msg("Router recreated with reload coordinator - hub-and-spoke endpoints now available")
}

// Start starts the unified HTTP server with mounted AI Gateway
func (s *Server) Start() error {
	s.startNativeWorkers()
	log.Debug().
		Int("port", s.config.Server.Port).
		Msg("Starting unified server with management API and mounted AI Gateway")
	log.Debug().
		Str("management_endpoints", "/api/v1/*").
		Str("gateway_endpoints", "/llm/* /tools/* /datasource/*").
		Msg("Available endpoints on single port")

	if s.config.Server.TLSEnabled {
		log.Debug().Msg("Starting server with TLS")
		return s.server.ListenAndServeTLS(
			s.config.Server.TLSCertPath,
			s.config.Server.TLSKeyPath,
		)
	}

	log.Debug().Msg("Starting server without TLS")
	return s.server.ListenAndServe()
}

// Shutdown gracefully shuts down the server
func (s *Server) Shutdown(ctx context.Context) error {
	log.Debug().Msg("Shutting down unified server...")
	if s.stopOverload != nil {
		s.stopOverload()
	}

	// Drain first: the AI Gateway is mounted, so shutting down the main
	// server finishes the requests in flight, and they still run their
	// plugins and record analytics.
	drainErr := s.server.Shutdown(ctx)

	// The reconciler records usage the same way; stop it before waiting.
	s.stopNativeWorkers()

	// Shadow guardrail evaluations still queued record compliance events.
	proxy.DrainShadowGuardrails(ctx)

	// A response is analysed after it is written; wait for that too, so its
	// records reach the data collection plugins before they stop.
	if w, ok := s.gateway.(interface{ WaitForAnalytics(context.Context) error }); ok {
		if err := w.WaitForAnalytics(ctx); err != nil {
			log.Warn().Err(err).Msg("Stopped waiting for response analysis to finish")
		}
	}

	// The context ledger reads the calls just analysed; its rows go out with
	// the last analytics pulse.
	if err := services.CloseContextLedger(ctx); err != nil {
		log.Warn().Err(err).Msg("Context ledger: stopped waiting for the last calls")
	}

	// No request is left to count: close the rate limiter's store (the
	// Redis pool).
	if err := s.rateLimiter.Close(); err != nil {
		log.Warn().Err(err).Msg("Rate limiting: closing the counter store")
	}

	// Then the plugins. The analytics pulse sends what it still buffers to
	// the control server here, so the edge client must still be connected
	// (main.go stops it after this).
	if s.pluginManager != nil {
		log.Debug().Msg("Shutting down plugin manager...")
		if err := s.pluginManager.Shutdown(ctx); err != nil {
			log.Error().Err(err).Msg("Failed to shutdown plugin manager")
		} else {
			log.Debug().Msg("Plugin manager shutdown completed")
		}
	}

	if drainErr != nil {
		return fmt.Errorf("server shutdown failed: %w", drainErr)
	}

	// Flush any buffered spans once no more can be produced.
	if s.traceShutdown != nil {
		if err := s.traceShutdown(ctx); err != nil {
			log.Error().Err(err).Msg("Failed to flush traces on shutdown")
		}
	}
	// Push the last metrics interval, bounded so a dead collector cannot
	// hold up the exit.
	if s.metricsShutdown != nil {
		flushCtx, cancel := context.WithTimeout(ctx, metricsFlushTimeout)
		if err := s.metricsShutdown(flushCtx); err != nil {
			log.Error().Err(err).Msg("Failed to flush metrics on shutdown")
		}
		cancel()
	}

	log.Debug().Msg("Server stopped successfully")
	return nil
}

// GetRouter returns the gin router (useful for testing)
func (s *Server) GetRouter() *gin.Engine {
	return s.router
}

// Health returns the health status of the server
func (s *Server) Health() error {
	// Check if services are healthy
	return s.services.Health()
}

// Reload reloads the AI Gateway configuration
func (s *Server) Reload() error {
	log.Debug().Msg("Reloading AI Gateway configuration...")
	
	if err := s.gateway.Reload(); err != nil {
		log.Error().Err(err).Msg("Failed to reload AI Gateway configuration")
		return fmt.Errorf("failed to reload AI Gateway: %w", err)
	}
	
	log.Debug().Msg("AI Gateway configuration reloaded successfully")
	return nil
}

// attachLLMBudgetChecker lets a guardrail's judge calls be bounded by the
// judge LLM's own budget, when the edge's budget service enforces budgets.
func attachLLMBudgetChecker(adapter any, budget any) {
	a, ok := adapter.(interface {
		SetLLMBudgetChecker(services.LLMBudgetChecker)
	})
	if !ok {
		return
	}
	if c, ok := budget.(services.LLMBudgetChecker); ok {
		a.SetLLMBudgetChecker(c)
	}
}

// rateLimitDecrypter decrypts the rate-limit settings' Redis URL and
// password; without a crypto service, nothing decrypts and the edge counts
// in memory (services.InstalledRateLimitStorage).
func rateLimitDecrypter(crypto services.CryptoServiceInterface) func(string) (string, error) {
	if crypto == nil {
		return func(string) (string, error) { return "", errors.New("no crypto service") }
	}
	return crypto.Decrypt
}

// newHTTPServer is the gateway's HTTP server. ReadHeaderTimeout bounds
// slow-header (Slowloris) clients, at most the configured ReadTimeout.
func newHTTPServer(cfg *config.Config, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              fmt.Sprintf("%s:%d", cfg.Server.Host, cfg.Server.Port),
		Handler:           withClientCertificates(cfg, handler),
		TLSConfig:         clientCertificateTLS(cfg),
		ReadHeaderTimeout: proxy.ReadHeaderTimeout(cfg.Server.ReadTimeout),
		ReadTimeout:       cfg.Server.ReadTimeout,
		WriteTimeout:      cfg.Server.WriteTimeout,
		IdleTimeout:       cfg.Server.IdleTimeout,
	}
}
