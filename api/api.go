package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/auth"
	"github.com/TykTechnologies/midsommar/v2/config"
	appconfig "github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/pkg/clientip"
	"github.com/TykTechnologies/midsommar/v2/pkg/middleware"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthcimd"
	"github.com/TykTechnologies/midsommar/v2/pkg/ociplugins"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/bypassfindings"
	"github.com/TykTechnologies/midsommar/v2/services/licensing"
	"github.com/TykTechnologies/midsommar/v2/services/marketplace_management"
	"github.com/TykTechnologies/midsommar/v2/services/performance"
	"github.com/TykTechnologies/midsommar/v2/services/plugin_security"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly"
	"github.com/TykTechnologies/midsommar/v2/services/sso"
	"github.com/TykTechnologies/midsommar/v2/services/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/services/toolrules"
	"github.com/TykTechnologies/midsommar/v2/services/tykmcp"
	"github.com/TykTechnologies/midsommar/v2/services/webhooks"
	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/csrf"
)

// bodyLogWriter captures the response body while still writing it to the client
type bodyLogWriter struct {
	gin.ResponseWriter
	body *bytes.Buffer
}

// Write implements the io.Writer interface
func (w *bodyLogWriter) Write(b []byte) (int, error) {
	w.body.Write(b)
	return w.ResponseWriter.Write(b)
}

// @title           Midsommar API
// @version         1.0
// @description     This is the API for the Midsommar user and group management system.
// @termsOfService  http://swagger.io/terms/

// @contact.name   API Support
// @contact.url    http://www.swagger.io/support
// @contact.email  support@swagger.io

// @license.name  Apache 2.0
// @license.url   http://www.apache.org/licenses/LICENSE-2.0.html

// @host      localhost:8080
// @BasePath  /api/v1

// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization

type API struct {
	service       *services.Service
	router        *gin.Engine
	serverMu      sync.Mutex
	server        *http.Server
	config        *auth.Config
	disableCORS   bool
	auth          *auth.AuthService
	proxy         *proxy.Proxy
	clusterStatus ClusterStatusFunc
	// spendAnomalyRunner runs the spend anomaly harness's evaluations (see
	// SetSpendAnomalyRunner).
	spendAnomalyRunner spendanomaly.Runner
	// perfReader reads the LLM performance rollups (performanceReader).
	perfReaderOnce sync.Once
	perfReader     *performance.Reader
	// dbReadyGrace is DATABASE_READY_GRACE (see SetDatabaseReadyGrace).
	dbReadyGrace time.Duration
	// managedSettings serves policies to Claude Code (managedSettingsService).
	managedSettingsOnce sync.Once
	managedSettings     *services.ManagedSettingsService
	// toolRules serves the signed tool rules (toolRuleBundles).
	toolRulesOnce sync.Once
	toolRules     *toolrules.Bundles
	// unverifiableCounts are the calls that listUnverifiableCalls shows.
	unverifiableCounts bypassfindings.UnverifiableCounts
	// frontend holds the built admin UI, rooted at its build directory.
	frontend fs.FS
	// basePath is the path prefix the API and UI are served under ("" for
	// the root); see Handler.
	basePath            string
	setupChatRoutesFunc func(*gin.RouterGroup)
	ssoService          sso.Service
	licensingService    licensing.Service

	// Spend anomalies (TAS-64): the running lifecycle store and floors
	// (SetSpendAnomalies), and a store on the API's database when Studio
	// did not hand one over.
	spendStore         *spendanomaly.Store
	spendFloors        spendanomaly.FloorProvider
	spendStoreOnce     sync.Once
	spendStoreFallback *spendanomaly.Store
	// spendSeriesEval computes an anomaly's chart series (built on first use).
	spendSeriesOnce              sync.Once
	spendSeriesEval              *spendanomaly.Evaluator
	pluginSecurityService        plugin_security.Service
	marketplaceManagementService marketplace_management.Service
	// Audit trail (ENT: records management API activity, CE: no-op)
	auditService audit.Service
	// authThrottle counts login, password-reset, registration and OAuth
	// token attempts (C-L6).
	authThrottle *authThrottle
	// uploads limits the tool decisions that each user sends.
	uploads *uploadLimiter
	// cimdFetcher fetches client metadata documents (oauth_cimd.go).
	cimdFetcher *oauthcimd.Fetcher
	// cimdKeyReads is what was last read from the documents of clients that
	// list their keys themselves (oauth_cimd_keys.go).
	cimdKeyReads *cimdKeyReads
	// webhooksFallback answers webhook routes when the service has no
	// webhooks implementation attached (community stub semantics).
	webhooksFallback webhooks.Service
	// tokenAuth is the token authentication service (Enterprise); nil in
	// the Community Edition, where its routes answer 402.
	tokenAuth tokenauth.Service
	// trustDomains manages the SPIFFE trust domains (Enterprise); nil in
	// the Community Edition and in an Enterprise build without it.
	trustDomains tokenauth.TrustDomains
	// tykMCPFallback answers Tyk MCP routes when the service has no
	// implementation attached (community stub semantics).
	tykMCPFallback tykmcp.Service
	// ingestLimits rate-limits Tyk analytics ingest per connection.
	ingestLimits ingestLimiters
	auditHandler gin.HandlerFunc
	// pluginUpgradeOnce guards the first-use construction of the plugin
	// upgrade service (see plugin_upgrade_handlers.go).
	pluginUpgradeOnce sync.Once
	// routePerms maps "METHOD /path" to the permission a route requires.
	// Populated by permRouter at registration; see authz_routes.go.
	routePerms map[string]permEntry
}

// SetAuditService swaps the audit trail implementation. The recording
// middleware is registered once at construction and dispatches through the
// current service, so this may be called after NewAPI (tests use it).
func (a *API) SetAuditService(s audit.Service) {
	a.auditService = s
	if s != nil {
		a.auditHandler = s.Middleware()
	} else {
		a.auditHandler = nil
	}
	// Background services (webhooks) record through the same trail.
	if a.service != nil {
		a.service.SetAuditService(s)
	}
}

// NewAPI builds the API like New but panics where New returns an error, which
// suits tests.
func NewAPI(service *services.Service, disableCORS bool, authService *auth.AuthService, config *auth.Config, proxy *proxy.Proxy, frontend fs.FS, licensingService licensing.Service) *API {
	gin.SetMode(gin.ReleaseMode)
	api, err := New(service, disableCORS, authService, config, proxy, frontend, licensingService)
	if err != nil {
		panic(err)
	}
	return api
}

// New builds the admin API: the gin router with its middleware and routes.
// frontend is the built admin UI rooted at its build directory (ui.FS). New
// leaves gin's process-wide mode to the caller.
func New(service *services.Service, disableCORS bool, authService *auth.AuthService, config *auth.Config, proxy *proxy.Proxy, frontend fs.FS, licensingService licensing.Service) (*API, error) {

	// Use gin.New() instead of gin.Default() to have control over middleware
	// gin.Default() adds Logger and Recovery middleware automatically
	router := gin.New()

	// First of all, so that everything after it sees the client's address.
	proxies, err := clientip.Parse(appconfig.Get("").TrustedProxies)
	if err != nil {
		return nil, err
	}
	if err := proxies.Install(router); err != nil {
		return nil, err
	}
	logger.Infof("%s: %s", clientip.Setting, proxies)

	// Always add recovery middleware (handles panics)
	router.Use(middleware.Recovery())

	// A 500 written while the database was unavailable (a failover) is
	// answered 503 database_unavailable with Retry-After.
	router.Use(databaseUnavailableMiddleware())

	// Only add Gin's request logger if debug logging is enabled
	if logger.IsDebugEnabled() {
		router.Use(requestLogger())
	}

	// Add debug middleware only if DEBUG_HTTP=true
	if appconfig.Get("").DebugHTTP {
		router.Use(func(c *gin.Context) {
			// Log request details
			fmt.Printf("\n[DEBUG] %v | %v | Headers: %v\n", c.Request.Method, c.Request.URL.Path, c.Request.Header)

			// If there's a request body, read and log it
			if c.Request.Body != nil {
				bodyBytes, _ := io.ReadAll(c.Request.Body)
				// Restore the body for subsequent middleware/handlers
				c.Request.Body = io.NopCloser(bytes.NewBuffer(bodyBytes))

				// Try to pretty print if it's JSON
				var prettyJSON bytes.Buffer
				if err := json.Indent(&prettyJSON, bodyBytes, "", "  "); err == nil {
					fmt.Printf("[DEBUG] Request Body:\n%s\n", prettyJSON.String())
				} else {
					fmt.Printf("[DEBUG] Request Body: %s\n", string(bodyBytes))
				}
			}

			// Get the response body
			blw := &bodyLogWriter{body: bytes.NewBufferString(""), ResponseWriter: c.Writer}
			c.Writer = blw

			c.Next()

			// Log response status and body
			fmt.Printf("[DEBUG] Response Status: %d\n", c.Writer.Status())

			// Try to pretty print if it's JSON
			var prettyJSON bytes.Buffer
			if err := json.Indent(&prettyJSON, blw.body.Bytes(), "", "  "); err == nil {
				fmt.Printf("[DEBUG] Response Body:\n%s\n", prettyJSON.String())
			} else {
				fmt.Printf("[DEBUG] Response Body: %s\n", blw.body.String())
			}
		})
	}

	api := &API{
		authThrottle:     newAuthThrottle(),
		uploads:          newUploadLimiter(),
		cimdFetcher:      oauthcimd.NewFetcher(),
		cimdKeyReads:     newCIMDKeyReads(),
		webhooksFallback: webhooks.NewCommunityService(),
		tykMCPFallback:   tykmcp.NewCommunityService(),
		service:          service,
		router:           router,
		disableCORS:      disableCORS,
		auth:             authService,
		config:           config,
		proxy:            proxy,
		frontend:         frontend,
		basePath:         appconfig.NormalizeBasePath(appconfig.Get("").BasePath),
		licensingService: licensingService,
	}
	if service != nil {
		api.tokenAuth = tokenauth.NewService(tokenauth.DepsFor(service))
		api.trustDomains = tokenauth.NewTrustDomains(tokenauth.DepsFor(service))
	}

	// Add telemetry middleware (ENT: tracks API actions, CE: no-op)
	if licensingService != nil {
		router.Use(licensingService.TelemetryMiddleware())
	}

	// Audit trail middleware (ENT: records management API activity, CE: no-op).
	// Registered before authentication so failed logins and rejected requests
	// are captured; the actor is resolved after the handler chain runs.
	// Recording defaults off under TestMode unless AUDIT_ENABLED is set, so
	// unrelated test suites do not write audit rows.
	auditCfg := appconfig.Get("").Audit
	if config.TestMode && os.Getenv("AUDIT_ENABLED") == "" {
		auditCfg.Enabled = false
	}
	api.SetAuditService(audit.NewService(config.DB, auditCfg))
	router.Use(func(c *gin.Context) {
		if api.auditHandler != nil {
			api.auditHandler(c)
			return
		}
		c.Next()
	})

	// Initialize SSO service (ENT: full TIB functionality, CE: stub returning enterprise errors)
	logLevel := "info"
	if config.TestMode {
		logLevel = "debug"
	}

	ssoConfig := &sso.Config{
		APISecret: config.TIBAPISecret,
		LogLevel:  logLevel,
		// The broker's state cookie is Secure exactly when the session cookie is.
		CookieSecure: config.CookieSecure,
		Entitlements: service.EntitlementsService(),
	}
	api.ssoService = sso.NewService(ssoConfig, router, config.DB, service.NotificationService)
	// The identity broker keeps process-wide state; skip it when a host
	// authenticates, since the host may run its own.
	if sso.IsEnterpriseAvailable() && config.LocalAccountsEnabled() {
		if err := api.ssoService.InitInternalTIB(); err != nil {
			return nil, fmt.Errorf("initialize SSO service: %w", err)
		}
	}

	// Initialize Plugin Security service (ENT: full security enforcement, CE: stub allowing all operations)
	var ociLibConfig *ociplugins.OCIConfig
	if config.OCIConfig != nil {
		// Convert config.OCIConfig (interface{}) to *ociplugins.OCIConfig
		// This is set in main.go from appConf.OCIPlugins.ToOCILibConfig()
		if ociCfg, ok := config.OCIConfig.(*ociplugins.OCIConfig); ok {
			ociLibConfig = ociCfg
		}
	}

	pluginSecurityConfig := &plugin_security.Config{
		OCIConfig:                  ociLibConfig,
		AllowInternalNetworkAccess: os.Getenv("ALLOW_INTERNAL_NETWORK_ACCESS") == "true",
	}
	api.pluginSecurityService = plugin_security.NewService(pluginSecurityConfig)

	// Initialize Marketplace Management service (ENT: full CRUD, CE: enterprise-only errors)
	api.marketplaceManagementService = marketplace_management.NewService(config.DB)

	api.setupChatRoutesFunc = api.SetupChatRoutes

	// no CSRF for tests
	if !config.TestMode {
		csrfMiddleware := config.CSRF
		if csrfMiddleware == nil {
			var err error
			if csrfMiddleware, err = api.studioCSRF(); err != nil {
				return nil, err
			}
		}
		api.router.Use(csrfGuard(csrfMiddleware))
	}

	if err := api.setupRoutes(); err != nil {
		return nil, err
	}
	return api, nil
}

// newHTTPServer builds the API http.Server with hardening timeouts.
// ReadHeaderTimeout bounds slow-header (Slowloris) attacks and IdleTimeout
// reaps idle keep-alive connections. ReadTimeout/WriteTimeout are left unset
// deliberately: the API serves long-lived streaming responses (chat/SSE)
// that a global write deadline would sever.
func newHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

func (a *API) Run(addr string, certFile string, keyFile string) error {
	// Create http.Server for graceful shutdown support
	server := newHTTPServer(addr, a.Handler())
	a.serverMu.Lock()
	a.server = server
	a.serverMu.Unlock()

	if certFile != "" && keyFile != "" {
		return server.ListenAndServeTLS(certFile, keyFile)
	}

	return server.ListenAndServe()
}

// Shutdown gracefully shuts down the API server, if Run started one. The
// audit trail goes on: StopAuditTrail.
func (a *API) Shutdown(ctx context.Context) error {
	a.serverMu.Lock()
	server := a.server
	a.serverMu.Unlock()

	a.unverifiableCounts.Stop()
	if server != nil {
		logger.Info("Shutting down API server...")
		if err := server.Shutdown(ctx); err != nil {
			return fmt.Errorf("API server shutdown failed: %w", err)
		}
	}

	if a.authThrottle != nil {
		_ = a.authThrottle.store.Close()
	}

	logger.Info("API server stopped successfully")
	return nil
}

// StopAuditTrail writes the audit records still queued and stops the writer,
// which runs whether or not the router is served by Run. After Shutdown, and
// after the gateway and the control server, whose identity refusals it
// records too.
func (a *API) StopAuditTrail() {
	if a.auditService != nil {
		a.auditService.Stop()
	}
}

// getPaginationParams extracts pagination parameters from the request
// If no parameters are provided, it returns default values for "all" pagination
func getPaginationParams(c *gin.Context) (int, int, bool) {
	pageSize, err := strconv.Atoi(c.DefaultQuery("page_size", "10"))
	if err != nil || pageSize <= 0 {
		pageSize = 10
	}

	pageNumber, err := strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil || pageNumber <= 0 {
		c.AbortWithStatusJSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string "json:\"title\""
				Detail string "json:\"detail\""
			}{{Title: "Bad Request", Detail: "Invalid page number"}},
		})
		return 0, 0, false
	}

	allStr := c.DefaultQuery("all", "false")
	all := strings.ToLower(allStr) == "true"

	return pageSize, pageNumber, all
}

func (a *API) setupRoutes() error {
	// Add global panic recovery middleware
	a.router.Use(middleware.Recovery())

	if a.disableCORS {
		a.router.Use(a.devCorsMiddleware())
	} else {
		a.router.Use(a.corsMiddleware())
	}

	// Prometheus metrics endpoint. Secure by default: requires METRICS_AUTH_TOKEN
	// (bearer auth), or an explicit METRICS_ALLOW_UNAUTHENTICATED=true opt-out
	// (e.g. for in-cluster Kubernetes pod scraping). Otherwise not registered.
	if metricsHandler := metrics.Handler(); metricsHandler != nil {
		conf := config.Get("")
		metricsPath := conf.MetricsPath
		if metricsPath == "" {
			metricsPath = "/metrics"
		}
		middleware.RegisterMetricsEndpoint(a.router, middleware.MetricsEndpointConfig{
			Path:                 metricsPath,
			Handler:              metricsHandler,
			AuthToken:            conf.MetricsAuthToken,
			AllowUnauthenticated: conf.MetricsAllowUnauthenticated,
			Warn:                 logger.Warn,
		})
	}

	a.router.GET("/sun.ico", func(c *gin.Context) {
		faviconFile, err := fs.ReadFile(a.frontend, "sun.ico")
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		c.Data(http.StatusOK, "image/x-icon", faviconFile)
	})

	a.router.GET("/sun-logo.png", func(c *gin.Context) {
		faviconFile, err := fs.ReadFile(a.frontend, "sun-logo.png")
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		c.Data(http.StatusOK, "image/png", faviconFile)
	})

	a.router.GET("/generic-datasource-icon.png", func(c *gin.Context) {
		faviconFile, err := fs.ReadFile(a.frontend, "generic-datasource-icon.png")
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		c.Data(http.StatusOK, "image/png", faviconFile)
	})

	a.router.GET("/generic-llm-logo.png", func(c *gin.Context) {
		faviconFile, err := fs.ReadFile(a.frontend, "generic-llm-logo.png")
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		c.Data(http.StatusOK, "image/png", faviconFile)
	})

	// Serve static files from /build/static
	staticFS, err := fs.Sub(a.frontend, "static")
	if err != nil {
		return fmt.Errorf("frontend static files: %w", err)
	}
	a.router.StaticFS("/static", http.FS(staticFS))

	// Serve logos from /build/logos
	logosFS, err := fs.Sub(a.frontend, "logos")
	if err != nil {
		return fmt.Errorf("frontend logos: %w", err)
	}
	a.router.StaticFS("/logos", http.FS(logosFS))

	// OAuth 2.0 Authorization Server Endpoints - must be registered before NoRoute
	public := a.router.Group("/")
	oauthGroup := public.Group("/oauth")
	{
		// Dynamic Client Registration - public endpoint for now (auth will be added later)
		oauthGroup.POST("/register_client", a.handleRegisterOAuthClient)
		oauthGroup.OPTIONS("/register_client", a.handleRegisterOAuthClient)
		// Authorization Endpoint - requires user authentication (user logs in to grant access)
		// This endpoint will now redirect to a consent page if needed.
		oauthGroup.GET("/authorize", a.auth.AuthMiddlewareOr(a.sendToLogin), refuseServiceAccount(), a.handleOAuthAuthorize)
		oauthGroup.OPTIONS("/authorize", a.handleOAuthAuthorize)
		// Token Endpoint - typically requires client authentication
		oauthGroup.POST("/token", a.authThrottle.perIP(limitOAuthPerIP), a.handleOAuthToken)
		oauthGroup.OPTIONS("/token", a.handleOAuthToken)

		// Endpoints for consent screen flow - require user authentication
		oauthGroup.GET("/consent_details", a.auth.AuthMiddleware(), refuseServiceAccount(), a.handleGetConsentDetails)
		oauthGroup.OPTIONS("/consent_details", a.handleGetConsentDetails)
		oauthGroup.POST("/submit_consent", a.auth.AuthMiddleware(), refuseServiceAccount(), a.handleSubmitConsent)
		oauthGroup.OPTIONS("/submit_consent", a.handleSubmitConsent)

		// Device authorization grant (RFC 8628; Enterprise): the client's
		// request. GET /oauth/device is the approval page (the SPA); its
		// lookup and decision are under /auth/ below.
		oauthGroup.POST("/device_authorization", a.authThrottle.perIP(limitOAuthPerIP), a.handleDeviceAuthorization)
		oauthGroup.OPTIONS("/device_authorization", a.handleDeviceAuthorization)
		// Token revocation (RFC 7009): client-authenticated, no cookie.
		oauthGroup.POST("/revoke", a.authThrottle.perIP(limitOAuthPerIP), a.handleOAuthRevoke)
		oauthGroup.OPTIONS("/revoke", a.handleOAuthRevoke)
	}
	// Sign-in clients of coding agents (znqr.32; Enterprise): one path per
	// agent type, which names the client (Claude Code sends no client_id).
	signIn := public.Group(models.SignInPathPrefix+"/:agentType", a.resolveSignInClient())
	{
		signIn.GET("/.well-known/oauth-authorization-server", a.handleSignInMetadata)
		signIn.OPTIONS("/.well-known/oauth-authorization-server", a.handleSignInMetadata)
		signIn.GET("/managed/settings", a.authThrottle.perIP(limitSettingsPerIP), a.handleManagedSettings)
		signIn.GET("/policy", a.authThrottle.perIP(limitSettingsPerIP), a.handlePolicyHelper)
		signIn.GET("/setup", a.authThrottle.perIP(limitSettingsPerIP), a.getSignedInAgentSetup)
		signIn.GET("/codex/config/bundle", a.authThrottle.perIP(limitSettingsPerIP), a.handleCodexConfigBundle)
		signIn.GET("/tool-rules/bundle", a.authThrottle.perIP(limitSettingsPerIP), a.handleToolRulesBundle)
		signIn.POST("/tool-rules/decisions", a.handleToolDecisions) // with its own limits
		signIn.POST("/vcs-report", a.handleVCSReport)               // with its own limits
		signIn.GET("/oauth/authorize", a.auth.AuthMiddlewareOr(a.sendToLogin), refuseServiceAccount(), a.handleOAuthAuthorize)
		signIn.OPTIONS("/oauth/authorize", a.handleOAuthAuthorize)
		signIn.POST("/oauth/device_authorization", a.authThrottle.perIP(limitOAuthPerIP), a.handleDeviceAuthorization)
		signIn.OPTIONS("/oauth/device_authorization", a.handleDeviceAuthorization)
		signIn.POST("/oauth/token", a.authThrottle.perIP(limitOAuthPerIP), a.handleOAuthToken)
		signIn.OPTIONS("/oauth/token", a.handleOAuthToken)
		signIn.POST("/oauth/revoke", a.authThrottle.perIP(limitOAuthPerIP), a.handleOAuthRevoke)
		signIn.OPTIONS("/oauth/revoke", a.handleOAuthRevoke)
	}
	// AS Metadata - public
	public.GET("/.well-known/oauth-authorization-server", a.handleOAuthMetadata)
	public.OPTIONS("/.well-known/oauth-authorization-server", a.handleOAuthMetadata)
	if a.basePath != "" {
		// Under a base path the issuer carries it, and RFC 8414 clients ask
		// the host root for /.well-known/oauth-authorization-server/ai-studio.
		// A request that reaches Studio without the prefix is routed as is
		// (withBasePath), so serve it here too instead of the SPA fallback.
		public.GET("/.well-known/oauth-authorization-server"+a.basePath, a.handleOAuthMetadata)
		public.OPTIONS("/.well-known/oauth-authorization-server"+a.basePath, a.handleOAuthMetadata)
	}
	// A sign-in client's issuer has a path (/x/{agent-type}), so RFC 8414
	// clients such as OpenCode ask for its metadata here, not under /x/.
	issuerPaths := []string{""}
	if a.basePath != "" {
		issuerPaths = append(issuerPaths, a.basePath)
	}
	for _, base := range issuerPaths {
		path := oauthMetadataPath + base + models.SignInPathPrefix + "/:agentType"
		public.GET(path, a.resolveSignInClient(), a.handleSignInMetadata)
		public.OPTIONS(path, a.resolveSignInClient(), a.handleSignInMetadata)
	}

	// Serve index.html for all other routes, including /reset-password
	a.router.NoRoute(func(c *gin.Context) {
		// Files at the root of the build (manifest.json, robots.txt, ...)
		if serveBuildRootFile(c, a.frontend) {
			return
		}

		// Check if it's a static file request
		if strings.HasPrefix(c.Request.URL.Path, "/static/") ||
			strings.HasPrefix(c.Request.URL.Path, "/logos/") ||
			strings.HasSuffix(c.Request.URL.Path, ".ico") ||
			strings.HasSuffix(c.Request.URL.Path, ".png") {
			c.Next()
			return
		}

		// Reject WebSocket/dev-server paths that shouldn't be handled by the SPA
		if c.Request.URL.Path == "/ws" {
			c.Status(http.StatusNotFound)
			return
		}

		// A sign-in client's path that no route serves is a 404: the coding
		// agent that asks for it cannot read a page.
		if p := c.Request.URL.Path; p == models.SignInPathPrefix || strings.HasPrefix(p, models.SignInPathPrefix+"/") {
			c.JSON(http.StatusNotFound, OAuthErrorResponse{Error: "not_found"})
			return
		}

		// For all other routes, serve the frontend application
		indexFile, err := fs.ReadFile(a.frontend, "index.html")
		if err != nil {
			c.String(http.StatusInternalServerError, "Could not read index.html")
			return
		}
		c.Data(http.StatusOK, "text/html; charset=utf-8", injectBootstrap(indexFile, a.frontendBootstrap()))
	})

	a.router.GET("/csrf-token", func(c *gin.Context) {
		c.Header("X-CSRF-Token", csrf.Token(c.Request))
		c.Status(http.StatusOK)
	})

	// Analytics endpoints for portal users
	portalAnalytics := a.router.Group("/analytics")
	portalAnalytics.Use(a.auth.AuthMiddleware())
	portalAnalytics.Use(refuseServiceAccount())
	portalAnalytics.GET("/token-usage-and-cost-for-app", a.getTokenUsageAndCostForApp)
	portalAnalytics.GET("/budget-usage-for-app", a.getBudgetUsageForApp)

	// Public routes. Studio's own accounts (passwords, registration, email
	// verification) are off when a host application authenticates.
	local := a.localAccountsOnly()
	public.POST("/auth/login", local, a.handleLogin)
	public.POST("/auth/register", local, a.authThrottle.perIP(limitRegisterPerIP), a.handleRegister)
	public.POST("/auth/forgot-password", local, a.handleForgotPassword)
	public.POST("/auth/reset-password", local, a.authThrottle.perIP(limitResetPerIP), a.handleResetPassword)
	public.GET("/auth/validate-reset-token", local, a.authThrottle.perIP(limitResetPerIP), a.handleValidateResetToken)
	public.GET("/auth/verify-email", local, a.handleVerifyEmail)
	public.POST("/auth/resend-verification", local, a.handleResendVerification)
	public.GET("/auth/config", a.handleGetConfig)
	public.GET("/auth/features", a.handleFeatureSet)
	// The device approval page's lookup and decision. They take the user's
	// session cookie, so they stay out of /oauth/ (exempt from the CSRF
	// guard): a cross-site page must not approve an attacker's user code.
	public.GET("/auth/device_details", a.auth.AuthMiddleware(), refuseServiceAccount(), a.handleDeviceDetails)
	public.POST("/auth/device_decision", a.auth.AuthMiddleware(), refuseServiceAccount(), a.handleDeviceDecision)

	// Health and readiness endpoints (unauthenticated)
	public.GET("/healthz", a.handleHealth)
	public.GET("/health", a.handleHealth)
	public.GET("/readyz", a.handleReadiness)
	public.GET("/ready", a.handleReadiness)

	// routes for portal users
	authed := public.Group("/common")
	authed.Use(a.auth.AuthMiddleware())
	authed.Use(serviceAccountCommonGate())
	authed.Use(a.rbacContext())
	authed.POST("/logout", a.handleLogout)
	authed.GET("/me", a.handleMe)
	// Self-service profile: preferences and the caller's own API key. Same
	// policy and service path as the admin user routes, scoped to the caller.
	authed.GET("/me/preferences", a.getMyPreferences)
	authed.GET("/me/app-quota", a.getMyAppQuota)
	authed.GET("/notices", a.getMyNotices)
	authed.POST("/notices/:key/dismiss", a.dismissMyNotice)
	authed.PATCH("/me/preferences", a.updateMyPreferences)
	authed.POST("/me/api-key/roll", a.rollMyAPIKey)
	authed.DELETE("/me/api-key", a.revokeMyAPIKey)
	authed.GET("/system", a.handleFeatureSet)
	// What the user may navigate to, for the console's admin drawer and a
	// host that draws Studio's navigation itself (nav.go).
	authed.GET("/nav", a.getNavManifest)

	// PORTAL FEATURES
	authed.GET("/catalogues/:id/llms", a.getCatalogueLLMs)
	// The unified catalog: everything the caller can build with, one shape,
	// plus per-item detail pages (portal_catalog_handlers.go).
	authed.GET("/catalog", a.getPortalCatalog)
	authed.GET("/catalog/llms/:id", a.getPortalCatalogLLM)
	authed.GET("/catalog/datasources/:id", a.getPortalCatalogDatasource)
	authed.GET("/catalog/tools/:id", a.getPortalCatalogTool)
	authed.GET("/catalog/mcp-servers/:id", a.getPortalCatalogMCPServer)
	authed.GET("/catalog/model-routers/:id", a.getPortalCatalogModelRouter)
	authed.GET("/catalog/semantic-routers/:id", a.getPortalCatalogSemanticRouter)
	authed.GET("/catalog/resources/:plugin_id/:slug/:id", a.getPortalCatalogPluginResource)
	// Projects (Enterprise): the caller's own invites ...
	authed.GET("/project-invites", a.listMyProjectInvites)
	authed.POST("/project-invites/:id/decline", a.declineMyProjectInvite)
	authed.POST("/project-invites/:id/accept", a.acceptMyProjectInvite)
	// ... and memberships (the member App's key, never called an App here).
	authed.GET("/projects", a.listMyProjects)
	authed.GET("/projects/:id", a.getMyProject)
	authed.POST("/projects/:id/leave", a.leaveMyProject)
	authed.GET("/projects/:id/key", a.getMyProjectKey)
	authed.POST("/projects/:id/key/rotate", a.rotateMyProjectKey)
	authed.GET("/projects/:id/usage", a.getMyProjectUsage)
	authed.GET("/projects/:id/agent-setup", a.getMyProjectAgentSetup)
	// ... and their personal key (never the management API key).
	authed.GET("/personal-key", a.getMyPersonalKey)
	authed.POST("/personal-key", a.createMyPersonalKey)
	authed.DELETE("/personal-key", a.revokeMyPersonalKey)
	authed.POST("/personal-key/rotate", a.rotateMyPersonalKey)
	authed.PUT("/personal-key/default-project", a.setMyDefaultProject)
	// My agents (znqr.69): the caller's own agent Apps and their projects'
	// agents, never another user's (portal_agent_handlers.go).
	authed.GET("/agent-identities", a.listMyAgents)
	authed.GET("/agent-identities/:id", a.getMyAgent)
	// ... registered here (znqr.70), awaiting an administrator, and
	// suspended or resumed by their owner or their project's Lead.
	authed.POST("/agent-identities", a.registerMyAgent)
	authed.POST("/agent-identities/:id/suspend", a.suspendMyAgent)
	authed.POST("/agent-identities/:id/resume", a.resumeMyAgent)
	authed.GET("/agent-identity-issuers", a.listMyAgentIssuers)
	authed.GET("/agent-identity-projects", a.listMyAgentProjects)
	authed.GET("/apps", a.getUserApps)
	authed.GET("/apps/usage-summary", a.getUserAppsUsageSummary)
	authed.POST("/apps", a.createUserApp)
	authed.GET("/accessible-llms", a.getUserAccessibleLLMs)
	authed.GET("/apps/:id", a.getUserAppDetails)
	authed.GET("/apps/:id/agent-setup", a.getMyAppAgentSetup)
	authed.DELETE("/apps/:id", a.deleteUserApp)
	authed.GET("/apps/:id/plugin-resources", a.getAppPluginResources)
	authed.GET("/apps/:id/mcp", a.getUserAppMCP)
	authed.GET("/mcp/connections", a.listPortalMCPConnections)
	authed.POST("/apps/:id/mcp/credentials", a.mintUserAppMCPCredential)
	authed.POST("/apps/:id/mcp/credentials/:cid/rotate", a.rotateUserAppMCPCredential)
	authed.POST("/apps/:id/mcp/credentials/:cid/revoke", a.revokeUserAppMCPCredential)
	authed.PUT("/apps/:id/mcp/aggregators/:connectionId", a.setUserAppMCPAggregator)
	// Spend anomalies of the scopes the caller owns (TAS-66); 404 while
	// SPEND_ANOMALIES_ENABLED is off and for anyone else's anomaly.
	mySpend := authed.Group("", a.requireSpendAnomaliesEnabled())
	mySpend.GET("/spend-anomalies", a.listMySpendAnomalies)
	mySpend.GET("/spend-anomalies/:id", a.getMySpendAnomaly)
	mySpend.POST("/spend-anomalies/:id/acknowledge", a.acknowledgeMySpendAnomaly)

	// CHAT FEATURES
	authed.GET("/data-catalogues/:id/datasources", a.getDataCatalogueDatasources)
	authed.GET("/agents", a.HandleListAgents)                // List accessible agents for current user
	authed.GET("/agents/:id", a.HandleGetAgent)              // Get specific agent
	authed.GET("/agents/:id/stream", a.HandleAgentSSE)       // Establish SSE connection for agent
	authed.POST("/agents/:id/message", a.HandleAgentMessage) // Send message to agent session
	a.SetupAgentV2Routes(authed)                             // v2: per-turn streamed runs for assistant-ui
	// Use secure version for portal users that hides sensitive fields like auth_key and oas_spec
	authed.GET("/tool-catalogues/:id/tools", a.getToolCatalogueToolsSecure)
	// Route for tool documentation page
	authed.GET("/tools/:id/docs", a.GetToolDocumentation)
	// Route to get user apps that have access to a tool
	authed.GET("/tools/:id/user-apps", a.getToolUserApps)
	authed.GET("/users/:user_id/chat-history-records", a.getUserChatHistoryRecords)
	authed.GET("/accessible-datasources", a.getUserAccessibleDataSources)
	authed.GET("/accessible-tools", a.getUserAccessibleTools)
	authed.GET("/accessible-plugin-resources", a.getUserAccessiblePluginResources)
	authed.GET("/plugin-resource-types", a.listSubmittablePluginResourceTypes)
	authed.GET("/history", a.listChatHistoryRecordsForMe)
	authed.GET("/chat-sessions/:id/defaults", a.getChatDefaults)
	authed.GET("/sessions/:session_id/messages", a.getLastCMessagesForSession)
	authed.PUT("/chat-history-records/:session_id/name", a.updateChatHistoryRecordName)

	// Portal analytics endpoints with proper user validation
	authed.GET("/apps/:id/analytics/usage", a.getUserAppUsage)
	authed.GET("/apps/:id/analytics/mcp", a.getUserAppMCPUsage)
	authed.GET("/apps/:id/analytics/interactions", a.getUserAppInteractions)
	authed.GET("/apps/:id/guardrail-blocks", a.getUserAppGuardrailBlocks)
	authed.POST("/apps/:id/guardrail-blocks/:event_id/report", a.reportGuardrailBlock)

	// Notification routes
	notificationHandlers := NewNotificationHandlers(a.service.NotificationService)
	authed.GET("/api/v1/notifications", notificationHandlers.ListNotifications)
	authed.GET("/api/v1/notifications/unread/count", notificationHandlers.UnreadCount)
	authed.PUT("/api/v1/notifications/:id/read", notificationHandlers.MarkAsRead)
	authed.PUT("/api/v1/notifications/read-all", notificationHandlers.MarkAllAsRead)

	// Portal plugin routes (any authenticated user, no admin required)
	authed.GET("/plugins/portal-ui-registry", a.getPortalUIRegistry)
	authed.GET("/plugins/portal-sidebar-menu", a.getPortalSidebarMenuItems)
	authed.POST("/plugins/:id/portal-rpc/:method", a.callPortalPluginRPC)
	authed.GET("/plugins/assets/:id/*filepath", a.servePluginAsset)

	// UGC Submission routes (portal users)
	authed.POST("/submissions", a.createSubmission)
	authed.GET("/submissions", a.listMySubmissions)
	authed.GET("/submissions/:id", a.getMySubmission)
	authed.PATCH("/submissions/:id", a.updateMySubmission)
	authed.DELETE("/submissions/:id", a.deleteMySubmission)
	authed.POST("/submissions/:id/submit", a.submitSubmission)
	authed.GET("/submissions/attestation-templates", a.getAttestationTemplatesForSubmission)
	authed.POST("/submissions/update", a.createUpdateSubmission)
	authed.POST("/submissions/validate-spec", a.validateOASSpec)
	authed.GET("/submissions/:id/activities", a.getMySubmissionActivities)

	v1 := a.permGroup(public.Group("/api/v1"))
	v1.Raw().Use(a.auth.AuthMiddleware())
	v1.Raw().Use(a.rbacContext())
	// Enforces the per-route permission annotations. CE resolves admins to
	// the wildcard, so this is the historical AdminOnly() check there.
	v1.Raw().Use(a.requireRoutePermission())

	// User routes
	v1.POST("/logout", authz.AnyAdmin, a.handleLogout)
	v1.POST("/users", authz.Write("users"), a.createUser)
	// The two user reads are also lookups for Workspace writers, who get a
	// reduced, filtered answer (workspace_lookups.go). Every other /users
	// route needs users permissions globally.
	v1.InWorkspace().HandleAnyFn("GET", "/users/:id", lookupPerms(authz.Read("users"), usersLookupWrites...), a.userLookup(a.getUser))
	v1.PATCH("/users/:id", authz.Write("users"), a.updateUser)
	v1.DELETE("/users/:id", authz.Delete("users"), a.deleteUser)
	v1.InWorkspace().HandleAnyFn("GET", "/users", lookupPerms(authz.Read("users"), usersLookupWrites...), a.usersLookup(a.listUsers))
	v1.GET("/users/:id/catalogues", authz.Read("users"), a.getUserAccessibleCatalogues)
	v1.POST("/users/:id/roll-api-key", authz.Write("users"), a.rollUserAPIKey)
	v1.DELETE("/users/:id/api-key", authz.Write("users"), a.revokeUserAPIKey)
	v1.POST("/users/:id/disable", authz.Write("users"), a.disableUser)
	v1.POST("/users/:id/enable", authz.Write("users"), a.enableUser)
	v1.POST("/users/:id/password", authz.Write("users"), a.setUserPassword)
	v1.POST("/users/:id/password-reset", authz.Write("users"), a.sendUserPasswordReset)
	v1.POST("/users/:id/skip-quick-start", authz.Write("users"), a.skipUserQuickStart)

	// Group routes
	v1.POST("/groups", authz.Write("groups"), a.createGroup)
	v1.GET("/groups/:id", authz.Read("groups"), a.getGroup)
	v1.PATCH("/groups/:id", authz.Write("groups"), a.updateGroup)
	v1.DELETE("/groups/:id", authz.Delete("groups"), a.deleteGroup)
	a.registerGroupExternalIDRoutes(v1)
	// Also the team lookup of the App form (workspace_lookups.go).
	v1.InWorkspace().HandleAnyFn("GET", "/groups", lookupPerms(authz.Read("groups"), groupsLookupWrites...), a.groupsLookup(a.listGroups))
	v1.POST("/groups/:id/users", authz.Write("groups"), a.addUserToGroup)
	v1.DELETE("/groups/:id/users/:userId", authz.Delete("groups"), a.removeUserFromGroup)
	v1.GET("/groups/:id/users", authz.Read("groups"), a.listGroupUsers)
	v1.POST("/groups/:id/catalogues", authz.Write("groups"), a.addCatalogueToGroup)
	v1.DELETE("/groups/:id/catalogues/:catalogueId", authz.Delete("groups"), a.removeCatalogueFromGroup)
	v1.GET("/groups/:id/catalogues", authz.Read("groups"), a.listGroupCatalogues)
	v1.GET("/users/:id/groups", authz.Read("users"), a.getUserGroups)
	v1.POST("/groups/:id/data-catalogues", authz.Write("groups"), a.addDataCatalogueToGroup)
	v1.DELETE("/groups/:id/data-catalogues/:dataCatalogueId", authz.Delete("groups"), a.removeDataCatalogueFromGroup)
	v1.GET("/groups/:id/data-catalogues", authz.Read("groups"), a.listGroupDataCatalogues)
	v1.POST("/groups/:id/tool-catalogues", authz.Write("groups"), a.addToolCatalogueToGroup)
	v1.DELETE("/groups/:id/tool-catalogues/:toolCatalogueId", authz.Delete("groups"), a.removeToolCatalogueFromGroup)
	v1.GET("/groups/:id/tool-catalogues", authz.Read("groups"), a.listGroupToolCatalogues)
	v1.PUT("/groups/:id/catalogues", authz.Write("groups"), a.updateGroupCatalogues)
	v1.PUT("/groups/:id/users", authz.Write("groups"), a.updateGroupUsers)
	// Team budgets (Enterprise; CE answers 402)
	v1.GET("/groups/:id/budget", authz.Read("groups"), a.getTeamBudget)
	v1.PUT("/groups/:id/budget", authz.Write("groups"), a.setTeamBudget)
	v1.DELETE("/groups/:id/budget", authz.Delete("groups"), a.deleteTeamBudget)
	v1.POST("/groups/:id/budget/reset", authz.Write("groups"), a.resetTeamBudget)
	v1.GET("/team-budgets/settings", authz.Read("groups"), a.getTeamBudgetSettings)
	v1.PUT("/team-budgets/settings", authz.Write("groups"), a.setTeamBudgetSettings)
	v1.PUT("/users/:id/budget-team", authz.Write("users"), a.setUserBudgetTeam)
	a.registerIdentityBudgetRoutes(v1)
	a.registerBudgetSettingsRoutes(v1)
	a.registerSessionCapRoutes(v1)
	// Projects (Enterprise; CE answers 402)
	a.registerProjectRoutes(v1)
	// Licence (Owner only; the handlers check; CE answers 402)
	v1.GET("/license", authz.AnyAdmin, a.getLicense)
	v1.DELETE("/license/namespaces/:namespace", authz.AnyAdmin, a.releaseLicensedNamespace)
	// Per-member App quota of self-service creation (Enterprise; CE answers 402)
	v1.GET("/groups/:id/app-quota", authz.Read("groups"), a.getTeamAppQuota)
	v1.PUT("/groups/:id/app-quota", authz.Write("groups"), a.setTeamAppQuota)
	v1.DELETE("/groups/:id/app-quota", authz.Delete("groups"), a.deleteTeamAppQuota)

	// LLM routes
	v1.InWorkspace().POST("/llms", authz.Write("llms"), a.createLLM)
	v1.InWorkspace().GET("/llms/:id", authz.Read("llms"), a.getLLM)
	v1.InWorkspace().PATCH("/llms/:id", authz.Write("llms"), a.updateLLM)
	v1.InWorkspace().POST("/llms/:id/activate", authz.Publish("llms"), a.activateLLM)
	v1.InWorkspace().POST("/llms/:id/deactivate", authz.Publish("llms"), a.deactivateLLM)
	v1.InWorkspace().DELETE("/llms/:id", authz.Delete("llms"), a.deleteLLM)
	v1.InWorkspace().GET("/llms", authz.Read("llms"), a.listLLMs)
	v1.InWorkspace().GET("/llms/search", authz.Read("llms"), a.searchLLMs)
	v1.InWorkspace().GET("/llms/max-privacy-score", authz.Read("llms"), a.getLLMsByMaxPrivacyScore)
	v1.InWorkspace().GET("/llms/min-privacy-score", authz.Read("llms"), a.getLLMsByMinPrivacyScore)
	v1.InWorkspace().GET("/llms/privacy-score-range", authz.Read("llms"), a.getLLMsByPrivacyScoreRange)
	v1.InWorkspace().GET("/llms/:id/dependents", authz.Read("llms"), a.getLLMDependents)
	// Performance analytics (TAS-135): read on the LLM, which is read-global.
	v1.InWorkspace().GET("/llms/:id/performance", authz.Read("llms"), a.getLLMPerformance)
	v1.InWorkspace().GET("/llms/:id/performance/series", authz.Read("llms"), a.getLLMPerformanceSeries)
	v1.InWorkspace().GET("/llms/:id/performance/breakdown", authz.Read("llms"), a.getLLMPerformanceBreakdown)
	v1.InWorkspace().GET("/llms/:id/performance/models", authz.Read("llms"), a.getLLMPerformanceModels)
	v1.InWorkspace().GET("/performance/llms", authz.Read("llms"), a.listLLMPerformance)
	v1.InWorkspace().GET("/performance/model-comparison", authz.Read("llms"), a.compareModelPerformance)
	// Key material: write in the LLM's Workspace, who can rotate it anyway.
	v1.InWorkspace().GET("/llms/:id/resource-signing-key", authz.Write("llms"), a.onObject(&models.LLM{}, authz.Write("llms")), a.getLLMResourceSigningKey)
	v1.InWorkspace().POST("/llms/:id/resource-signing-key/rotate", authz.Write("llms"), a.rotateLLMResourceSigningKey)
	// Bulk actions resolve their permission from the body: publish for
	// activate/deactivate, delete for delete (bulk_handlers.go).
	v1.InWorkspace().HandleFn("POST", "/llms/bulk", bulkActionPermission("llms"), a.bulkLLMs)
	// PUT, GET and DELETE /llms/by-external-id/{external_id} (TAS-49).
	registerExternalIDRoutes(v1.InWorkspace(), a.llmExternalIDRoutes())

	// Catalogue routes
	v1.InWorkspace().POST("/catalogues", authz.Write("catalogues"), a.createCatalogue)
	v1.InWorkspace().GET("/catalogues/:id", authz.Read("catalogues"), a.onVisibleObject("catalogues", &models.Catalogue{}, authz.Read("catalogues"), catalogueNotFound), a.getCatalogue)
	v1.InWorkspace().PATCH("/catalogues/:id", authz.Write("catalogues"), a.onVisibleObject("catalogues", &models.Catalogue{}, authz.Write("catalogues"), catalogueNotFound), a.updateCatalogue)
	v1.InWorkspace().DELETE("/catalogues/:id", authz.Delete("catalogues"), a.onVisibleObject("catalogues", &models.Catalogue{}, authz.Delete("catalogues"), catalogueNotFound), a.deleteCatalogue)
	v1.InWorkspace().GET("/catalogues", authz.Read("catalogues"), a.listCatalogues)
	v1.InWorkspace().GET("/catalogues/search", authz.Read("catalogues"), a.searchCatalogues)
	v1.InWorkspace().GET("/catalogues/search-by-stub", authz.Read("catalogues"), a.searchCataloguesByNameStub)
	v1.InWorkspace().POST("/catalogues/:id/llms", authz.Write("catalogues"), a.onVisibleObject("catalogues", &models.Catalogue{}, authz.Write("catalogues"), catalogueNotFound), a.addLLMToCatalogue)
	v1.InWorkspace().DELETE("/catalogues/:id/llms/:llmId", authz.Delete("catalogues"), a.onVisibleObject("catalogues", &models.Catalogue{}, authz.Delete("catalogues"), catalogueNotFound), a.removeLLMFromCatalogue)
	v1.InWorkspace().GET("/catalogues/:id/llms", authz.Read("catalogues"), a.onVisibleObject("catalogues", &models.Catalogue{}, authz.Read("catalogues"), catalogueNotFound), a.listCatalogueLLMs)
	v1.InWorkspace().GET("/catalogues/:id/groups", authz.Read("catalogues"), a.onVisibleObject("catalogues", &models.Catalogue{}, authz.Read("catalogues"), catalogueNotFound), a.getCatalogueGroups)
	v1.InWorkspace().GET("/catalogues/:id/routers", authz.Read("catalogues"), a.onVisibleObject("catalogues", &models.Catalogue{}, authz.Read("catalogues"), catalogueNotFound), a.getCatalogueRouters)
	v1.InWorkspace().PUT("/catalogues/:id/routers", authz.Write("catalogues"), a.onVisibleObject("catalogues", &models.Catalogue{}, authz.Write("catalogues"), catalogueNotFound), a.setCatalogueRouters)
	a.registerCatalogueExternalIDRoutes(v1.InWorkspace())

	// Tag routes
	v1.POST("/tags", authz.Write("tags"), a.createTag)
	v1.GET("/tags/:id", authz.Read("tags"), a.getTag)
	v1.PATCH("/tags/:id", authz.Write("tags"), a.updateTag)
	v1.DELETE("/tags/:id", authz.Delete("tags"), a.deleteTag)
	v1.GET("/tags", authz.Read("tags"), a.listTags)
	v1.GET("/tags/search", authz.Read("tags"), a.searchTags)

	// Datasource routes
	v1.InWorkspace().POST("/datasources", authz.Write("datasources"), a.createDatasource)
	v1.InWorkspace().GET("/datasources/:id", authz.Read("datasources"), a.getDatasource)
	v1.InWorkspace().PATCH("/datasources/:id", authz.Write("datasources"), a.updateDatasource)
	v1.InWorkspace().POST("/datasources/:id/activate", authz.Publish("datasources"), a.onObject(&models.Datasource{}, authz.Publish("datasources")), a.activateDatasource)
	v1.InWorkspace().POST("/datasources/:id/deactivate", authz.Publish("datasources"), a.onObject(&models.Datasource{}, authz.Publish("datasources")), a.deactivateDatasource)
	v1.InWorkspace().DELETE("/datasources/:id", authz.Delete("datasources"), a.onObject(&models.Datasource{}, authz.Delete("datasources")), a.deleteDatasource)
	// PUT, GET and DELETE /datasources/by-external-id/{external_id} (TAS-49).
	registerExternalIDRoutes(v1.InWorkspace(), a.datasourceExternalIDRoutes())
	v1.InWorkspace().GET("/datasources", authz.Read("datasources"), a.listDatasources)
	v1.InWorkspace().GET("/datasources/search", authz.Read("datasources"), a.searchDatasources)
	v1.InWorkspace().GET("/datasources/by-tag", authz.Read("datasources"), a.getDatasourcesByTag)
	v1.InWorkspace().POST("/datasources/:id/filestores/:filestore_id", authz.Write("datasources"), a.onObject(&models.Datasource{}, authz.Write("datasources")), a.addFileStoreToDatasource)
	v1.InWorkspace().DELETE("/datasources/:id/filestores/:filestore_id", authz.Delete("datasources"), a.onObject(&models.Datasource{}, authz.Delete("datasources")), a.removeFileStoreFromDatasource)
	v1.InWorkspace().POST("/datasources/:id/process-embeddings", authz.Execute("datasources"), a.onObject(&models.Datasource{}, authz.Execute("datasources")), a.ProcessFileEmbeddingHandler)
	v1.InWorkspace().POST("/datasources/:id/clone", authz.Write("datasources"), a.onObject(&models.Datasource{}, authz.Write("datasources")), a.cloneDatasource)
	v1.InWorkspace().GET("/datasources/:id/dependents", authz.Read("datasources"), a.getDatasourceDependents)
	v1.InWorkspace().HandleFn("POST", "/datasources/bulk", bulkActionPermission("datasources"), a.bulkDatasources)

	// Data Catalogue routes
	v1.InWorkspace().POST("/data-catalogues", authz.Write("data-catalogues"), a.createDataCatalogue)
	v1.InWorkspace().GET("/data-catalogues/:id", authz.Read("data-catalogues"), a.onVisibleObject("data-catalogues", &models.DataCatalogue{}, authz.Read("data-catalogues"), dataCatalogueNotFound), a.getDataCatalogue)
	v1.InWorkspace().PATCH("/data-catalogues/:id", authz.Write("data-catalogues"), a.onVisibleObject("data-catalogues", &models.DataCatalogue{}, authz.Write("data-catalogues"), dataCatalogueNotFound), a.updateDataCatalogue)
	v1.InWorkspace().DELETE("/data-catalogues/:id", authz.Delete("data-catalogues"), a.onVisibleObject("data-catalogues", &models.DataCatalogue{}, authz.Delete("data-catalogues"), dataCatalogueNotFound), a.deleteDataCatalogue)
	v1.InWorkspace().GET("/data-catalogues", authz.Read("data-catalogues"), a.listDataCatalogues)
	v1.InWorkspace().GET("/data-catalogues/search", authz.Read("data-catalogues"), a.searchDataCatalogues)
	v1.InWorkspace().POST("/data-catalogues/:id/tags", authz.Write("data-catalogues"), a.onVisibleObject("data-catalogues", &models.DataCatalogue{}, authz.Write("data-catalogues"), dataCatalogueNotFound), a.addTagToDataCatalogue)
	v1.InWorkspace().DELETE("/data-catalogues/:id/tags/:tagId", authz.Delete("data-catalogues"), a.onVisibleObject("data-catalogues", &models.DataCatalogue{}, authz.Delete("data-catalogues"), dataCatalogueNotFound), a.removeTagFromDataCatalogue)
	v1.InWorkspace().POST("/data-catalogues/:id/datasources", authz.Write("data-catalogues"), a.onVisibleObject("data-catalogues", &models.DataCatalogue{}, authz.Write("data-catalogues"), dataCatalogueNotFound), a.addDatasourceToDataCatalogue)
	v1.InWorkspace().DELETE("/data-catalogues/:id/datasources/:datasourceId", authz.Delete("data-catalogues"), a.onVisibleObject("data-catalogues", &models.DataCatalogue{}, authz.Delete("data-catalogues"), dataCatalogueNotFound), a.removeDatasourceFromDataCatalogue)
	v1.InWorkspace().GET("/data-catalogues/by-tag", authz.Read("data-catalogues"), a.getDataCataloguesByTag)
	v1.InWorkspace().GET("/data-catalogues/by-datasource", authz.Read("data-catalogues"), a.getDataCataloguesByDatasource)
	v1.InWorkspace().GET("/data-catalogues/:id/groups", authz.Read("data-catalogues"), a.onVisibleObject("data-catalogues", &models.DataCatalogue{}, authz.Read("data-catalogues"), dataCatalogueNotFound), a.getDataCatalogueGroups)

	// ToolCatalogue routes
	v1.InWorkspace().POST("/tool-catalogues", authz.Write("tool-catalogues"), a.createToolCatalogue)
	v1.InWorkspace().GET("/tool-catalogues/:id", authz.Read("tool-catalogues"), a.onVisibleObject("tool-catalogues", &models.ToolCatalogue{}, authz.Read("tool-catalogues"), toolCatalogueNotFound), a.getToolCatalogue)
	v1.InWorkspace().PATCH("/tool-catalogues/:id", authz.Write("tool-catalogues"), a.onVisibleObject("tool-catalogues", &models.ToolCatalogue{}, authz.Write("tool-catalogues"), toolCatalogueNotFound), a.updateToolCatalogue)
	v1.InWorkspace().DELETE("/tool-catalogues/:id", authz.Delete("tool-catalogues"), a.onVisibleObject("tool-catalogues", &models.ToolCatalogue{}, authz.Delete("tool-catalogues"), toolCatalogueNotFound), a.deleteToolCatalogue)
	v1.InWorkspace().GET("/tool-catalogues", authz.Read("tool-catalogues"), a.listToolCatalogues)
	v1.InWorkspace().GET("/tool-catalogues/search", authz.Read("tool-catalogues"), a.searchToolCatalogues)
	v1.InWorkspace().POST("/tool-catalogues/:id/tools", authz.Write("tool-catalogues"), a.onVisibleObject("tool-catalogues", &models.ToolCatalogue{}, authz.Write("tool-catalogues"), toolCatalogueNotFound), a.addToolToToolCatalogue)
	v1.InWorkspace().DELETE("/tool-catalogues/:id/tools/:toolId", authz.Delete("tool-catalogues"), a.onVisibleObject("tool-catalogues", &models.ToolCatalogue{}, authz.Delete("tool-catalogues"), toolCatalogueNotFound), a.removeToolFromToolCatalogue)
	v1.InWorkspace().GET("/tool-catalogues/:id/tools", authz.Read("tool-catalogues"), a.onVisibleObject("tool-catalogues", &models.ToolCatalogue{}, authz.Read("tool-catalogues"), toolCatalogueNotFound), a.getToolCatalogueTools)
	v1.InWorkspace().POST("/tool-catalogues/:id/tags", authz.Write("tool-catalogues"), a.onVisibleObject("tool-catalogues", &models.ToolCatalogue{}, authz.Write("tool-catalogues"), toolCatalogueNotFound), a.addTagToToolCatalogue)
	v1.InWorkspace().DELETE("/tool-catalogues/:id/tags/:tagId", authz.Delete("tool-catalogues"), a.onVisibleObject("tool-catalogues", &models.ToolCatalogue{}, authz.Delete("tool-catalogues"), toolCatalogueNotFound), a.removeTagFromToolCatalogue)
	v1.InWorkspace().GET("/tool-catalogues/:id/tags", authz.Read("tool-catalogues"), a.onVisibleObject("tool-catalogues", &models.ToolCatalogue{}, authz.Read("tool-catalogues"), toolCatalogueNotFound), a.getToolCatalogueTags)
	v1.InWorkspace().GET("/tool-catalogues/:id/groups", authz.Read("tool-catalogues"), a.onVisibleObject("tool-catalogues", &models.ToolCatalogue{}, authz.Read("tool-catalogues"), toolCatalogueNotFound), a.getToolCatalogueGroups)

	// Credential routes. API credentials belong to their App's Workspace
	// (ScopeWorkspaceParent): a credential whose App the caller cannot see
	// answers as a missing one. Creating a standalone credential (no App)
	// stays global-only.
	v1.POST("/credentials", authz.Write("credentials"), a.createCredential)
	v1.InWorkspace().GET("/credentials/:id", authz.Read("credentials"), a.onAppCredential(authz.Read("credentials"), a.appWorkspaceOfCredential, credentialNotFound), a.getCredential)
	v1.InWorkspace().GET("/credentials/key/:keyId", authz.Read("credentials"), a.getCredentialByKeyID)
	v1.InWorkspace().PATCH("/credentials/:id", authz.Write("credentials"), a.onAppCredential(authz.Write("credentials"), a.appWorkspaceOfCredential, credentialNotFound), a.updateCredential)
	v1.InWorkspace().DELETE("/credentials/:id", authz.Delete("credentials"), a.onAppCredential(authz.Delete("credentials"), a.appWorkspaceOfCredential, credentialNotFound), a.deleteCredential)
	v1.InWorkspace().POST("/credentials/:id/activate", authz.Write("credentials"), a.onAppCredential(authz.Write("credentials"), a.appWorkspaceOfCredential, credentialNotFound), a.activateCredential)
	v1.InWorkspace().POST("/credentials/:id/deactivate", authz.Write("credentials"), a.onAppCredential(authz.Write("credentials"), a.appWorkspaceOfCredential, credentialNotFound), a.deactivateCredential)
	v1.InWorkspace().GET("/credentials", authz.Read("credentials"), a.listCredentials)
	v1.InWorkspace().GET("/credentials/active", authz.Read("credentials"), a.listActiveCredentials)

	// App routes. Apps are hidden outside the caller's Workspaces
	// (workspace_full): an action on an App the caller cannot see answers as
	// a missing App (onObject with the handlers' own 404).
	v1.InWorkspace().POST("/apps", authz.Write("apps"), a.createApp)
	v1.InWorkspace().GET("/apps/:id", authz.Read("apps"), a.onObject(&models.App{}, authz.Read("apps"), appNotFound), a.getApp)
	v1.InWorkspace().PATCH("/apps/:id", authz.Write("apps"), a.updateApp)
	v1.InWorkspace().POST("/apps/:id/activate", authz.Publish("apps"), a.onObject(&models.App{}, authz.Publish("apps"), appNotFound), a.activateApp)
	// Agent Apps (kind agent): status and identity bindings. RBAC is the
	// App's: status changes need apps:publish, like activate.
	v1.InWorkspace().POST("/apps/:id/suspend", authz.Publish("apps"), a.onObject(&models.App{}, authz.Publish("apps"), appNotFound), a.setAgentStatus(models.AgentStatusSuspended))
	v1.InWorkspace().POST("/apps/:id/reactivate", authz.Publish("apps"), a.onObject(&models.App{}, authz.Publish("apps"), appNotFound), a.setAgentStatus(models.AgentStatusActive))
	v1.InWorkspace().POST("/apps/:id/revoke", authz.Publish("apps"), a.onObject(&models.App{}, authz.Publish("apps"), appNotFound), a.setAgentStatus(models.AgentStatusRevoked))
	v1.InWorkspace().GET("/apps/:id/bindings", authz.Read("apps"), a.onObject(&models.App{}, authz.Read("apps"), appNotFound), a.listAppBindings)
	v1.InWorkspace().GET("/apps/:id/effective-permissions", authz.Read("apps"), a.onObject(&models.App{}, authz.Read("apps"), appNotFound), a.getAppEffectivePermissions)
	v1.InWorkspace().POST("/apps/:id/bindings", authz.Write("apps"), a.onObject(&models.App{}, authz.Write("apps"), appNotFound), a.createAppBinding)
	v1.InWorkspace().DELETE("/apps/:id/bindings/:bindingId", authz.Write("apps"), a.onObject(&models.App{}, authz.Write("apps"), appNotFound), a.deleteAppBinding)
	v1.InWorkspace().POST("/apps/:id/deactivate", authz.Publish("apps"), a.onObject(&models.App{}, authz.Publish("apps"), appNotFound), a.deactivateApp)
	v1.InWorkspace().DELETE("/apps/:id", authz.Delete("apps"), a.onObject(&models.App{}, authz.Delete("apps"), appNotFound), a.deleteApp)
	v1.InWorkspace().GET("/users/:id/apps", authz.Read("apps"), a.getAppsByUserID)
	v1.InWorkspace().GET("/apps/by-name", authz.Read("apps"), a.getAppByName)
	registerExternalIDRoutes(v1.InWorkspace(), a.appExternalIDRoutes())
	v1.InWorkspace().POST("/apps/:id/activate-credential", authz.Write("apps"), a.onObject(&models.App{}, authz.Write("apps"), appNotFound), a.activateAppCredential)
	v1.InWorkspace().POST("/apps/:id/deactivate-credential", authz.Write("apps"), a.onObject(&models.App{}, authz.Write("apps"), appNotFound), a.deactivateAppCredential)
	v1.InWorkspace().POST("/apps/:id/reset-budget", authz.Write("apps"), a.onObject(&models.App{}, authz.Write("apps"), appNotFound), a.resetAppBudget)
	v1.InWorkspace().GET("/apps", authz.Read("apps"), a.listApps)
	v1.InWorkspace().GET("/apps/search", authz.Read("apps"), a.searchApps)
	v1.InWorkspace().GET("/apps/count", authz.Read("apps"), a.countApps)
	v1.InWorkspace().GET("/apps/:id/dependents", authz.Read("apps"), a.onObject(&models.App{}, authz.Read("apps"), appNotFound), a.getAppDependents)
	v1.InWorkspace().HandleFn("POST", "/apps/bulk", bulkActionPermission("apps"), a.bulkApps)
	v1.InWorkspace().GET("/users/:id/apps/count", authz.Read("apps"), a.countAppsByUserID)

	// App-Tool routes
	v1.InWorkspace().POST("/apps/:id/tools/:tool_id", authz.Write("apps"), a.onObject(&models.App{}, authz.Write("apps"), appNotFound), a.addToolToApp)
	v1.InWorkspace().DELETE("/apps/:id/tools/:tool_id", authz.Delete("apps"), a.onObject(&models.App{}, authz.Delete("apps"), appNotFound), a.removeToolFromApp)
	v1.InWorkspace().GET("/apps/:id/tools", authz.Read("apps"), a.onObject(&models.App{}, authz.Read("apps"), appNotFound), a.getAppTools)

	// Trusted prompt templates (features/TrustedPromptTemplates.md). Only a
	// full administrator approves: approving exempts the bytes from scoring.
	v1.InWorkspace().GET("/apps/:id/prompt-templates", authz.Read("apps"), a.onObject(&models.App{}, authz.Read("apps"), appNotFound), a.listAppPromptTemplates)
	v1.InWorkspace().POST("/apps/:id/prompt-templates", authz.Write("apps"), a.onObject(&models.App{}, authz.Write("apps"), appNotFound), a.createAppPromptTemplate)
	v1.InWorkspace().GET("/apps/:id/prompt-templates/:template_id", authz.Read("apps"), a.onObject(&models.App{}, authz.Read("apps"), appNotFound), a.getAppPromptTemplate)
	v1.InWorkspace().PATCH("/apps/:id/prompt-templates/:template_id", authz.Write("apps"), a.onObject(&models.App{}, authz.Write("apps"), appNotFound), a.updateAppPromptTemplate)
	v1.InWorkspace().DELETE("/apps/:id/prompt-templates/:template_id", authz.Delete("apps"), a.onObject(&models.App{}, authz.Delete("apps"), appNotFound), a.deleteAppPromptTemplate)
	v1.POST("/apps/:id/prompt-templates/:template_id/approve", authz.FullAdmin, a.approveAppPromptTemplate)
	v1.InWorkspace().POST("/apps/:id/prompt-templates/:template_id/retire", authz.Write("apps"), a.onObject(&models.App{}, authz.Write("apps"), appNotFound), a.retireAppPromptTemplate)
	v1.InWorkspace().GET("/apps/:id/guardrail-capability", authz.Read("apps"), a.onObject(&models.App{}, authz.Read("apps"), appNotFound), a.getAppGuardrailCapability)
	v1.PUT("/apps/:id/guardrail-capability", authz.FullAdmin, a.setAppGuardrailCapability)
	v1.InWorkspace().GET("/apps/:id/guardrail-exceptions", authz.Read("apps"), a.onObject(&models.App{}, authz.Read("apps"), appNotFound), a.listGuardrailExceptions)
	v1.InWorkspace().POST("/apps/:id/guardrail-exceptions", authz.Write("apps"), a.onObject(&models.App{}, authz.Write("apps"), appNotFound), a.createGuardrailException)
	v1.InWorkspace().GET("/apps/:id/guardrail-exceptions/:eid", authz.Read("apps"), a.onObject(&models.App{}, authz.Read("apps"), appNotFound), a.getGuardrailException)
	v1.InWorkspace().PATCH("/apps/:id/guardrail-exceptions/:eid", authz.Write("apps"), a.onObject(&models.App{}, authz.Write("apps"), appNotFound), a.updateGuardrailException)
	v1.InWorkspace().DELETE("/apps/:id/guardrail-exceptions/:eid", authz.Delete("apps"), a.onObject(&models.App{}, authz.Delete("apps"), appNotFound), a.deleteGuardrailException)
	v1.POST("/apps/:id/guardrail-exceptions/:eid/approve", authz.FullAdmin, a.approveGuardrailException)
	v1.InWorkspace().POST("/apps/:id/guardrail-exceptions/:eid/retire", authz.Write("apps"), a.onObject(&models.App{}, authz.Write("apps"), appNotFound), a.retireGuardrailException)

	// Plugin Resource Type routes
	v1.GET("/plugin-resource-types", authz.Read("plugins"), a.listPluginResourceTypes)
	v1.GET("/plugin-resource-types/:plugin_id/:slug/instances", authz.Read("plugins"), a.listPluginResourceInstances)
	v1.InWorkspace().GET("/apps/:id/plugin-resources", authz.Read("apps"), a.onObject(&models.App{}, authz.Read("apps"), appNotFound), a.getAppPluginResources)
	v1.GET("/groups/:id/plugin-resources", authz.Read("groups"), a.getGroupPluginResources)
	v1.PUT("/groups/:id/plugin-resources", authz.Write("groups"), a.setGroupPluginResources)

	// LLMSettings routes
	v1.POST("/llm-settings", authz.Write("llm-settings"), a.createLLMSettings)
	v1.GET("/llm-settings/:id", authz.Read("llm-settings"), a.getLLMSettings)
	v1.PATCH("/llm-settings/:id", authz.Write("llm-settings"), a.updateLLMSettings)
	v1.DELETE("/llm-settings/:id", authz.Delete("llm-settings"), a.deleteLLMSettings)
	v1.GET("/llm-settings", authz.Read("llm-settings"), a.listLLMSettings)
	v1.GET("/llm-settings/search", authz.Read("llm-settings"), a.searchLLMSettings)

	// Chat routes
	v1.POST("/chats", authz.Write("chats"), a.createChat)
	v1.GET("/chats/:id", authz.Read("chats"), a.getChat)
	v1.PATCH("/chats/:id", authz.Write("chats"), a.updateChat)
	v1.DELETE("/chats/:id", authz.Delete("chats"), a.deleteChat)
	v1.GET("/chats", authz.Read("chats"), a.listChats)
	v1.GET("/chats/by-group", authz.Read("chats"), a.getChatsByGroupID)
	v1.POST("/chats/:id/extra-context/:filestore_id", authz.Write("chats"), a.addExtraContextToChat)
	v1.DELETE("/chats/:id/extra-context/:filestore_id", authz.Delete("chats"), a.removeExtraContextFromChat)
	v1.GET("/chats/:id/extra-context", authz.Read("chats"), a.getChatExtraContext)
	v1.PUT("/chats/:id/extra-context", authz.Write("chats"), a.setChatExtraContext)

	// Prompt Template route
	v1.PATCH("/chats/:id/prompt-templates", authz.Write("chats"), a.updateChatPromptTemplates)

	// Agent routes
	// Agents are Workspace-checked (B4d): the handlers apply the object
	// checks on the admin API path.
	v1.InWorkspace().GET("/agents/:id/stream", authz.Execute("agents"), a.HandleAgentSSE)             // Establish SSE connection for agent
	v1.InWorkspace().POST("/agents/:id/message", authz.Execute("agents"), a.HandleAgentMessage)       // Send message to agent session
	v1.InWorkspace().GET("/agents", authz.Read("agents"), a.HandleListAgents)                         // List agent configs
	v1.InWorkspace().GET("/agents/:id", authz.Read("agents"), a.HandleGetAgent)                       // Get agent config
	v1.InWorkspace().POST("/agents", authz.Write("agents"), a.HandleCreateAgent)                      // Create agent config (admin only)
	v1.InWorkspace().PUT("/agents/:id", authz.Write("agents"), a.HandleUpdateAgent)                   // Update agent config (admin only)
	v1.InWorkspace().DELETE("/agents/:id", authz.Delete("agents"), a.HandleDeleteAgent)               // Delete agent config (admin only)
	v1.InWorkspace().POST("/agents/:id/activate", authz.Publish("agents"), a.HandleActivateAgent)     // Activate agent (publish)
	v1.InWorkspace().POST("/agents/:id/deactivate", authz.Publish("agents"), a.HandleDeactivateAgent) // Deactivate agent (publish)

	// Tool routes
	v1.InWorkspace().POST("/tools", authz.Write("tools"), a.createTool)
	v1.InWorkspace().GET("/tools/:id", authz.Read("tools"), a.getTool)
	v1.InWorkspace().PATCH("/tools/:id", authz.Write("tools"), a.updateTool)
	v1.InWorkspace().POST("/tools/:id/activate", authz.Publish("tools"), a.onObject(&models.Tool{}, authz.Publish("tools")), a.activateTool)
	v1.InWorkspace().POST("/tools/:id/deactivate", authz.Publish("tools"), a.onObject(&models.Tool{}, authz.Publish("tools")), a.deactivateTool)
	v1.InWorkspace().DELETE("/tools/:id", authz.Delete("tools"), a.onObject(&models.Tool{}, authz.Delete("tools")), a.deleteTool)
	v1.InWorkspace().GET("/tools", authz.Read("tools"), a.getAllTools)
	v1.InWorkspace().GET("/tools/by-type", authz.Read("tools"), a.getToolsByType)
	v1.InWorkspace().GET("/tools/search", authz.Read("tools"), a.searchTools)
	v1.InWorkspace().POST("/tools/:id/operations", authz.Write("tools"), a.onObject(&models.Tool{}, authz.Write("tools")), a.addOperationToTool)
	v1.InWorkspace().DELETE("/tools/:id/operations", authz.Delete("tools"), a.onObject(&models.Tool{}, authz.Delete("tools")), a.removeOperationFromTool)
	v1.InWorkspace().GET("/tools/:id/operations", authz.Read("tools"), a.getToolOperations)

	v1.InWorkspace().GET("/tools/:id/spec-operations", authz.Read("tools"), a.listToolSpecOperations)
	v1.InWorkspace().POST("/tools/:id/call-operation", authz.Execute("tools"), a.onObject(&models.Tool{}, authz.Execute("tools")), a.callToolOperation)

	v1.InWorkspace().POST("/tools/:id/dependencies/:dependency_id", authz.Write("tools"), a.onObject(&models.Tool{}, authz.Write("tools")), a.addDependencyToTool)
	v1.InWorkspace().DELETE("/tools/:id/dependencies/:dependency_id", authz.Delete("tools"), a.onObject(&models.Tool{}, authz.Delete("tools")), a.removeDependencyFromTool)
	v1.InWorkspace().GET("/tools/:id/dependencies", authz.Read("tools"), a.getToolDependencies)
	v1.InWorkspace().PUT("/tools/:id/dependencies", authz.Write("tools"), a.onObject(&models.Tool{}, authz.Write("tools")), a.setToolDependencies)

	v1.InWorkspace().POST("/tools/:id/filestores/:filestore_id", authz.Write("tools"), a.onObject(&models.Tool{}, authz.Write("tools")), a.addFileStoreToTool)
	v1.InWorkspace().DELETE("/tools/:id/filestores/:filestore_id", authz.Delete("tools"), a.onObject(&models.Tool{}, authz.Delete("tools")), a.removeFileStoreFromTool)
	v1.InWorkspace().GET("/tools/:id/filestores", authz.Read("tools"), a.getToolFileStores)
	v1.InWorkspace().PUT("/tools/:id/filestores", authz.Write("tools"), a.onObject(&models.Tool{}, authz.Write("tools")), a.setToolFileStores)

	v1.InWorkspace().POST("/tools/:id/filters/:filter_id", authz.Write("tools"), a.onObject(&models.Tool{}, authz.Write("tools")), a.addFilterToTool)
	v1.InWorkspace().DELETE("/tools/:id/filters/:filter_id", authz.Delete("tools"), a.onObject(&models.Tool{}, authz.Delete("tools")), a.removeFilterFromTool)
	v1.InWorkspace().GET("/tools/:id/filters", authz.Read("tools"), a.getToolFilters)
	v1.InWorkspace().PUT("/tools/:id/filters", authz.Write("tools"), a.onObject(&models.Tool{}, authz.Write("tools")), a.setToolFilters)
	v1.InWorkspace().GET("/tools/:id/dependents", authz.Read("tools"), a.getToolDependents)
	v1.InWorkspace().HandleFn("POST", "/tools/bulk", bulkActionPermission("tools"), a.bulkTools)
	// PUT, GET and DELETE /tools/by-external-id/{external_id} (TAS-49).
	registerExternalIDRoutes(v1.InWorkspace(), a.toolExternalIDRoutes())

	// Tools import from a Tyk Dashboard connection (Enterprise; CE answers 403)
	v1.GET("/tools/import/tyk/connections", authz.Write("tools"), a.listToolImportConnections)
	v1.GET("/tools/import/tyk/connections/:id/apis", authz.Write("tools"), a.listToolImportAPIs)
	v1.GET("/tools/import/tyk/connections/:id/apis/:api_id", authz.Write("tools"), a.getToolImportAPIDocument)

	// Model Price routes
	v1.POST("/model-prices", authz.Write("model-prices"), a.createModelPrice)
	v1.GET("/model-prices/:id", authz.Read("model-prices"), a.getModelPrice)
	v1.PATCH("/model-prices/:id", authz.Write("model-prices"), a.updateModelPrice)
	v1.PATCH("/model-prices/:id/recalculate", authz.Write("model-prices"), a.updateModelPriceAndRecalculate)
	v1.POST("/model-prices/:id/backfill", authz.Write("model-prices"), a.backfillModelPriceHistory)
	v1.DELETE("/model-prices/:id", authz.Delete("model-prices"), a.deleteModelPrice)
	v1.GET("/model-prices", authz.Read("model-prices"), a.getAllModelPrices)
	v1.GET("/model-prices/by-vendor", authz.Read("model-prices"), a.getModelPricesByVendor)
	v1.GET("/model-prices/by-name", authz.Write("model-prices"), a.getOrCreateModelPriceByName)
	registerExternalIDRoutes(v1, a.modelPriceExternalIDRoutes())

	// Vendor routes
	// Static catalogues of what this build supports: no object is touched,
	// so the permission held in any Workspace is enough.
	v1.InWorkspace().GET("/vendors/llm-drivers", authz.Read("llms"), a.getAvailableLLMDrivers)
	v1.InWorkspace().GET("/vendors/embedders", authz.Read("datasources"), a.getAvailableEmbedders)
	v1.InWorkspace().GET("/vendors/vector-stores", authz.Read("datasources"), a.getAvailableVectorStores)

	// Filter routes
	v1.InWorkspace().POST("/filters", authz.Write("filters"), a.createFilter)
	v1.InWorkspace().GET("/filters/:id", authz.Read("filters"), a.getFilter)
	v1.InWorkspace().PATCH("/filters/:id", authz.Write("filters"), a.updateFilter)
	v1.InWorkspace().DELETE("/filters/:id", authz.Delete("filters"), a.onObject(&models.Filter{}, authz.Delete("filters")), a.deleteFilter)
	v1.InWorkspace().GET("/filters", authz.Read("filters"), a.listFilters)
	v1.InWorkspace().POST("/filters/test", authz.Execute("filters"), a.testFilter)
	v1.InWorkspace().GET("/filters/guardrail-providers", authz.Read("filters"), a.listGuardrailProviders)
	v1.InWorkspace().GET("/filters/:id/dependents", authz.Read("filters"), a.getFilterDependents)
	v1.InWorkspace().GET("/filters/:id/exceptions", authz.Read("filters"), a.listFilterGuardrailExceptions)
	v1.InWorkspace().HandleFn("POST", "/filters/bulk", bulkActionPermission("filters"), a.bulkFilters)
	// PUT, GET and DELETE /filters/by-external-id/{external_id} (TAS-49).
	registerExternalIDRoutes(v1.InWorkspace(), a.filterExternalIDRoutes())

	// Plugin routes
	v1.POST("/plugins", authz.Write("plugins"), a.createPlugin)
	// The plugin detail (configuration view) and the config-only PATCH are
	// open to the platform-level plugins permission or the per-plugin one;
	// updatePlugin restricts per-plugin holders to config, name, description.
	v1.HandleAnyFn("GET", "/plugins/:id", a.pluginOrPlatformPermission(authz.ActionRead), a.getPlugin)
	v1.HandleAnyFn("PATCH", "/plugins/:id", a.pluginOrPlatformPermission(authz.ActionWrite), a.updatePlugin)
	v1.POST("/plugins/:id/enable", authz.Publish("plugins"), a.enablePlugin)
	v1.POST("/plugins/:id/disable", authz.Publish("plugins"), a.disablePlugin)
	v1.DELETE("/plugins/:id", authz.Delete("plugins"), a.deletePlugin)
	v1.DELETE("/plugins/:id/data", authz.Delete("plugins"), a.clearPluginData)
	v1.GET("/plugins", authz.Read("plugins"), a.listPlugins)
	v1.GET("/plugin-policy", authz.Read("plugins"), a.getPluginPolicy)
	v1.POST("/plugins/:id/test", authz.Execute("plugins"), a.testPlugin)

	// OCI Plugin routes
	v1.POST("/plugins/oci", authz.Write("plugins"), a.createOCIPlugin)
	v1.GET("/plugins/oci/cached", authz.Read("plugins"), a.listCachedOCIPlugins)
	v1.POST("/plugins/:id/refresh", authz.Write("plugins"), a.refreshOCIPlugin)
	v1.GET("/plugins/type/:type", authz.Read("plugins"), a.getPluginsByType)
	v1.GET("/plugins/ai-studio/manifests", authz.Read("plugins"), a.getAIStudioPluginsWithManifests)

	// Plugin UI Management routes
	v1.GET("/plugins/ui-registry", authz.AnyAdmin, a.getUIRegistry)
	v1.GET("/plugins/sidebar-menu", authz.AnyAdmin, a.getSidebarMenuItems)
	v1.POST("/plugins/:id/ui/load", authz.Write("plugins"), a.loadPluginUI)
	v1.POST("/plugins/:id/ui/unload", authz.Write("plugins"), a.unloadPluginUI)
	v1.POST("/plugins/:id/manifest/parse", authz.Write("plugins"), a.parsePluginManifest)

	// Plugin RPC routes
	// Admin RPC needs the per-plugin write permission (plugins:execute
	// implies it); Part 3 lets manifests declare read-only methods.
	v1.HandleFn("POST", "/plugins/:id/rpc/:method", a.pluginRPCPermission, a.callPluginRPC)
	v1.POST("/plugins/:id/reload", authz.Execute("plugins"), a.reloadPlugin)

	// Plugin runtime status routes (for debugging)
	v1.HandleAnyFn("GET", "/plugins/:id/status", a.pluginOrPlatformPermission(authz.ActionRead), a.getPluginStatus)
	v1.GET("/plugins/loaded", authz.Read("plugins"), a.getLoadedPlugins)

	// Plugin configuration schema routes
	v1.HandleAnyFn("GET", "/plugins/:id/config-schema", a.pluginOrPlatformPermission(authz.ActionRead), a.getPluginConfigSchema)
	v1.POST("/plugins/:id/config-schema/refresh", authz.Write("plugins"), a.refreshPluginConfigSchema)

	// Plugin workflow routes (for step-by-step creation and approval)
	v1.POST("/plugins/:id/validate-and-load", authz.Write("plugins"), a.validateAndLoadPlugin)
	v1.POST("/plugins/:id/approve-scopes", authz.Write("plugins"), a.approvePluginScopes)
	v1.GET("/plugins/:id/workflow-status", authz.Read("plugins"), a.getPluginWorkflowStatus)

	// Marketplace upgrades of an installed plugin. The preview is a write too:
	// it pulls and starts the target artifact.
	v1.POST("/plugins/:id/upgrade/preview", authz.Write("plugins"), a.previewPluginUpgrade)
	v1.POST("/plugins/:id/upgrade", authz.Write("plugins"), a.upgradePlugin)

	// Plugin cleanup routes
	v1.POST("/plugins/cleanup-orphaned-registry", authz.Write("plugins"), a.cleanupOrphanedUIRegistry)

	// Plugin schedule routes
	v1.POST("/plugins/:id/schedules", authz.Write("plugins"), a.CreatePluginSchedule)
	v1.GET("/plugins/:id/schedules", authz.Read("plugins"), a.GetPluginSchedules)
	v1.GET("/plugins/:id/schedules/:schedule_id", authz.Read("plugins"), a.GetPluginScheduleDetail)
	v1.GET("/plugins/:id/schedules/:schedule_id/executions", authz.Read("plugins"), a.GetPluginScheduleExecutions)
	v1.PUT("/plugins/:id/schedules/:schedule_id", authz.Write("plugins"), a.UpdatePluginSchedule)
	v1.DELETE("/plugins/:id/schedules/:schedule_id", authz.Delete("plugins"), a.DeletePluginSchedule)

	// Plugin asset serving (outside of v1 group for simpler URLs)
	v1.GET("/plugins/assets/:id/*filepath", authz.AnyAdmin, a.servePluginAsset)

	// LLM-Plugin association routes (extend existing LLM routes)
	v1.InWorkspace().GET("/llms/:id/plugins", authz.Read("llms"), a.getLLMPlugins)
	v1.InWorkspace().PUT("/llms/:id/plugins", authz.Write("llms"), a.updateLLMPlugins)

	// Auth plugins on the other gateway endpoints (models.EndpointType*)
	v1.InWorkspace().GET("/datasources/:id/auth-plugins", authz.Read("datasources"), a.getEndpointAuthPlugins(models.EndpointTypeDatasource))
	v1.InWorkspace().PUT("/datasources/:id/auth-plugins", authz.Write("datasources"), a.onObject(&models.Datasource{}, authz.Write("datasources")), a.updateEndpointAuthPlugins(models.EndpointTypeDatasource))
	v1.InWorkspace().GET("/tools/:id/auth-plugins", authz.Read("tools"), a.getEndpointAuthPlugins(models.EndpointTypeTool))
	v1.InWorkspace().PUT("/tools/:id/auth-plugins", authz.Write("tools"), a.onObject(&models.Tool{}, authz.Write("tools")), a.updateEndpointAuthPlugins(models.EndpointTypeTool))
	v1.InWorkspace().GET("/model-routers/:id/auth-plugins", authz.Read("model-routers"), a.onVisibleObject("model-routers", &models.ModelRouter{}, authz.Read("model-routers"), modelRouterNotFound), a.getEndpointAuthPlugins(models.EndpointTypeModelRouter))
	v1.InWorkspace().PUT("/model-routers/:id/auth-plugins", authz.Write("model-routers"), a.onVisibleObject("model-routers", &models.ModelRouter{}, authz.Write("model-routers"), modelRouterNotFound), a.updateEndpointAuthPlugins(models.EndpointTypeModelRouter))
	v1.InWorkspace().GET("/semantic-routers/:id/auth-plugins", authz.Read("semantic-routers"), a.onVisibleObject("semantic-routers", &models.SemanticRouter{}, authz.Read("semantic-routers"), semanticRouterNotFound), a.getEndpointAuthPlugins(models.EndpointTypeSemanticRouter))
	v1.InWorkspace().PUT("/semantic-routers/:id/auth-plugins", authz.Write("semantic-routers"), a.onVisibleObject("semantic-routers", &models.SemanticRouter{}, authz.Write("semantic-routers"), semanticRouterNotFound), a.updateEndpointAuthPlugins(models.EndpointTypeSemanticRouter))
	v1.GET("/plugins/:id/auth-plugins", authz.Read("plugins"), a.getEndpointAuthPlugins(models.EndpointTypePlugin))
	v1.PUT("/plugins/:id/auth-plugins", authz.Write("plugins"), a.updateEndpointAuthPlugins(models.EndpointTypePlugin))

	// Built-in rate limiting (TAS-50): an LLM's rules, and the per-namespace
	// counter storage settings (full administrators).
	v1.InWorkspace().GET("/llms/:id/rate-limit-rules", authz.Read("llms"), a.onObject(&models.LLM{}, authz.Read("llms")), a.getLLMRateLimitRules)
	v1.InWorkspace().PUT("/llms/:id/rate-limit-rules", authz.Write("llms"), a.onObject(&models.LLM{}, authz.Write("llms")), a.replaceLLMRateLimitRules)
	v1.GET("/rate-limit-settings", authz.FullAdmin, a.listRateLimitSettings)
	v1.PUT("/rate-limit-settings/:namespace", authz.FullAdmin, a.upsertRateLimitSettings)
	v1.DELETE("/rate-limit-settings/:namespace", authz.FullAdmin, a.deleteRateLimitSettings)

	// Usage and cost that vendors of coding agents report (Enterprise; CE
	// answers 402).
	v1.GET("/vendor-connectors", authz.Read("vendor-usage"), a.listVendorConnectors)
	v1.POST("/vendor-connectors", authz.Write("vendor-usage"), a.createVendorConnector)
	v1.PATCH("/vendor-connectors/:id", authz.Write("vendor-usage"), a.updateVendorConnector)
	v1.DELETE("/vendor-connectors/:id", authz.Delete("vendor-usage"), a.deleteVendorConnector)
	v1.POST("/vendor-connectors/:id/pause", authz.Write("vendor-usage"), a.pauseVendorConnector)
	v1.POST("/vendor-connectors/:id/resume", authz.Write("vendor-usage"), a.resumeVendorConnector)
	v1.POST("/vendor-connectors/:id/test", authz.Execute("vendor-usage"), a.testVendorConnector)
	v1.POST("/vendor-connectors/:id/run", authz.Execute("vendor-usage"), a.runVendorConnector)
	v1.GET("/vendor-seat-prices", authz.Read("vendor-usage"), a.listVendorSeatPrices)
	v1.PUT("/vendor-seat-prices", authz.Write("vendor-usage"), a.setVendorSeatPrice)
	v1.DELETE("/vendor-seat-prices/:id", authz.Delete("vendor-usage"), a.deleteVendorSeatPrice)
	v1.GET("/vendor-identities/:vendor", authz.Read("vendor-usage"), a.listVendorIdentities)
	v1.POST("/vendor-identities/:vendor/import", authz.Write("vendor-usage"), a.importVendorIdentities)
	v1.PUT("/vendor-identities/:vendor/:id", authz.Write("vendor-usage"), a.setVendorIdentity)
	v1.DELETE("/vendor-identities/:vendor/:id", authz.Write("vendor-usage"), a.deleteVendorIdentity)
	v1.GET("/bypass-findings", authz.Read("vendor-usage"), requireBypassFindings, a.listBypassFindings)
	v1.GET("/bypass-findings/unverifiable-calls", authz.Read("vendor-usage"), requireBypassFindings, a.listUnverifiableCalls)
	v1.PUT("/bypass-findings/:id/status", authz.Write("vendor-usage"), requireBypassFindings, a.setBypassFindingStatus)

	// Retention (TAS-108). The runs' error texts hold SQL for a repair.
	v1.GET("/retention-settings", authz.FullAdmin, a.getRetentionSettings)
	v1.PUT("/retention-settings/:dataset", authz.FullAdmin, a.updateRetentionSetting)
	v1.GET("/retention-settings/preview", authz.FullAdmin, a.previewRetention)
	v1.GET("/retention-runs", authz.FullAdmin, a.listRetentionRuns)
	v1.GET("/retention-removed", authz.AnyAdmin, a.getRetentionRemoved)

	// Context ledger (Enterprise; CE answers 402).
	v1.GET("/ledger-settings", authz.FullAdmin, a.getLedgerSettings)
	v1.PUT("/ledger-settings", authz.FullAdmin, a.updateLedgerSettings)
	v1.GET("/ledger-classifier", authz.FullAdmin, a.getLedgerClassifier)
	v1.GET("/taxonomies", authz.FullAdmin, a.listTaxonomies)
	v1.POST("/taxonomies", authz.FullAdmin, a.forkTaxonomy)
	v1.PUT("/taxonomies/:id", authz.FullAdmin, a.updateTaxonomy)
	v1.GET("/taxonomies/:id/versions/:version", authz.FullAdmin, a.getTaxonomyVersion)
	v1.POST("/taxonomies/:id/draft", authz.FullAdmin, a.startTaxonomyDraft)
	v1.PUT("/taxonomies/:id/draft", authz.FullAdmin, a.saveTaxonomyDraft)
	v1.DELETE("/taxonomies/:id/draft", authz.FullAdmin, a.discardTaxonomyDraft)
	v1.POST("/taxonomies/:id/publish", authz.FullAdmin, a.publishTaxonomyDraft)

	// Spend anomaly detection settings and mutes (TAS-64): 404 while
	// SPEND_ANOMALIES_ENABLED is off.
	spend := v1.Group("", a.requireSpendAnomaliesEnabled())
	spend.GET("/spend-anomaly-settings", authz.Read("spend-anomalies"), a.getSpendAnomalySettings)
	spend.PUT("/spend-anomaly-settings", authz.Write("spend-anomalies"), a.updateSpendAnomalySettings)
	registerExternalIDRoutes(spend, a.spendAnomalySettingsExternalIDRoutes())
	spend.GET("/spend-anomaly-mutes", authz.Read("spend-anomalies"), a.listSpendAnomalyMutes)
	spend.POST("/spend-anomaly-mutes", authz.Write("spend-anomalies"), a.createSpendAnomalyMute)
	spend.GET("/spend-anomaly-mutes/:id", authz.Read("spend-anomalies"), a.getSpendAnomalyMute)
	spend.PATCH("/spend-anomaly-mutes/:id", authz.Write("spend-anomalies"), a.updateSpendAnomalyMute)
	spend.DELETE("/spend-anomaly-mutes/:id", authz.Write("spend-anomalies"), a.cancelSpendAnomalyMute)
	registerExternalIDRoutes(spend, a.spendAnomalyMuteExternalIDRoutes())
	// Anomalies (TAS-66): App and LLM anomalies are further hidden (404)
	// where their object is not visible, Team and org ones without a global
	// read of Apps (spend_anomaly_handlers.go).
	spend.GET("/spend-anomalies", authz.Read("spend-anomalies"), a.listSpendAnomalies)
	spend.GET("/spend-anomalies/:id", authz.Read("spend-anomalies"), a.getSpendAnomaly)
	spend.PATCH("/spend-anomalies/:id", authz.Write("spend-anomalies"), a.actOnSpendAnomaly)

	// Native token authentication (TAS-51, Enterprise; 402 otherwise):
	// issuers, settings and template mappings for full administrators (issuer
	// names for the picker to whoever can write some endpoint); an
	// endpoint's attachment under the endpoint's permissions; an App's
	// client binding under the apps permissions.
	// Sign-in clients of coding agents (znqr.32, Enterprise; 402
	// otherwise): full administrators.
	sic := a.requireSignInClients
	v1.GET("/sign-in-clients", authz.FullAdmin, sic, a.listSignInClients)
	v1.GET("/sign-in-clients/:agentType", authz.FullAdmin, sic, a.getSignInClient)
	v1.PUT("/sign-in-clients/:agentType", authz.FullAdmin, sic, a.updateSignInClient)
	v1.PUT("/sign-in-clients/:agentType/policies", policyAssignPermission, sic, a.assignSignInPolicy)
	v1.DELETE("/sign-in-clients/:agentType/policies", policyAssignPermission, sic, a.removeSignInPolicy)

	// The keys that sign the tool rules (TAS-109, Enterprise). A new one first
	// has to reach the clients, so activating it is a step of its own.
	v1.GET("/policy-signing-keys", authz.FullAdmin, sic, a.listPolicySigningKeys)
	v1.POST("/policy-signing-keys", authz.FullAdmin, sic, a.createPolicySigningKey)
	v1.POST("/policy-signing-keys/:id/activate", authz.FullAdmin, sic, a.activatePolicySigningKey)
	v1.GET("/tool-decisions", authz.Read("tool-decisions"), sic, a.listToolDecisions)
	v1.GET("/tool-decision-settings", authz.Read("tool-decisions"), sic, a.getToolDecisionSettings)
	v1.PUT("/tool-decision-settings", authz.FullAdmin, sic, a.updateToolDecisionSettings)

	// The integrity of coding agents' tools and instruction files (TAS-111,
	// Enterprise). Approving a version, or not watching a tool, stops alerts.
	v1.GET("/integrity-alerts", authz.Read("agent-integrity"), requireIntegrity, a.listIntegrityAlerts)
	v1.GET("/integrity-alerts/:id", authz.Read("agent-integrity"), requireIntegrity, a.getIntegrityAlert)
	v1.GET("/integrity-alerts/:id/sessions", authz.Read("agent-integrity"), requireIntegrity, a.listIntegrityAlertSessions)
	v1.GET("/integrity-alerts/:id/content", authz.Read("agent-integrity"), requireIntegrity, a.getIntegrityAlertContent)
	v1.POST("/integrity-alerts/:id/approve", authz.Write("agent-integrity"), requireIntegrity, a.approveIntegrityAlert)
	v1.GET("/tool-definitions", authz.Read("agent-integrity"), requireIntegrity, a.listToolDefinitions)
	v1.POST("/tool-definitions/:id/approve", authz.Write("agent-integrity"), requireIntegrity, a.approveToolDefinition)
	v1.PUT("/tool-definitions/:id/watch", authz.Write("agent-integrity"), requireIntegrity, a.setToolWatch)
	v1.GET("/instruction-files", authz.Read("agent-integrity"), requireIntegrity, a.listInstructionFiles)
	v1.POST("/instruction-files/:id/approve", authz.Write("agent-integrity"), requireIntegrity, a.approveInstructionFile)
	v1.GET("/integrity-limits", authz.Read("agent-integrity"), requireIntegrity, a.listIntegrityLimits)
	v1.POST("/integrity-limits/close", authz.Write("agent-integrity"), requireIntegrity, a.closeIntegrityLimit)
	v1.GET("/integrity-settings", authz.Read("agent-integrity"), requireIntegrity, a.getIntegritySettings)
	v1.PUT("/integrity-settings", authz.FullAdmin, requireIntegrity, a.updateIntegritySettings)

	// Policy packs of coding agents (TAS-100). Publishing and rolling back
	// change what runs on developers' machines, so they need publish.
	v1.GET("/policy-packs", authz.Read("policy-packs"), a.listPolicyPacks)
	v1.POST("/policy-packs", authz.Write("policy-packs"), a.createPolicyPack)
	v1.POST("/policy-packs/validate", authz.Read("policy-packs"), a.validatePolicy)
	v1.GET("/policy-packs/:id", authz.Read("policy-packs"), a.getPolicyPack)
	v1.PUT("/policy-packs/:id", authz.Write("policy-packs"), a.updatePolicyPack)
	v1.DELETE("/policy-packs/:id", authz.Delete("policy-packs"), a.deletePolicyPack)
	v1.POST("/policy-packs/:id/preview", authz.Read("policy-packs"), a.previewPolicyPack)
	v1.GET("/policy-packs/:id/versions", authz.Read("policy-packs"), a.listPolicyPackVersions)
	v1.GET("/policy-packs/:id/versions/:version", authz.Read("policy-packs"), a.getPolicyPackVersion)
	v1.POST("/policy-packs/:id/versions", authz.Publish("policy-packs"), a.publishPolicyPackVersion)
	v1.POST("/policy-packs/:id/rollback", authz.Publish("policy-packs"), a.rollbackPolicyPack)
	v1.GET("/policy-packs/:id/rollouts", authz.Read("policy-packs"), a.listPolicyRollouts)
	v1.POST("/policy-packs/:id/rollouts", authz.Publish("policy-packs"), a.startPolicyRollout)
	v1.POST("/policy-packs/:id/rollouts/:rollout/complete", authz.Publish("policy-packs"), a.completePolicyRollout)
	v1.POST("/policy-packs/:id/rollouts/:rollout/cancel", authz.Publish("policy-packs"), a.cancelPolicyRollout)
	// A pack puts the policy in force on the machines that get it.
	v1.POST("/policy-packs/:id/versions/:version/mdm-pack", authz.Publish("policy-packs"), a.downloadPolicyMDMPack)
	v1.GET("/policy-assignments", authz.Read("policy-packs"), a.listPolicyAssignments)
	v1.GET("/policy-team-assignments", authz.Read("policy-packs"), a.listTeamPolicyAssignments)
	// It names users, so its handler needs users read too.
	v1.GET("/policy-clients", authz.Read("policy-packs"), sic, a.listPolicyClients)
	v1.GET("/agent-types", authz.Read("agent-types"), a.listAgentTypes)
	v1.POST("/agent-types", authz.Write("agent-types"), a.createAgentType)
	v1.GET("/agent-types/:id", authz.Read("agent-types"), a.getAgentType)
	v1.PUT("/agent-types/:id", authz.Write("agent-types"), a.updateAgentType)
	v1.DELETE("/agent-types/:id", authz.Delete("agent-types"), a.deleteAgentType)
	v1.PUT("/policy-assignments", policyAssignPermission, a.assignPolicyPack)
	v1.DELETE("/policy-assignments/:id", policyAssignPermission, a.removePolicyAssignment)
	v1.PUT("/policy-team-assignments", policyAssignPermission, a.assignTeamPolicyPack)
	v1.DELETE("/policy-team-assignments/:id", policyAssignPermission, a.removeTeamPolicyAssignment)

	ta := a.requireTokenAuth
	v1.GET("/token-auth/issuer-options", authz.AnyAdmin, ta, a.listTokenIssuerOptions)
	v1.GET("/token-auth/issuers", authz.FullAdmin, ta, a.listTokenIssuers)
	v1.POST("/token-auth/issuers", authz.FullAdmin, ta, a.createTokenIssuer)
	v1.GET("/token-auth/issuers/:id", authz.FullAdmin, ta, a.getTokenIssuer)
	v1.PUT("/token-auth/issuers/:id", authz.FullAdmin, ta, a.updateTokenIssuer)
	v1.DELETE("/token-auth/issuers/:id", authz.FullAdmin, ta, a.deleteTokenIssuer)
	v1.POST("/token-auth/issuers/:id/test", authz.FullAdmin, ta, a.testTokenIssuer)
	v1.GET("/token-auth/trust-domains", authz.FullAdmin, ta, a.requireTrustDomains, a.listSPIFFETrustDomains)
	v1.POST("/token-auth/trust-domains", authz.FullAdmin, ta, a.requireTrustDomains, a.createSPIFFETrustDomain)
	v1.GET("/token-auth/trust-domains/:id", authz.FullAdmin, ta, a.requireTrustDomains, a.getSPIFFETrustDomain)
	v1.PUT("/token-auth/trust-domains/:id", authz.FullAdmin, ta, a.requireTrustDomains, a.updateSPIFFETrustDomain)
	v1.DELETE("/token-auth/trust-domains/:id", authz.FullAdmin, ta, a.requireTrustDomains, a.deleteSPIFFETrustDomain)
	v1.GET("/token-auth/settings", authz.FullAdmin, ta, a.getTokenAuthSettings)
	v1.PUT("/token-auth/settings", authz.FullAdmin, ta, a.saveTokenAuthSettings)
	v1.GET("/token-auth/template-mappings", authz.FullAdmin, ta, a.listTokenAuthMappings)
	v1.POST("/token-auth/template-mappings", authz.FullAdmin, ta, a.createTokenAuthMapping)
	v1.PUT("/token-auth/template-mappings/:id", authz.FullAdmin, ta, a.updateTokenAuthMapping)
	v1.DELETE("/token-auth/template-mappings/:id", authz.FullAdmin, ta, a.deleteTokenAuthMapping)
	v1.GET("/users/:id/external-identities", authz.FullAdmin, ta, a.listUserExternalIdentities)
	v1.POST("/users/:id/external-identities", authz.FullAdmin, ta, a.linkUserExternalIdentity)
	v1.DELETE("/users/:id/external-identities/:identityId", authz.FullAdmin, ta, a.unlinkUserExternalIdentity)
	v1.InWorkspace().GET("/llms/:id/token-auth", authz.Read("llms"), ta, a.onObject(&models.LLM{}, authz.Read("llms")), a.getEndpointTokenAuth(models.EndpointTypeLLM))
	v1.InWorkspace().PUT("/llms/:id/token-auth", authz.Write("llms"), ta, a.onObject(&models.LLM{}, authz.Write("llms")), a.updateEndpointTokenAuth(models.EndpointTypeLLM))
	v1.InWorkspace().GET("/datasources/:id/token-auth", authz.Read("datasources"), ta, a.onObject(&models.Datasource{}, authz.Read("datasources")), a.getEndpointTokenAuth(models.EndpointTypeDatasource))
	v1.InWorkspace().PUT("/datasources/:id/token-auth", authz.Write("datasources"), ta, a.onObject(&models.Datasource{}, authz.Write("datasources")), a.updateEndpointTokenAuth(models.EndpointTypeDatasource))
	v1.InWorkspace().GET("/tools/:id/token-auth", authz.Read("tools"), ta, a.onObject(&models.Tool{}, authz.Read("tools")), a.getEndpointTokenAuth(models.EndpointTypeTool))
	v1.InWorkspace().PUT("/tools/:id/token-auth", authz.Write("tools"), ta, a.onObject(&models.Tool{}, authz.Write("tools")), a.updateEndpointTokenAuth(models.EndpointTypeTool))
	v1.InWorkspace().GET("/model-routers/:id/token-auth", authz.Read("model-routers"), ta, a.onVisibleObject("model-routers", &models.ModelRouter{}, authz.Read("model-routers"), modelRouterNotFound), a.getEndpointTokenAuth(models.EndpointTypeModelRouter))
	v1.InWorkspace().PUT("/model-routers/:id/token-auth", authz.Write("model-routers"), ta, a.onVisibleObject("model-routers", &models.ModelRouter{}, authz.Write("model-routers"), modelRouterNotFound), a.updateEndpointTokenAuth(models.EndpointTypeModelRouter))
	v1.InWorkspace().GET("/semantic-routers/:id/token-auth", authz.Read("semantic-routers"), ta, a.onVisibleObject("semantic-routers", &models.SemanticRouter{}, authz.Read("semantic-routers"), semanticRouterNotFound), a.getEndpointTokenAuth(models.EndpointTypeSemanticRouter))
	v1.InWorkspace().PUT("/semantic-routers/:id/token-auth", authz.Write("semantic-routers"), ta, a.onVisibleObject("semantic-routers", &models.SemanticRouter{}, authz.Write("semantic-routers"), semanticRouterNotFound), a.updateEndpointTokenAuth(models.EndpointTypeSemanticRouter))
	v1.GET("/plugins/:id/token-auth", authz.Read("plugins"), ta, a.getEndpointTokenAuth(models.EndpointTypePlugin))
	v1.PUT("/plugins/:id/token-auth", authz.Write("plugins"), ta, a.updateEndpointTokenAuth(models.EndpointTypePlugin))
	v1.InWorkspace().GET("/apps/:id/token-binding", authz.Read("apps"), ta, a.onObject(&models.App{}, authz.Read("apps"), appNotFound), a.getAppTokenBinding)
	v1.InWorkspace().PUT("/apps/:id/token-binding", authz.Write("apps"), ta, a.onObject(&models.App{}, authz.Write("apps"), appNotFound), a.setAppTokenBinding)
	v1.InWorkspace().DELETE("/apps/:id/token-binding", authz.Write("apps"), ta, a.onObject(&models.App{}, authz.Write("apps"), appNotFound), a.deleteAppTokenBinding)
	v1.InWorkspace().POST("/apps/:id/token-binding/approve", authz.Publish("apps"), ta, a.onObject(&models.App{}, authz.Publish("apps"), appNotFound), a.approveAppTokenBinding)
	v1.InWorkspace().POST("/apps/:id/token-binding/reject", authz.Delete("apps"), ta, a.onObject(&models.App{}, authz.Delete("apps"), appNotFound), a.rejectAppTokenBinding)

	// LLM-Plugin configuration routes
	// Raw plugin config (config_override) may hold secrets: write in the
	// LLM's Workspace, not read-global llms:read (.46).
	v1.InWorkspace().GET("/llms/:id/plugins/:pluginId/config", authz.Write("llms"), a.onObject(&models.LLM{}, authz.Write("llms")), a.getLLMPluginConfig)
	v1.InWorkspace().PUT("/llms/:id/plugins/:pluginId/config", authz.Write("llms"), a.updateLLMPluginConfig)

	// Model Router routes (Enterprise only)
	v1.InWorkspace().POST("/model-routers", authz.Write("model-routers"), a.createModelRouter)
	v1.InWorkspace().GET("/model-routers/:id", authz.Read("model-routers"), a.getModelRouter)
	v1.InWorkspace().PATCH("/model-routers/:id", authz.Write("model-routers"), a.updateModelRouter)
	v1.InWorkspace().DELETE("/model-routers/:id", authz.Delete("model-routers"), a.onVisibleObject("model-routers", &models.ModelRouter{}, authz.Delete("model-routers"), modelRouterNotFound), a.deleteModelRouter)
	v1.InWorkspace().GET("/model-routers", authz.Read("model-routers"), a.listModelRouters)
	v1.InWorkspace().PATCH("/model-routers/:id/toggle", authz.Publish("model-routers"), a.onVisibleObject("model-routers", &models.ModelRouter{}, authz.Publish("model-routers"), modelRouterNotFound), a.toggleModelRouterActive)
	// Performance analytics (TAS-135): read on the router, Workspace-scoped.
	v1.InWorkspace().GET("/model-routers/:id/performance", authz.Read("model-routers"), a.onVisibleObject("model-routers", &models.ModelRouter{}, authz.Read("model-routers"), modelRouterNotFound), a.getModelRouterPerformance)
	v1.InWorkspace().GET("/model-routers/:id/dependents", authz.Read("model-routers"), a.onVisibleObject("model-routers", &models.ModelRouter{}, authz.Read("model-routers"), modelRouterNotFound), a.getModelRouterDependents)
	v1.InWorkspace().PUT("/model-routers/:id/catalogues", authz.Write("model-routers"), a.setModelRouterCatalogues)
	v1.InWorkspace().HandleFn("POST", "/model-routers/bulk", bulkActionPermission("model-routers"), a.bulkModelRouters)

	// Semantic Router routes (Enterprise only)
	// Embedders: reusable embedding configurations
	v1.InWorkspace().GET("/embedders/vendors", authz.Read("embedders"), a.listEmbedderVendors)
	v1.InWorkspace().POST("/embedders", authz.Write("embedders"), a.createEmbedder)
	v1.InWorkspace().GET("/embedders", authz.Read("embedders"), a.listEmbedders)
	v1.InWorkspace().GET("/embedders/:id", authz.Read("embedders"), a.getEmbedder)
	v1.InWorkspace().PATCH("/embedders/:id", authz.Write("embedders"), a.updateEmbedder)
	v1.InWorkspace().DELETE("/embedders/:id", authz.Delete("embedders"), a.onObject(&models.Embedder{}, authz.Delete("embedders")), a.deleteEmbedder)
	v1.InWorkspace().GET("/embedders/:id/dependents", authz.Read("embedders"), a.getEmbedderDependents)

	v1.InWorkspace().POST("/semantic-routers", authz.Write("semantic-routers"), a.createSemanticRouter)
	v1.InWorkspace().GET("/semantic-routers", authz.Read("semantic-routers"), a.listSemanticRouters)
	v1.POST("/semantic-routers/test", authz.Write("semantic-routers"), a.testDraftSemanticRouter)
	v1.InWorkspace().GET("/semantic-routers/:id", authz.Read("semantic-routers"), a.getSemanticRouter)
	v1.InWorkspace().PATCH("/semantic-routers/:id", authz.Write("semantic-routers"), a.updateSemanticRouter)
	v1.InWorkspace().DELETE("/semantic-routers/:id", authz.Delete("semantic-routers"), a.onVisibleObject("semantic-routers", &models.SemanticRouter{}, authz.Delete("semantic-routers"), semanticRouterNotFound), a.deleteSemanticRouter)
	v1.InWorkspace().PATCH("/semantic-routers/:id/toggle", authz.Publish("semantic-routers"), a.onVisibleObject("semantic-routers", &models.SemanticRouter{}, authz.Publish("semantic-routers"), semanticRouterNotFound), a.toggleSemanticRouterActive)
	v1.InWorkspace().GET("/semantic-routers/:id/dependents", authz.Read("semantic-routers"), a.onVisibleObject("semantic-routers", &models.SemanticRouter{}, authz.Read("semantic-routers"), semanticRouterNotFound), a.getSemanticRouterDependents)
	v1.InWorkspace().PUT("/semantic-routers/:id/catalogues", authz.Write("semantic-routers"), a.setSemanticRouterCatalogues)
	v1.InWorkspace().POST("/semantic-routers/:id/test", authz.Write("semantic-routers"), a.testSemanticRouter)

	// Marketplace routes (only register if marketplace service is available)
	if a.service.MarketplaceService != nil {
		marketplaceHandlers := NewMarketplaceHandlers(a.service.MarketplaceService)
		v1.GET("/marketplace/plugins", authz.Read("marketplace"), marketplaceHandlers.ListPlugins)
		v1.GET("/marketplace/plugins/:id", authz.Read("marketplace"), marketplaceHandlers.GetPlugin)
		v1.GET("/marketplace/plugins/:id/versions", authz.Read("marketplace"), marketplaceHandlers.GetPluginVersions)
		v1.GET("/marketplace/plugins/:id/install-metadata", authz.Read("marketplace"), marketplaceHandlers.GetInstallMetadata)
		v1.GET("/marketplace/updates", authz.Read("marketplace"), marketplaceHandlers.GetAvailableUpdates)
		v1.POST("/marketplace/sync", authz.Execute("marketplace"), marketplaceHandlers.SyncMarketplace)
		v1.GET("/marketplace/sync-status", authz.Read("marketplace"), marketplaceHandlers.GetSyncStatus)
		v1.GET("/marketplace/categories", authz.Read("marketplace"), marketplaceHandlers.GetCategories)
		v1.GET("/marketplace/publishers", authz.Read("marketplace"), marketplaceHandlers.GetPublishers)
		v1.GET("/marketplace/stats", authz.Read("marketplace"), marketplaceHandlers.GetStats)
	}

	// Marketplace Admin routes (ENT: full management, CE: 403 responses)
	// Admin-only endpoints for managing multiple marketplace sources
	marketplaceAdmin := v1.Group("/admin/marketplaces")
	{
		adminHandlers := NewMarketplaceAdminHandlers(a.marketplaceManagementService, a.service.MarketplaceService)
		marketplaceAdmin.POST("", authz.Write("marketplace"), adminHandlers.AddMarketplace)
		marketplaceAdmin.GET("", authz.Read("marketplace"), adminHandlers.ListMarketplaces)
		marketplaceAdmin.GET("/:id", authz.Read("marketplace"), adminHandlers.GetMarketplace)
		marketplaceAdmin.PUT("/:id", authz.Write("marketplace"), adminHandlers.UpdateMarketplace)
		marketplaceAdmin.DELETE("/:id", authz.Delete("marketplace"), adminHandlers.RemoveMarketplace)
		// Validate makes AI Studio fetch a URL the caller chose, so it is a
		// write: read-only roles (Viewer, Auditor) must not reach it.
		marketplaceAdmin.POST("/validate", authz.Write("marketplace"), adminHandlers.ValidateMarketplaceURL)
		marketplaceAdmin.POST("/:id/sync", authz.Execute("marketplace"), adminHandlers.SyncMarketplace)
	}

	// UGC Submission routes (admin review)
	v1.GET("/submissions", authz.Read("submissions"), a.adminListSubmissions)
	v1.GET("/submissions/:id", authz.Read("submissions"), a.adminGetSubmission)
	v1.POST("/submissions/:id/review", authz.Write("submissions"), a.adminStartReview)
	v1.POST("/submissions/:id/approve", authz.Write("submissions"), a.adminApproveSubmission)
	v1.POST("/submissions/:id/reject", authz.Write("submissions"), a.adminRejectSubmission)
	v1.POST("/submissions/:id/request-changes", authz.Write("submissions"), a.adminRequestChanges)
	v1.POST("/submissions/:id/test", authz.Execute("submissions"), a.adminTestSubmission)
	v1.GET("/submissions/:id/versions", authz.Read("submissions"), a.adminListVersions)
	v1.POST("/submissions/:id/rollback/:version_id", authz.Write("submissions"), a.adminRollbackVersion)
	v1.GET("/submissions/orphaned", authz.Read("submissions"), a.adminGetOrphanedResources)
	v1.GET("/submissions/:id/activities", authz.Read("submissions"), a.adminGetSubmissionActivities)
	v1.POST("/submissions/test-datasource", authz.Execute("submissions"), a.testDatasourceConnectivity)

	// Attestation Template routes (admin)
	v1.GET("/attestation-templates", authz.Read("attestation-templates"), a.adminListAttestationTemplates)
	v1.GET("/attestation-templates/:id", authz.Read("attestation-templates"), a.adminGetAttestationTemplate)
	v1.POST("/attestation-templates", authz.Write("attestation-templates"), a.adminCreateAttestationTemplate)
	v1.PATCH("/attestation-templates/:id", authz.Write("attestation-templates"), a.adminUpdateAttestationTemplate)
	v1.DELETE("/attestation-templates/:id", authz.Delete("attestation-templates"), a.adminDeleteAttestationTemplate)

	// Chat History Record routes
	v1.POST("/chat-history-records", authz.Write("chat-history"), a.createChatHistoryRecord)
	v1.GET("/chat-history-records/messages/:session_id", authz.Read("chat-history"), a.getCMessagesForSession)
	v1.GET("/chat-history-records/:id", authz.Read("chat-history"), a.getChatHistoryRecord)
	v1.GET("/chat-history-records", authz.Read("chat-history"), a.listChatHistoryRecords)
	v1.DELETE("/chat-history-records/:id", authz.Delete("chat-history"), a.deleteChatHistoryRecord)

	// Analytics routes
	v1.GET("/analytics/chat-records-per-day", authz.Read("analytics"), a.getChatRecordsPerDay)
	v1.GET("/analytics/tool-calls-per-day", authz.Read("analytics"), a.getToolCallsPerDay)
	v1.GET("/analytics/chat-records-per-user", authz.Read("analytics"), a.getChatRecordsPerUser)
	v1.GET("/analytics/cost-analysis", authz.Read("analytics"), a.getCostAnalysis)
	v1.GET("/analytics/most-used-llm-models", authz.Read("analytics"), a.getMostUsedLLMModels)
	v1.GET("/analytics/tool-usage-statistics", authz.Read("analytics"), a.getToolUsageStatistics)
	v1.GET("/analytics/tool-operations-usage-over-time", authz.Read("analytics"), a.getToolOperationsUsageOverTime)
	v1.GET("/analytics/unique-users-per-day", authz.Read("analytics"), a.getUniqueUsersPerDay)
	v1.GET("/analytics/token-usage-per-user", authz.Read("analytics"), a.getTokenUsagePerUser)
	v1.GET("/analytics/token-usage-per-app", authz.Read("analytics"), a.getTokenUsagePerApp)
	v1.GET("/analytics/token-usage-for-app", authz.Read("analytics"), a.getTokenUsageForApp)
	v1.GET("/analytics/usage", authz.Read("analytics"), a.getUsage)
	v1.GET("/analytics/token-usage-and-cost-for-app", authz.Read("analytics"), a.getTokenUsageAndCostForApp)
	v1.GET("/analytics/chat-interactions-for-chat", authz.Read("analytics"), a.getChatInteractionsForChat)
	v1.GET("/analytics/model-usage", authz.Read("analytics"), a.getModelUsage)
	v1.GET("/analytics/vendor-usage", authz.Read("analytics"), a.getVendorUsage)
	v1.GET("/analytics/total-cost-per-vendor-and-model", authz.Read("analytics"), a.getTotalCostPerVendorAndModel)
	v1.GET("/analytics/budget-usage", authz.Read("analytics"), a.getBudgetUsage)
	v1.GET("/analytics/team-costs", authz.Read("analytics"), a.getTeamCosts)
	// Project exports: projects the caller may read (handler-scoped).
	// Also open to Project Leads and Coordinators: readableProjects limits
	// them to their own projects (DESIGN 13.5).
	v1.InWorkspace().ProjectRole(authz.ProjectCoordinator).GET("/analytics/projects/export/chargeback", authz.Read("projects"), a.exportProjectChargeback)
	v1.InWorkspace().ProjectRole(authz.ProjectCoordinator).GET("/analytics/projects/export/records", authz.Read("projects"), a.exportProjectRecords)
	// Governance reads (DESIGN section 13), scoped the same way.
	a.registerProjectGovernanceRoutes(v1)
	v1.GET("/analytics/budget-usage-for-app", authz.Read("analytics"), a.getBudgetUsageForApp)
	v1.GET("/analytics/app-activity", authz.Read("analytics"), a.getAppActivity)
	v1.GET("/analytics/app-interactions-over-time", authz.Read("analytics"), a.getAppInteractionsOverTime)
	v1.GET("/analytics/apps-for-model", authz.Read("analytics"), a.getAppsForModel)
	v1.GET("/analytics/decisions", authz.Read("analytics"), a.getDecisionUsage)
	v1.GET("/analytics/service-tier-usage", authz.Read("analytics"), a.getServiceTierUsage)
	v1.GET("/analytics/identity-usage", authz.Read("analytics"), a.getIdentityUsage)
	v1.GET("/analytics/developer-costs", authz.Read("vendor-usage"), a.getDeveloperCosts)
	v1.GET("/analytics/developer-costs/entries", authz.Read("vendor-usage"), a.getDeveloperCostEntries)
	v1.GET("/analytics/repository-usage", authz.Read("analytics"), a.getRepositoryUsage)
	v1.GET("/analytics/session-usage", authz.Read("analytics"), a.getSessionUsage)
	v1.GET("/analytics/coding-sessions", authz.Read("analytics"), a.listCodingSessions)
	v1.GET("/analytics/coding-sessions/:id", authz.Read("analytics"), noStore, a.getCodingSession)
	v1.GET("/analytics/coding-sessions/:id/calls", authz.Read("analytics"), noStore, a.listCodingSessionCalls)
	v1.GET("/analytics/coding-sessions/:id/traces", authz.Read("analytics"), noStore, a.listCodingSessionTraces)
	// From the context ledger (Enterprise; CE answers 402).
	v1.GET("/analytics/coding-sessions/:id/breakdown", authz.Read("analytics"), a.getCodingSessionBreakdown)
	v1.GET("/analytics/coding-sessions/:id/turns", authz.Read("analytics"), a.listCodingSessionTurns)
	v1.GET("/analytics/coding-sessions/:id/calls/:call_id/breakdown", authz.Read("analytics"), a.getCodingSessionCallBreakdown)
	v1.GET("/analytics/coding-sessions/:id/tool-calls", authz.Read("analytics"), a.listCodingSessionToolCalls)
	v1.GET("/analytics/coding-sessions/:id/screening-hits", authz.Read("analytics"), a.listCodingSessionScreeningHits)
	v1.GET("/analytics/coding-sessions/:id/insights", authz.Read("analytics"), a.listCodingSessionInsights)
	v1.GET("/analytics/insights", authz.Read("analytics"), a.listInsights)
	v1.GET("/analytics/ledger", authz.Read("analytics"), a.getLedgerTotals)
	// A run changes nothing but the caller's own saved results. What is in the answer
	// depends on whether the caller may read content.
	v1.GET("/analytics/what-if", authz.Read("analytics"), noStore, a.listWhatIfRuns)
	v1.POST("/analytics/what-if", authz.Read("analytics"), noStore, a.createWhatIfRun)
	v1.GET("/analytics/what-if/:id", authz.Read("analytics"), noStore, a.getWhatIfRun)
	v1.PATCH("/analytics/what-if/:id", authz.Read("analytics"), noStore, a.updateWhatIfRun)
	v1.DELETE("/analytics/what-if/:id", authz.Read("analytics"), a.deleteWhatIfRun)
	// MCP traffic proxied by Tyk Gateways (ingested from Tyk Pump).
	v1.GET("/analytics/mcp/overview", authz.Read("analytics"), a.getMCPAnalyticsOverview)
	v1.GET("/analytics/mcp/servers/:id/summary", authz.Read("analytics"), a.getMCPServerSummary)
	v1.GET("/analytics/mcp/servers/:id/timeseries", authz.Read("analytics"), a.getMCPServerTimeseries)
	v1.GET("/analytics/mcp/servers/:id/tools", authz.Read("analytics"), a.getMCPServerTools)
	v1.GET("/analytics/mcp/servers/:id/apps", authz.Read("analytics"), a.getMCPServerApps)
	v1.GET("/analytics/mcp/apps/:id", authz.Read("analytics"), a.getMCPAppUsage)

	v1.GET("/analytics/proxy-logs-for-app", authz.Read("proxy-logs"), a.getProxyLogsForApp)
	v1.GET("/analytics/proxy-logs-for-llm", authz.Read("proxy-logs"), a.getProxyLogsForLLM)

	// Audit trail routes (Enterprise feature)
	v1.GET("/audit/status", authz.AnyAdmin, a.getAuditStatus)
	v1.GET("/audit/records", authz.Read("audit"), a.listAuditRecords)
	v1.GET("/audit/records/:id", authz.Read("audit"), a.getAuditRecord)
	v1.GET("/audit/summary", authz.Read("audit"), a.getAuditSummary)
	v1.GET("/audit/export", authz.Read("audit"), a.exportAuditRecords)
	v1.GET("/audit/resources/:type/:id", authz.Read("audit"), a.getAuditResourceHistory)

	// Agent Call Tracing read API (Enterprise; 402 in CE)
	a.registerAgentTracingRoutes(v1)
	a.registerSpendAnomalyHarnessRoutes(v1, spendAnomalyHarnessEnabled())

	// Webhook routes (Enterprise feature). Approving, testing and replaying
	// send platform data to an external URL, so they need execute; every
	// mutation here is recorded by the audit middleware.
	v1.GET("/webhooks/status", authz.AnyAdmin, a.getWebhooksStatus)
	v1.GET("/webhooks/topics", authz.Read("webhooks"), a.listWebhookTopics)
	v1.GET("/webhooks/templates/presets", authz.Read("webhooks"), a.listWebhookPresets)
	v1.POST("/webhooks/templates/preview", authz.Read("webhooks"), a.previewWebhookTemplate)
	v1.GET("/webhooks/targets", authz.Read("webhooks"), a.listWebhookTargets)
	v1.POST("/webhooks/targets", authz.Write("webhooks"), a.createWebhookTarget)
	v1.GET("/webhooks/targets/:id", authz.Read("webhooks"), a.getWebhookTarget)
	v1.PATCH("/webhooks/targets/:id", authz.Write("webhooks"), a.updateWebhookTarget)
	v1.DELETE("/webhooks/targets/:id", authz.Delete("webhooks"), a.deleteWebhookTarget)
	v1.POST("/webhooks/targets/:id/approve", authz.Execute("webhooks"), a.approveWebhookTarget)
	v1.POST("/webhooks/targets/:id/reject", authz.Execute("webhooks"), a.rejectWebhookTarget)
	v1.POST("/webhooks/targets/:id/revoke", authz.Execute("webhooks"), a.revokeWebhookTarget)
	v1.POST("/webhooks/targets/:id/pause", authz.Write("webhooks"), a.pauseWebhookTarget)
	v1.POST("/webhooks/targets/:id/resume", authz.Write("webhooks"), a.resumeWebhookTarget)
	v1.POST("/webhooks/targets/:id/rotate-secret", authz.Write("webhooks"), a.rotateWebhookSecret)
	v1.POST("/webhooks/targets/:id/test", authz.Execute("webhooks"), a.testWebhookTarget)
	v1.GET("/webhooks/deliveries", authz.Read("webhooks"), a.listWebhookDeliveries)
	v1.GET("/webhooks/deliveries/export", authz.Read("webhooks"), a.exportWebhookDeliveries)
	v1.POST("/webhooks/deliveries/replay", authz.Execute("webhooks"), a.replayWebhookDeadLetters)
	v1.GET("/webhooks/deliveries/:id", authz.Read("webhooks"), a.getWebhookDelivery)
	v1.POST("/webhooks/deliveries/:id/replay", authz.Execute("webhooks"), a.replayWebhookDelivery)
	v1.POST("/webhooks/deliveries/:id/cancel", authz.Execute("webhooks"), a.cancelWebhookDelivery)
	v1.GET("/webhooks/stats", authz.Read("webhooks"), a.getWebhookStats)

	// Tyk Dashboard MCP integration (Enterprise feature). Activating,
	// disabling, probing and syncing a connection reach an external system,
	// so they are execute permissions.
	v1.GET("/tyk-mcp/status", authz.AnyAdmin, a.getTykMCPStatus)
	v1.GET("/tyk-connections", authz.Read("tyk-connections"), a.listTykConnections)
	v1.POST("/tyk-connections", authz.Write("tyk-connections"), a.createTykConnection)
	v1.POST("/tyk-connections/probe", authz.Write("tyk-connections"), a.probeTykConnectionInput)
	v1.GET("/tyk-connections/:id", authz.Read("tyk-connections"), a.getTykConnection)
	v1.PATCH("/tyk-connections/:id", authz.Write("tyk-connections"), a.updateTykConnection)
	v1.DELETE("/tyk-connections/:id", authz.Delete("tyk-connections"), a.deleteTykConnection)
	v1.POST("/tyk-connections/:id/activate", authz.Execute("tyk-connections"), a.activateTykConnection)
	v1.POST("/tyk-connections/:id/disable", authz.Execute("tyk-connections"), a.disableTykConnection)
	v1.POST("/tyk-connections/:id/probe", authz.Execute("tyk-connections"), a.probeTykConnection)
	v1.POST("/tyk-connections/:id/sync", authz.Execute("tyk-connections"), a.syncTykConnection)
	v1.GET("/tyk-connections/:id/policies", authz.Read("tyk-connections"), a.listTykPolicies)
	v1.GET("/tyk-connections/:id/sync-runs", authz.Read("tyk-connections"), a.listTykSyncRuns)
	v1.GET("/tyk-connections/:id/nodes", authz.Read("tyk-connections"), a.listTykGatewayNodes)
	// Analytics ingest token: who holds it can write analytics for the
	// connection, so managing it needs the permission to edit the connection.
	v1.GET("/tyk-connections/:id/ingest-status", authz.Read("tyk-connections"), a.getTykIngestStatus)
	v1.POST("/tyk-connections/:id/ingest-token", authz.Write("tyk-connections"), a.rotateTykIngestToken)
	v1.DELETE("/tyk-connections/:id/ingest-token", authz.Write("tyk-connections"), a.revokeTykIngestToken)
	// Registration helpers and the minimal policy creator: creating policies
	// writes to the Dashboard, so it is an execute on mcp-servers.
	v1.GET("/tyk-connections/:id/apis", authz.Read("tyk-connections"), a.listTykSourceAPIs)
	v1.GET("/tyk-connections/:id/apis/:api_id/operations", authz.Read("tyk-connections"), a.listTykSourceOperations)
	v1.GET("/tyk-connections/:id/gateway-tags", authz.Read("tyk-connections"), a.listTykGatewayTags)
	v1.POST("/tyk-connections/:id/policies", authz.Execute("mcp-servers"), a.createTykPolicy)
	v1.PATCH("/tyk-connections/:id/policies/:pid", authz.Execute("mcp-servers"), a.updateTykPolicy)
	// MCP servers are Workspace objects (read-global, write-scoped: B4b):
	// actions on one server need the permission in its Workspace (onObject;
	// PATCH checks in the handler, where a changed workspace_id is a move).
	v1.InWorkspace().GET("/mcp-servers", authz.Read("mcp-servers"), a.listMCPServers)
	v1.InWorkspace().GET("/mcp-servers/:id", authz.Read("mcp-servers"), a.getMCPServer)
	v1.InWorkspace().PATCH("/mcp-servers/:id", authz.Write("mcp-servers"), a.updateMCPServer)
	v1.InWorkspace().DELETE("/mcp-servers/:id", authz.Delete("mcp-servers"), a.onObject(&models.MCPServer{}, authz.Delete("mcp-servers")), a.deleteMCPServer)
	v1.InWorkspace().POST("/mcp-servers/:id/activate", authz.Publish("mcp-servers"), a.onObject(&models.MCPServer{}, authz.Publish("mcp-servers")), a.publishMCPServer)
	v1.InWorkspace().POST("/mcp-servers/:id/deactivate", authz.Publish("mcp-servers"), a.onObject(&models.MCPServer{}, authz.Publish("mcp-servers")), a.unpublishMCPServer)
	v1.InWorkspace().PUT("/mcp-servers/:id/catalogues", authz.Write("mcp-servers"), a.onObject(&models.MCPServer{}, authz.Write("mcp-servers")), a.setMCPServerCatalogues)
	v1.InWorkspace().PUT("/mcp-servers/:id/bundle", authz.Write("mcp-servers"), a.onObject(&models.MCPServer{}, authz.Write("mcp-servers")), a.setMCPServerBundle)
	v1.InWorkspace().PUT("/mcp-servers/:id/key-access", authz.Write("mcp-servers"), a.onObject(&models.MCPServer{}, authz.Write("mcp-servers")), a.setMCPServerKeyAccess)
	// Registration lands the catalogued server by the landing rule (D5).
	v1.InWorkspace().POST("/mcp-servers/register", authz.Execute("mcp-servers"), a.registerMCPServer)
	// Discovery calls the upstream MCP server from Studio, so it needs the
	// same permission as registering the proxy.
	v1.InWorkspace().POST("/mcp-servers/discover-tools", authz.Execute("mcp-servers"), a.discoverMCPServerTools)
	v1.InWorkspace().POST("/mcp-servers/:id/push", authz.Execute("mcp-servers"), a.onObject(&models.MCPServer{}, authz.Execute("mcp-servers")), a.pushMCPServer)
	// The proxy change an aggregator needs is a push: every App that uses the
	// server gets it.
	v1.InWorkspace().GET("/mcp-servers/:id/prepare-aggregator", authz.Read("mcp-servers"), a.getMCPServerAggregatorPreparation)
	v1.InWorkspace().POST("/mcp-servers/:id/prepare-aggregator", authz.Execute("mcp-servers"), a.onObject(&models.MCPServer{}, authz.Execute("mcp-servers")), a.prepareMCPServerForAggregators)
	v1.InWorkspace().GET("/mcp-servers/:id/handoff", authz.Read("mcp-servers"), a.getMCPServerHandoff)
	v1.InWorkspace().POST("/mcp-servers/:id/link", authz.Execute("mcp-servers"), a.onObject(&models.MCPServer{}, authz.Execute("mcp-servers")), a.linkMCPServer)
	// Minted Tyk keys: minting, rotating, suspending, revoking and applying
	// widening changes reach the Dashboard, so they are execute permissions.
	v1.InWorkspace().GET("/mcp-credentials", authz.Read("mcp-credentials"), a.listMCPCredentials)
	v1.InWorkspace().POST("/mcp-credentials", authz.Execute("mcp-credentials"), a.mintMCPCredential)
	v1.InWorkspace().GET("/mcp-credentials/:id", authz.Read("mcp-credentials"), a.onAppCredential(authz.Read("mcp-credentials"), a.appWorkspaceOfMCPCredential, mcpCredentialNotFound), a.getMCPCredential)
	v1.InWorkspace().POST("/mcp-credentials/:id/rotate", authz.Execute("mcp-credentials"), a.onAppCredential(authz.Execute("mcp-credentials"), a.appWorkspaceOfMCPCredential, mcpCredentialNotFound), a.rotateMCPCredential)
	v1.InWorkspace().POST("/mcp-credentials/:id/suspend", authz.Execute("mcp-credentials"), a.onAppCredential(authz.Execute("mcp-credentials"), a.appWorkspaceOfMCPCredential, mcpCredentialNotFound), a.suspendMCPCredential)
	v1.InWorkspace().POST("/mcp-credentials/:id/resume", authz.Execute("mcp-credentials"), a.onAppCredential(authz.Execute("mcp-credentials"), a.appWorkspaceOfMCPCredential, mcpCredentialNotFound), a.resumeMCPCredential)
	v1.InWorkspace().POST("/mcp-credentials/:id/revoke", authz.Execute("mcp-credentials"), a.onAppCredential(authz.Execute("mcp-credentials"), a.appWorkspaceOfMCPCredential, mcpCredentialNotFound), a.revokeMCPCredential)
	v1.InWorkspace().POST("/mcp-credentials/:id/apply-drift", authz.Execute("mcp-credentials"), a.onAppCredential(authz.Execute("mcp-credentials"), a.appWorkspaceOfMCPCredential, mcpCredentialNotFound), a.applyMCPCredentialDrift)
	v1.InWorkspace().GET("/mcp-access-report", authz.Read("mcp-credentials"), a.getMCPAccessReport)

	// RBAC routes (Enterprise feature; the permission catalogue is served in both editions)
	v1.GET("/rbac/permissions", authz.AnyAdmin, a.getPermissionCatalogue)
	// A Project Lead or Coordinator with no binding reads their own access
	// (their project roles) too.
	v1.ProjectRole(authz.ProjectCoordinator).GET("/rbac/me", authz.AnyAdmin, a.getMyAccess)
	v1.GET("/rbac/roles", authz.Read("roles"), a.listRoles)
	v1.POST("/rbac/roles", authz.Write("roles"), a.createRole)
	v1.GET("/rbac/roles/:id", authz.Read("roles"), a.getRole)
	v1.PATCH("/rbac/roles/:id", authz.Write("roles"), a.updateRole)
	v1.DELETE("/rbac/roles/:id", authz.Delete("roles"), a.deleteRole)
	v1.POST("/rbac/roles/:id/clone", authz.Write("roles"), a.cloneRole)
	v1.GET("/rbac/bindings", authz.Read("roles"), a.listRoleBindings)
	v1.POST("/rbac/bindings", authz.Write("roles"), a.createRoleBinding)
	v1.DELETE("/rbac/bindings/:id", authz.Delete("roles"), a.deleteRoleBinding)
	v1.GET("/rbac/users/:id/effective", authz.Read("users"), a.getUserEffectiveAccess)

	// Workspaces (Enterprise; 402 in Community Edition). Listing is open to
	// anyone on the admin surface and shows the Workspaces they can work in;
	// managing Workspaces needs workspaces:* globally (D10).
	v1.GET("/workspaces", authz.AnyAdmin, a.listWorkspaces)
	v1.POST("/workspaces", authz.Write("workspaces"), a.createWorkspace)
	v1.GET("/workspaces/:id", authz.Read("workspaces"), a.getWorkspace)
	v1.PATCH("/workspaces/:id", authz.Write("workspaces"), a.updateWorkspace)
	v1.DELETE("/workspaces/:id", authz.Delete("workspaces"), a.deleteWorkspace)
	v1.GET("/workspaces/:id/objects", authz.Read("workspaces"), a.getWorkspaceObjects)

	// Compliance routes (Enterprise feature)
	a.InitComplianceService()
	v1.GET("/compliance/available", authz.AnyAdmin, a.isComplianceAvailable)
	v1.GET("/compliance/summary", authz.Read("compliance"), a.getComplianceSummary)
	v1.GET("/compliance/high-risk-apps", authz.Read("compliance"), a.getHighRiskApps)
	v1.GET("/compliance/access-issues", authz.Read("compliance"), a.getAccessIssues)
	v1.GET("/compliance/policy-violations", authz.Read("compliance"), a.getPolicyViolations)
	v1.GET("/compliance/violations", authz.Read("compliance"), a.getViolationRecords)
	v1.GET("/compliance/events", authz.Read("compliance"), a.getComplianceEvents)
	v1.GET("/compliance/events/:id", authz.Read("compliance"), a.getComplianceEvent)
	v1.GET("/compliance/events-by-request", authz.Read("compliance"), a.getComplianceEventsByRequest)
	v1.GET("/compliance/budget-alerts", authz.Read("compliance"), a.getBudgetAlerts)
	v1.GET("/compliance/errors", authz.Read("compliance"), a.getComplianceErrors)
	v1.GET("/compliance/app/:id/risk-profile", authz.Read("compliance"), a.getAppRiskProfile)
	v1.GET("/compliance/export", authz.Read("compliance"), a.exportComplianceData)

	// Governed metadata routes (Enterprise feature)
	v1.GET("/metadata/available", authz.AnyAdmin, a.isGovernedMetadataAvailable)
	v1.GET("/metadata/object-types", authz.Read("metadata"), a.listMetadataObjectTypes)
	v1.GET("/metadata/schemas", authz.Read("metadata"), a.listMetadataSchemas)
	v1.POST("/metadata/schemas", authz.Write("metadata"), a.createMetadataSchema)
	// The form of a governed object renders the resolved schema, so its
	// writer may read it (and the vocabularies it refers to).
	v1.InWorkspace().HandleAnyFn("GET", "/metadata/schemas/resolve", metadataResolvePerms, a.resolveMetadataSchema)
	v1.GET("/metadata/schemas/:id", authz.Read("metadata"), a.getMetadataSchema)
	v1.PATCH("/metadata/schemas/:id", authz.Write("metadata"), a.updateMetadataSchema)
	v1.POST("/metadata/schemas/:id/activate", authz.Publish("metadata"), a.activateMetadataSchema)
	v1.POST("/metadata/schemas/:id/deactivate", authz.Publish("metadata"), a.deactivateMetadataSchema)
	v1.DELETE("/metadata/schemas/:id", authz.Delete("metadata"), a.deleteMetadataSchema)
	v1.InWorkspace().HandleAnyFn("GET", "/metadata/vocabularies", lookupPerms(authz.Read("metadata"), metadataLookupWrites...), a.listMetadataVocabularies)
	v1.POST("/metadata/vocabularies", authz.Write("metadata"), a.createMetadataVocabulary)
	v1.GET("/metadata/vocabularies/:id", authz.Read("metadata"), a.getMetadataVocabulary)
	v1.PATCH("/metadata/vocabularies/:id", authz.Write("metadata"), a.updateMetadataVocabulary)
	v1.DELETE("/metadata/vocabularies/:id", authz.Delete("metadata"), a.deleteMetadataVocabulary)
	v1.POST("/metadata/validate", authz.Write("metadata"), a.validateObjectMetadata)
	v1.InWorkspace().HandleFn("GET", "/metadata/objects/:object_type/:object_id", metadataObjectPermission(authz.ActionRead), a.onMetadataObject(authz.ActionRead), a.getObjectMetadata)
	v1.InWorkspace().HandleFn("PUT", "/metadata/objects/:object_type/:object_id", metadataObjectPermission(authz.ActionWrite), a.onMetadataObject(authz.ActionWrite), a.setObjectMetadata)
	v1.InWorkspace().HandleFn("DELETE", "/metadata/objects/:object_type/:object_id", metadataObjectPermission(authz.ActionWrite), a.onMetadataObject(authz.ActionWrite), a.deleteObjectMetadata)
	v1.InWorkspace().HandleFn("GET", "/metadata/objects/:object_type/:object_id/audit", metadataObjectPermission(authz.ActionRead), a.onMetadataObject(authz.ActionRead), a.getObjectMetadataAudit)
	v1.GET("/metadata/compliance", authz.Read("metadata"), a.getMetadataComplianceReport)

	// Export routes (Enterprise feature)
	v1.POST("/exports", authz.Write("exports"), a.startExport)
	v1.GET("/exports/:id", authz.Read("exports"), a.getExport)
	v1.GET("/exports/:id/download", authz.Read("exports"), a.downloadExport)

	// FileStore routes
	v1.InWorkspace().POST("/filestore", authz.Write("filestores"), a.createFileStore)
	v1.InWorkspace().GET("/filestore/:id", authz.Read("filestores"), a.getFileStore)
	v1.InWorkspace().PATCH("/filestore/:id", authz.Write("filestores"), a.updateFileStore)
	v1.InWorkspace().DELETE("/filestore/:id", authz.Delete("filestores"), a.onObject(&models.FileStore{}, authz.Delete("filestores")), a.deleteFileStore)
	v1.InWorkspace().GET("/filestore", authz.Read("filestores"), a.getAllFileStores)
	v1.InWorkspace().GET("/filestore/search", authz.Read("filestores"), a.searchFileStores)

	v1.InWorkspace().POST("/secrets", authz.Write("secrets"), a.createSecret)
	v1.InWorkspace().GET("/secrets/:id", authz.Read("secrets"), a.getSecret)
	v1.InWorkspace().PATCH("/secrets/:id", authz.Write("secrets"), a.updateSecret)
	v1.InWorkspace().DELETE("/secrets/:id", authz.Delete("secrets"), a.onObject(&secrets.Secret{}, authz.Delete("secrets")), a.deleteSecret)
	v1.InWorkspace().GET("/secrets", authz.Read("secrets"), a.listSecrets)
	v1.InWorkspace().GET("/secrets/:id/dependents", authz.Read("secrets"), a.getSecretDependents)
	v1.InWorkspace().HandleFn("POST", "/secrets/bulk", bulkActionPermission("secrets"), a.bulkSecrets)
	// PUT, GET and DELETE /secrets/by-external-id/{external_id} (TAS-49).
	registerExternalIDRoutes(v1.InWorkspace(), a.secretExternalIDRoutes())

	// Branding routes
	// Public endpoints (for frontend config loading and asset serving)
	// Tyk analytics ingest: machine-to-machine (Tyk Pump), authenticated by
	// the connection's ingest token rather than a session. The bearer header
	// exempts it from CSRF.
	public.POST(tykmcp.IngestPath, a.ingestTykAnalytics)

	public.GET("/api/v1/branding/settings", a.getBrandingSettings)
	public.GET("/api/v1/branding/logo", a.serveLogo)
	public.GET("/api/v1/branding/favicon", a.serveFavicon)
	// Admin-only endpoints (for customization)
	v1.PUT("/branding/settings", authz.Write("branding"), a.updateBrandingSettings)
	v1.POST("/branding/logo", authz.Write("branding"), a.uploadLogo)
	v1.POST("/branding/favicon", authz.Write("branding"), a.uploadFavicon)
	v1.POST("/branding/reset", authz.Write("branding"), a.resetBranding)

	// Edge Management routes (Hub-and-Spoke)
	v1.GET("/edges", authz.Read("edges"), a.listEdges)
	v1.GET("/edges/:edge_id", authz.Read("edges"), a.getEdge)
	v1.POST("/edges/:edge_id/reload", authz.Execute("edges"), a.triggerEdgeReload)
	v1.POST("/edges/reload-all", authz.Execute("edges"), a.reloadAllEdges) // CE: works (single namespace), ENT: works (all namespaces)
	v1.GET("/edges/reload-operations", authz.Read("edges"), a.listReloadOperations)
	v1.GET("/reload-operations/:operation_id/status", authz.Read("edges"), a.getReloadOperationStatus)
	v1.DELETE("/edges/:edge_id", authz.Delete("edges"), a.deleteEdge)
	// Edge tokens (E-H4): minting one grants an edge its namespace's
	// configuration, so creating and revoking need execute.
	v1.GET("/edge-tokens", authz.Read("edges"), a.listEdgeTokens)
	v1.POST("/edge-tokens", authz.Execute("edges"), a.createEdgeToken)
	v1.DELETE("/edge-tokens/:id", authz.Execute("edges"), a.revokeEdgeToken) // revokes; the row stays listed

	// Namespace Management routes (Hub-and-Spoke)
	// Namespace names for the forms of namespaced objects (workspace_lookups.go).
	v1.InWorkspace().HandleAnyFn("GET", "/namespaces", lookupPerms(authz.Read("edges"), namespacesLookupWrites...), a.namespacesLookup(a.listNamespaces))
	v1.POST("/namespaces/:namespace/reload", authz.Execute("edges"), a.triggerNamespaceReload)
	v1.GET("/namespaces/:namespace/edges", authz.Read("edges"), a.getNamespaceEdges)

	// Sync status routes (admin only - for edge gateway sync monitoring)
	syncStatusHandlers := NewSyncStatusHandlers(a.service.SyncStatusService)
	syncStatusHandlers.redactPending = a.redactPendingChanges
	v1.GET("/cluster/status", authz.Read("edges"), a.getClusterStatus)
	v1.GET("/sync/status", authz.Read("edges"), syncStatusHandlers.GetSyncStatus)
	v1.GET("/sync/pending-changes", authz.Read("edges"), syncStatusHandlers.GetPendingChanges)
	v1.GET("/sync/status/:namespace", authz.Read("edges"), syncStatusHandlers.GetNamespaceSyncStatus)
	v1.GET("/sync/audit", authz.Read("edges"), syncStatusHandlers.GetSyncAuditLog)

	// SSO routes (ENT: full functionality, CE: returns 402 Payment Required).
	// Off, like the other local account routes, when a host authenticates.
	public.GET("/auth/:id/:provider", local, a.handleTIBAuth)
	public.POST("/auth/:id/:provider", local, a.handleTIBAuth)
	public.GET("/auth/:id/:provider/callback", local, a.handleTIBAuthCallback)
	public.POST("/auth/:id/:provider/callback", local, a.handleTIBAuthCallback)
	public.GET("/auth/:id/saml/metadata", local, a.handleSAMLMetadata)
	public.POST("/auth/:id/saml/metadata", local, a.handleSAMLMetadata)
	public.GET("/sso", local, a.handleSSO)
	public.GET("/login-sso-profile", local, a.getLoginPageProfile)

	apiGroup := public.Group("/api")
	apiGroup.Use(local, a.SSOAuthMiddleware())
	apiGroup.POST("/sso", a.handleNonceRequest)

	profiles := v1.Group("/sso-profiles")
	profiles.Raw().Use(local, a.ssoConfigGuard())
	profiles.POST("", authz.Write("sso-profiles"), a.createProfile)
	profiles.GET("", authz.Read("sso-profiles"), a.listProfiles)
	profiles.GET("/:profile_id", authz.Read("sso-profiles"), a.getProfile)
	profiles.PUT("/:profile_id", authz.Write("sso-profiles"), a.updateProfile)
	profiles.DELETE("/:profile_id", authz.Delete("sso-profiles"), a.deleteProfile)
	profiles.POST("/:profile_id/use-in-login-page", authz.Write("sso-profiles"), a.setProfileUseInLoginPage)

	// Always enable chat features
	if a.setupChatRoutesFunc != nil {
		a.setupChatRoutesFunc(authed)
	}
	return nil
}

func (a *API) devCorsMiddleware() gin.HandlerFunc {
	return cors.New(cors.Config{
		AllowOrigins:     []string{"*"},
		AllowMethods:     []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowHeaders:     []string{"Origin", "Content-Type", "Accept", "Authorization", "X-CSRF-Token", "Last-Event-ID"},
		ExposeHeaders:    []string{"Content-Length", "X-Total-Count", "X-Total-Pages", "X-CSRF-Token", "Last-Event-ID", "Location"},
		AllowCredentials: true,
		MaxAge:           12 * time.Hour,
	})
}

func (a *API) corsMiddleware() gin.HandlerFunc {
	return cors.New(cors.Config{
		AllowOrigins: []string{"*"},
		AllowMethods: []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowHeaders: []string{"Origin", "Content-Type", "Accept", "Authorization", "X-CSRF-Token", "Last-Event-ID"},
		ExposeHeaders: []string{
			"Content-Length", "X-Total-Count", "X-Total-Pages", "X-CSRF-Token", "Last-Event-ID",
		},
		AllowCredentials: true,
		MaxAge:           12 * time.Hour,
	})
}

// @Summary Console bootstrap configuration
// @Description Public (no session): what the console needs before sign-in, such as URLs, sign-up mode, branding, auth mode and password_policy, the password rules the server enforces on sign-up, reset and admin user create (min_length characters; at least one A-Z, a-z, 0-9 and special character, where special is any character outside A-Z, a-z and 0-9).
// @Tags auth
// @Produce json
// @Success 200 {object} FrontendConfig
// @Router /auth/config [get]
func (a *API) handleGetConfig(c *gin.Context) {
	scheme := "http"

	host := c.Request.Host
	siteURLVar := config.Get("").SiteURL
	if siteURLVar != "" {
		asURL, err := url.Parse(siteURLVar)
		if err == nil {
			host = asURL.Host
			scheme = asURL.Scheme
		}
	}

	apiBaseURL := fmt.Sprintf("%s://%s", scheme, host)

	suMode := "both"
	if config.Get("").DefaultSignupMode != "" {
		suMode = config.Get("").DefaultSignupMode
	}

	// Get branding settings
	var brandingConfig *BrandingConfig
	if a.service != nil {
		brandingSettings, err := a.service.GetBrandingSettings()
		if err == nil {
			brandingConfig = &BrandingConfig{
				AppTitle:         brandingSettings.AppTitle,
				PrimaryColor:     brandingSettings.PrimaryColor,
				SecondaryColor:   brandingSettings.SecondaryColor,
				BackgroundColor:  brandingSettings.BackgroundColor,
				CustomCSS:        brandingSettings.CustomCSS,
				HasCustomLogo:    brandingSettings.HasCustomLogo(),
				HasCustomFavicon: brandingSettings.HasCustomFavicon(),
			}
		}
	}

	// Get display URLs with fallback to ProxyURL
	proxyURL := config.Get("").ProxyURL
	toolDisplayURL := config.Get("").ToolDisplayURL
	if toolDisplayURL == "" {
		toolDisplayURL = proxyURL
	}
	dataSourceDisplayURL := config.Get("").DataSourceDisplayURL
	if dataSourceDisplayURL == "" {
		dataSourceDisplayURL = proxyURL
	}

	// The unified ingress is mounted at a configurable base path and can be turned
	// off entirely, so resolve it the same way the proxy does rather than letting
	// the portal assume "/v1". Empty means "not served".
	unifiedRouterPath := ""
	if !config.Get("").UnifiedRouterDisabled {
		unifiedRouterPath = proxy.NormalizeUnifiedRouterBasePath(config.Get("").UnifiedRouterPath)
	}

	cfg := FrontendConfig{
		APIBaseURL:           apiBaseURL,
		ProxyURL:             proxyURL,
		ToolDisplayURL:       toolDisplayURL,
		DataSourceDisplayURL: dataSourceDisplayURL,
		UnifiedRouterPath:    unifiedRouterPath,
		DefaultSignUpMode:    suMode,
		TIBEnabled:           sso.IsEnterpriseAvailable(),
		IsEnterprise:         config.IsEnterprise(), // Detect enterprise edition via build tags
		DocsLinks:            config.Get("").DocsLinks,
		Branding:             brandingConfig,
		DocsEnabled:          !config.Get("").DocsDisabled,
		DocsURL:              config.Get("").DocsURL,
		AllowSSOUserAPIKeys:  config.Get("").AllowSSOUserAPIKeys,
		PasswordPolicy:       auth.DefaultPasswordPolicy(),
	}
	cfg.ExternallyManagedReadOnly = config.Get("").ExternallyManagedReadOnly
	boot := a.frontendBootstrap()
	cfg.BasePath = boot.BasePath
	cfg.AuthMode = boot.AuthMode
	cfg.LoginURL = boot.LoginURL
	cfg.LogoutURL = boot.LogoutURL
	cfg.CSRFTokenHeader = boot.CSRFTokenHeader
	cfg.CSRFTokenURL = boot.CSRFTokenURL
	cfg.Chrome = boot.Chrome
	if boot.AuthMode == "host" {
		cfg.TIBEnabled = false
	}

	c.JSON(http.StatusOK, cfg)
}
