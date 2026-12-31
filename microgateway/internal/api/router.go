// internal/api/router.go
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/api/handlers"
	"github.com/TykTechnologies/midsommar/microgateway/internal/auth"
	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/overload"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/aigateway"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity/authidentitypb"
	"github.com/TykTechnologies/midsommar/v2/pkg/clientip"
	"github.com/TykTechnologies/midsommar/v2/pkg/middleware"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestid"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/warnlimit"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog/log"
	"google.golang.org/protobuf/proto"
)

// --- App cache for custom plugin endpoints ---

const appCacheTTL = 30 * time.Second // How long App objects are cached

type cachedAppEntry struct {
	app       *pb.App
	expiresAt time.Time
	// tracingOff: the hub App switched agent tracing off.
	tracingOff bool
}

// pluginAppCache caches pb.App objects by AppID to avoid hitting the DB on every
// authenticated request to a custom plugin endpoint. TTL-based expiry ensures
// changes to App config propagate within a bounded time.
type pluginAppCache struct {
	mu    sync.RWMutex
	items map[uint]*cachedAppEntry
}

var endpointAppCache = &pluginAppCache{items: make(map[uint]*cachedAppEntry)}

func (c *pluginAppCache) get(appID uint) (*pb.App, bool) {
	c.mu.RLock()
	entry, ok := c.items[appID]
	c.mu.RUnlock()
	if !ok || time.Now().After(entry.expiresAt) {
		return nil, false
	}
	return entry.app, true
}

func (c *pluginAppCache) set(appID uint, app *pb.App, tracingOff ...bool) {
	e := &cachedAppEntry{app: app, expiresAt: time.Now().Add(appCacheTTL)}
	if len(tracingOff) > 0 {
		e.tracingOff = tracingOff[0]
	}
	c.mu.Lock()
	c.items[appID] = e
	c.mu.Unlock()
}

// tracingOff reports whether the cached App switched agent tracing off.
func (c *pluginAppCache) tracingOff(appID uint) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	e, ok := c.items[appID]
	return ok && e.tracingOff
}

// appTracingOff reads the hub App's synced tracing settings: true when they
// switch agent tracing off for the App.
func appTracingOff(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	var t struct {
		Enabled *bool `json:"enabled"`
	}
	return json.Unmarshal(raw, &t) == nil && t.Enabled != nil && !*t.Enabled
}

// tracingOff reports whether a plugin endpoint request refused for its
// identity must not be recorded: its App switched agent tracing off, or
// cannot be read. PluginEndpointCapture.RefuseIdentity asks it, about a
// refusal it would record.
func (config *RouterConfig) tracingOff(appID uint) bool {
	if config.Services == nil || config.Services.Management == nil {
		return true
	}
	app, err := config.Services.Management.GetApp(appID)
	return err != nil || app == nil || appTracingOff(app.Tracing)
}

// RequestIDMiddleware gives every request the gateway's request id
// (pkg/requestid). It MUST be the first middleware in the chain so all
// downstream code uses the same id: it is stored in the request context and
// answered in X-Tyk-AI-Request-ID. A client cannot choose it; on the
// gateway's own loopback hop the outer hop's id is kept (proxy.RequestIDs).
// The caller's X-Request-ID is left alone, and recorded as the client
// request id.
func RequestIDMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		requestID, clientID := proxy.RequestIDs(c.Request)
		c.Request = c.Request.WithContext(requestid.WithID(c.Request.Context(), requestID, clientID))
		c.Header(requestid.Header, requestID)

		log.Debug().Ctx(c.Request.Context()).Str("request_id", requestID).Str("path", c.Request.URL.Path).Msg("Request ID for request")

		// Continue processing
		c.Next()
	}
}

// overloadMiddleware applies the overload manager to gin routes: a refused
// request has been answered and the chain stops; an admitted one runs the
// rest of the chain and is released when it returns.
func overloadMiddleware(m *overload.Manager) gin.HandlerFunc {
	return func(c *gin.Context) {
		switch m.Admit(c.Writer, c.Request) {
		case overload.Refused:
			c.Abort()
			return
		case overload.Counted:
			defer m.Release()
		}
		c.Next()
	}
}

// RouterConfig holds configuration for the API router
type RouterConfig struct {
	AuthProvider       auth.AuthProvider
	Services           *services.ServiceContainer
	Gateway            aigateway.Gateway
	PluginManager      PluginManagerInterface
	ReloadCoordinator  *services.ReloadCoordinator
	ModelRouterService *services.ModelRouterService // Enterprise: Model router service
	// DisableManagementAPI leaves /api/v1 unmounted. Set for edge gateways,
	// which are configured by the control plane only.
	DisableManagementAPI bool
	EnableSwagger        bool
	EnableMetrics        bool
	MetricsHandler       http.Handler
	// MetricsPath is the route the metrics handler is mounted on; defaults to
	// "/metrics" when empty.
	MetricsPath string
	// MetricsAuthToken, when set, requires "Authorization: Bearer <token>" on the
	// metrics endpoint. When empty, it is only served if MetricsAllowUnauthenticated is true.
	MetricsAuthToken            string
	MetricsAllowUnauthenticated bool
	// ClientAddress finds the client's address that plugins get; nil is the
	// default of TRUSTED_PROXIES.
	ClientAddress               *clientip.Resolver
	PluginEndpointMaxBodySize   int64         // Max request body for custom plugin endpoints (default 1MB)
	PluginEndpointStreamTimeout time.Duration // Timeout for streaming plugin endpoints (default 5m)
	Version                     string
	BuildHash                   string
	BuildTime                   string
	// Overload, when set, refuses new proxy requests while the gateway is
	// overloaded (see the overload package). Management, health, metrics
	// and plugin endpoints are never refused.
	Overload *overload.Manager
	// PluginAuth authenticates requests to a custom endpoint whose plugin
	// has auth plugins attached (the gateway's CustomAuth hook). Nil leaves
	// those endpoints on app tokens.
	PluginAuth func(r *http.Request, target proxy.AuthTarget, credential, credType string) (proxy.AuthResult, error)
	// TokenAuth authenticates requests to a custom endpoint whose plugin has
	// native token auth on (the gateway's TokenAuth hook), before auth
	// plugins and app tokens (TAS-51).
	TokenAuth func(r *http.Request, target proxy.AuthTarget, authorization string) proxy.TokenAuthResult
	// OnBehalfOfHint is what happens to an X-Tyk-User-Id that is not
	// permitted (proxy.AuthHooks.OnBehalfOfHint), as on the other routes.
	OnBehalfOfHint authidentity.HintMode
	// Agents is the agent registry custom endpoints refuse suspended agent
	// Apps from (TAS-84 znqr.12); nil is the snapshot's
	// (services.InstalledAgents).
	Agents func() *agentregistry.Registry
	// AppProjects is the gateway adapter (its GetAppProject and
	// ProjectsService): custom endpoints apply the project rules of the
	// other routes (proxy.ResolveAppProject) to the App, so a member App of
	// an archived project is refused. Nil applies none.
	AppProjects AppProjectSource
}

// AppProjectSource is the gateway adapter's part the project rules need:
// the projects service, and a request's App with its project fields only
// (one narrow read per request).
type AppProjectSource interface {
	proxy.ProjectsSource
	GetAppProject(ctx context.Context, id uint) (*models.App, error)
}

// errEndpointAppGone: the App of a custom endpoint's request does not exist
// (any more).
var errEndpointAppGone = errors.New("the App does not exist")

// appProjectRefusal applies the project rules every gateway route applies
// (proxy.ResolveAppProject) to a custom endpoint's App, with code, the
// request's X-Tyk-Project (DESIGN D9: it may name only the App's own
// project, and an App charged to no project cannot name one; a gateway
// without projects refuses it). It answers the budget code the request is
// charged to ("" for none), or an error: a *projects.Error refuses it, any
// other means the rules could not be applied (the caller fails closed), and
// errEndpointAppGone that the App does not exist.
func appProjectRefusal(ctx context.Context, src AppProjectSource, appID uint, code string) (string, error) {
	if appID == 0 {
		return "", nil
	}
	var ps projects.Service
	if src != nil {
		ps = src.ProjectsService()
	}
	var app *models.App
	if ps != nil {
		var err error
		if app, err = src.GetAppProject(ctx, appID); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				err = errEndpointAppGone
			}
			return "", err
		}
	} else if code == "" {
		return "", nil // no projects on this gateway, as on the other routes
	}
	res, err := proxy.ResolveAppProject(ctx, ps, app, code)
	if err != nil {
		return "", err
	}
	if res == nil {
		return "", nil
	}
	return res.BudgetCode, nil
}

// endpointPersonalKey resolves the personal key a custom endpoint was called
// with to the user's member App in the project X-Tyk-Project (code) names, or
// in the default one, as the other routes do (proxy.ResolvePersonalKey). It
// answers that App's identity and the project it resolved.
func endpointPersonalKey(ctx context.Context, src AppProjectSource, key *services.TokenValidationResult, code string) (*proxy.AuthIdentity, *projects.Resolution, error) {
	var ps projects.Service
	if src != nil {
		ps = src.ProjectsService()
	}
	cred := key.PersonalCredential()
	res, err := proxy.ResolvePersonalKey(ctx, ps, cred, code)
	if err != nil {
		if _, refused := projects.AsError(err); !refused {
			err = fmt.Errorf("%w: %w", coresvc.ErrCredentialCheckUnavailable, err)
		}
		return nil, nil, err
	}
	if !res.App.IsActive {
		return nil, nil, coresvc.ErrAppInactive
	}
	return proxy.AppKeyIdentity(res.App, cred), res, nil
}

// endpointAppKey is the identity of the App key a custom endpoint was called
// with, as on the other routes: a project member's key names its user.
func endpointAppKey(key *services.TokenValidationResult) *proxy.AuthIdentity {
	if key.App == nil {
		return proxy.AppKeyIdentity(&models.App{ID: key.AppID}, nil)
	}
	return proxy.AppKeyIdentity(services.KeyApp(key.App), nil)
}

// refuseEndpointCredential answers a custom endpoint's refused token, App key
// or personal key that is more than an invalid credential, classified as on
// the other routes (proxy.ClassifyRefusal). The client gets the code; the detail is for the log. It reports
// false, having written nothing, for an invalid credential. warnings limits
// the log lines of a refusal every request repeats.
func refuseEndpointCredential(c *gin.Context, config *RouterConfig, warnings *warnlimit.Limiter, capture proxy.PluginEndpointCapture, pluginID uint, res proxy.TokenAuthResult) bool {
	refusal := proxy.ClassifyRefusal(res.Err)
	switch refusal.Kind {
	case proxy.RefusalInvalid:
		return false
	case proxy.RefusalProject:
		pe := refusal.Project
		if warnings.Allow(fmt.Sprintf("%s/%d/%d", pe.Code, pluginID, res.AppID)) {
			log.Warn().Str("code", string(pe.Code)).Uint("app_id", res.AppID).Uint("plugin_id", pluginID).Msg("project refusal")
		}
		c.JSON(pe.Status, gin.H{"error": string(pe.Code)})
		return true
	case proxy.RefusalCheckUnavailable:
		// A token user's groups that the control plane could not check are
		// logged where they are asked for.
		if !errors.Is(res.Err, coresvc.ErrTokenUserUnavailable) && warnings.Allow(fmt.Sprintf("credential-check/%d", pluginID)) {
			log.Warn().Err(res.Err).Uint("plugin_id", pluginID).Msg("Credential could not be checked; answering 503 on the plugin endpoint")
		}
		// No usable keys of the token's issuer has a reason, and counts by it.
		if res.Reason != "" {
			metrics.RecordTokenAuthRefusal(c.Request.Context(), string(res.Reason), res.IssuerSlug)
		}
		proxy.WriteCredentialCheckUnavailable(c.Writer)
		return true
	case proxy.RefusalAppInactive:
		c.JSON(http.StatusForbidden, gin.H{"error": coresvc.AppInactiveMessage})
		return true
	}
	// The refusing check names the App when it knows it (a suspended agent's
	// JWT-SVID has it only there).
	ie := refusal.Identity
	if ie.AppID == 0 {
		ie = ie.ForApp(res.AppID)
	}
	if warnings.Allow(fmt.Sprintf("%s/%d/%d", ie.Code, pluginID, ie.AppID)) {
		log.Warn().Str("code", ie.Code).Str("reason", ie.Detail).Str("issuer", res.IssuerSlug).Str("client_id", res.ClientID).
			Uint("app_id", ie.AppID).Uint("plugin_id", pluginID).Msg("identity refusal")
	}
	if ch := proxy.IdentityChallenge(ie); ch != "" {
		c.Header("WWW-Authenticate", ch)
	}
	capture.RefuseIdentity(ie, res.Identity, config.tracingOff)
	reportEndpointDenial(c, config, pluginID, ie, res.Identity, false)
	// A refused JWT-SVID has a token refusal's reason too, and counts as one.
	if res.Reason != "" {
		metrics.RecordTokenAuthRefusal(c.Request.Context(), string(res.Reason), res.IssuerSlug)
	}
	c.JSON(ie.Status(), gin.H{"error": ie.Code})
	return true
}

// reportEndpointDenial tells the audit trail of an identity refusal on a
// custom endpoint, if it records it. ignored says the request is served all
// the same (identityaudit.Denial.Ignored).
func reportEndpointDenial(c *gin.Context, config *RouterConfig, pluginID uint, ie *authidentity.Error, id *authidentity.IdentityContext, ignored bool) {
	if config.Services == nil || config.Services.IdentityDenied == nil || !identityaudit.Records(ie) {
		return
	}
	d := identityaudit.New(c.Request.Context(), ie, id)
	d.Ignored = ignored
	d.ResourceType, d.ResourceID = proxy.AuthTargetPlugin, pluginID
	config.Services.IdentityDenied(d)
}

// endpointProjectHeader replaces the client's X-Tyk-Project, however it is
// spelled, in the headers a custom endpoint's plugin gets with budget, the
// code the gateway resolved ("": none), as the other routes strip it before
// the downstream: a plugin never sees an unchecked project code.
func endpointProjectHeader(hdrs map[string]string, budget string) {
	for k := range hdrs {
		if strings.EqualFold(k, projects.HeaderProject) {
			delete(hdrs, k)
		}
	}
	if budget != "" {
		hdrs[projects.HeaderProject] = budget
	}
}

// SetupRouter configures and returns the main application router
func SetupRouter(config *RouterConfig) *gin.Engine {
	// Set Gin to release mode to reduce noise
	gin.SetMode(gin.ReleaseMode)

	// Use gin.New() instead of gin.Default() to control middleware
	// gin.Default() adds Logger and Recovery middleware automatically
	// We only want Recovery (handles panics, without logging headers) - no request logging
	router := gin.New()
	router.Use(middleware.Recovery())

	// CRITICAL: Add request ID middleware FIRST (before all other routes)
	// This ensures ALL requests (gateway, API, health checks) get a canonical request ID
	router.Use(RequestIDMiddleware())

	// For plugins (clientip.FromRequest). gin's own ClientIP believes no proxy.
	_ = router.SetTrustedProxies(nil) // fails only on an address it can't read
	router.Use(config.ClientAddress.Middleware(proxy.LoopbackClientAddress))

	// Health endpoints (no auth required)
	router.GET("/health", handlers.HealthCheck(config.Services))
	router.GET("/ready", handlers.ReadinessCheck(config.Services))
	router.GET("/health/detailed", handlers.GetDetailedHealthStatus(config.Services))

	// Root endpoint
	router.GET("/", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"service":    "microgateway",
			"version":    config.Version,
			"build_hash": config.BuildHash,
			"build_time": config.BuildTime,
			"status":     "running",
		})
	})

	// Management API. An edge gateway gets its configuration from the hub over
	// gRPC, so it serves no /api/v1 at all: anything written there would
	// bypass the hub's governance.
	if config.DisableManagementAPI {
		log.Info().Msg("Management API (/api/v1) disabled: edge gateways are configured by the control plane")
	} else {
		registerManagementRoutes(router, config)
	}

	registerGatewayRoutes(router, config)
	return router
}

// registerManagementRoutes mounts the /api/v1 management API.
func registerManagementRoutes(router *gin.Engine, config *RouterConfig) {
	v1 := router.Group("/api/v1")
	{
		// Public endpoints. There is deliberately no public token-issuing
		// endpoint: tokens are created by an admin (POST /api/v1/tokens) or
		// with -create-admin-token.
		v1.POST("/auth/validate", handlers.ValidateTokenEndpoint(config.Services))

		// Protected management endpoints
		protected := v1.Group("/")
		protected.Use(auth.RequireAuth(config.AuthProvider))
		protected.Use(auth.RequireScopes("admin"))

		// LLM management
		llms := protected.Group("/llms")
		{
			llms.GET("", handlers.ListLLMs(config.Services))
			llms.POST("", handlers.CreateLLM(config.Services))
			llms.GET("/:id", handlers.GetLLM(config.Services))
			llms.PUT("/:id", handlers.UpdateLLM(config.Services))
			llms.DELETE("/:id", handlers.DeleteLLM(config.Services))
			llms.GET("/:id/stats", handlers.GetLLMStats(config.Services))
		}

		// App management
		apps := protected.Group("/apps")
		{
			apps.GET("", handlers.ListApps(config.Services))
			apps.POST("", handlers.CreateApp(config.Services))
			apps.GET("/:id", handlers.GetApp(config.Services))
			apps.PUT("/:id", handlers.UpdateApp(config.Services))
			apps.DELETE("/:id", handlers.DeleteApp(config.Services))

			// LLM associations
			apps.GET("/:id/llms", handlers.GetAppLLMs(config.Services))
			apps.PUT("/:id/llms", handlers.UpdateAppLLMs(config.Services))
		}

		// Budget management (Enterprise only)
		registerBudgetRoutes(protected, config)

		// Token management
		tokens := protected.Group("/tokens")
		{
			tokens.GET("", handlers.ListTokens(config.Services))
			tokens.POST("", handlers.CreateToken(config.Services))
			tokens.DELETE("/:token", handlers.RevokeToken(config.Services))
			tokens.GET("/:token", handlers.GetTokenInfo(config.Services))
		}

		// Analytics
		analytics := protected.Group("/analytics")
		{
			analytics.GET("/events", handlers.GetAnalyticsEvents(config.Services))
			analytics.GET("/events/:id/request", handlers.GetAnalyticsEventRequest(config.Services))
			analytics.GET("/events/:id/response", handlers.GetAnalyticsEventResponse(config.Services))
			analytics.GET("/summary", handlers.GetAnalyticsSummary(config.Services))
			analytics.GET("/costs", handlers.GetCostAnalysis(config.Services))
		}

		// Model Pricing management
		pricing := protected.Group("/pricing")
		{
			pricing.GET("", handlers.ListModelPrices(config.Services))
			pricing.POST("", handlers.CreateModelPrice(config.Services))
			pricing.GET("/:id", handlers.GetModelPrice(config.Services))
			pricing.PUT("/:id", handlers.UpdateModelPrice(config.Services))
			pricing.DELETE("/:id", handlers.DeleteModelPrice(config.Services))
		}

		// Filter management
		filters := protected.Group("/filters")
		{
			filters.GET("", handlers.ListFilters(config.Services))
			filters.POST("", handlers.CreateFilter(config.Services))
			filters.GET("/:id", handlers.GetFilter(config.Services))
			filters.PUT("/:id", handlers.UpdateFilter(config.Services))
			filters.DELETE("/:id", handlers.DeleteFilter(config.Services))
		}

		// LLM-Filter associations (extend existing LLM routes)
		llms.GET("/:id/filters", handlers.GetLLMFilters(config.Services))
		llms.PUT("/:id/filters", handlers.UpdateLLMFilters(config.Services))

		// LLM-Plugin associations (extend existing LLM routes)
		llms.GET("/:id/plugins", handlers.GetLLMPlugins(config.Services))
		llms.PUT("/:id/plugins", handlers.UpdateLLMPlugins(config.Services))

		// Plugin management
		plugins := protected.Group("/plugins")
		{
			plugins.GET("", handlers.ListPlugins(config.Services))
			plugins.POST("", handlers.CreatePlugin(config.Services))
			plugins.GET("/:id", handlers.GetPlugin(config.Services))
			plugins.PUT("/:id", handlers.UpdatePlugin(config.Services))
			plugins.DELETE("/:id", handlers.DeletePlugin(config.Services))
			plugins.POST("/:id/test", handlers.TestPlugin(config.Services))

			// Plugin health endpoints
			plugins.GET("/health", handlers.GetPluginHealth(config.Services))
			plugins.GET("/oci/status", handlers.GetOCIPluginStatus(config.Services))
			plugins.POST("/prewarm", handlers.TriggerPluginPreWarm(config.Services))
		}

		// System management endpoints
		system := protected.Group("/system")
		{
			system.POST("/reload", handlers.ReloadConfiguration(config.Gateway))
			system.GET("/info", handlers.GetSystemInfo(config.Services, config.Version, config.BuildHash, config.BuildTime))
		}

		// Hub-and-spoke management endpoints (TODO: Wire reload coordinator)
		if config.ReloadCoordinator != nil {
			namespace := protected.Group("/namespace")
			{
				namespace.POST("/reload", handlers.InitiateNamespaceReload(config.ReloadCoordinator))
				namespace.GET("/reload/operations", handlers.ListActiveReloadOperations(config.ReloadCoordinator))
				namespace.GET("/reload/:operation_id/status", handlers.GetReloadOperationStatus(config.ReloadCoordinator))
			}

			edge := protected.Group("/edge")
			{
				edge.POST("/reload", handlers.InitiateEdgeReload(config.ReloadCoordinator))
				edge.GET("/status", handlers.GetEdgeInstanceStatus(config.Services))
				edge.GET("/:edge_id/status", handlers.GetSingleEdgeStatus(config.Services))
				edge.GET("/reload/:operation_id/status", handlers.GetReloadOperationStatus(config.ReloadCoordinator))
			}
		}
	}
}

// registerGatewayRoutes mounts the AI gateway, custom plugin endpoints,
// metrics and swagger.
func registerGatewayRoutes(router *gin.Engine, config *RouterConfig) {
	// Gateway endpoints - mount the AI Gateway handler
	// Plugins are now integrated via hooks in the proxy layer, so router is a simple passthrough
	if config.Gateway != nil {
		gateway := router.Group("/")
		if config.Overload != nil {
			gateway.Use(overloadMiddleware(config.Overload))
		}

		log.Debug().Msg("Mounting AI Gateway handler (plugins integrated via hooks)")
		// An unauthenticated MCP request to the edge answers with
		// WWW-Authenticate: Bearer ... resource_metadata="<edge>/.well-known/
		// oauth-protected-resource". Without this mount the edge advertised a
		// document it did not serve, and a client following the metadata got a
		// 404 from gin. The gateway handler already implements the endpoint.
		gateway.Any("/.well-known/*path", gin.WrapH(config.Gateway.Handler()))
		gateway.Any("/llm/*path", gin.WrapH(config.Gateway.Handler()))
		gateway.Any("/tools/*path", gin.WrapH(config.Gateway.Handler()))
		gateway.Any("/datasource/*path", gin.WrapH(config.Gateway.Handler()))
		gateway.Any("/ai/*path", gin.WrapH(config.Gateway.Handler()))
		// Anthropic Messages -> Bedrock bridge (Claude Code). Routing + auth + translation
		// all live inside the gateway handler (proxy.createHandler); the data plane just
		// needs to forward this path prefix, same as /ai/.
		gateway.Any("/anthropic/*path", gin.WrapH(config.Gateway.Handler()))
		// Coding agents signed in at {studio}/x/{agent-type} send their model
		// calls there: the ingress in front routes /x/*/v1/* here (znqr.34).
		gateway.Any("/x/*path", gin.WrapH(config.Gateway.Handler()))
		// Unified router: OpenAI-compatible ingress ({base}/chat/completions,
		// {base}/completions) taking "vendor/model" model strings and dispatching to the
		// matching /ai/{slug}/ shim inside the gateway handler. Distinct from the
		// Enterprise Model Router below, which registers per-router /router/{slug}/ URLs.
		//
		// The prefix comes from the gateway itself rather than being hardcoded: it is
		// configurable (GATEWAY_UNIFIED_ROUTER_PATH) and can be switched off entirely,
		// in which case the gateway reports "" and the data plane mounts nothing.
		if unifiedBasePath := config.Gateway.UnifiedRouterBasePath(); unifiedBasePath != "" {
			log.Debug().Str("path", unifiedBasePath).Msg("Mounting unified router ingress")
			gateway.Any(unifiedBasePath+"/*path", gin.WrapH(config.Gateway.Handler()))
		}

		// Model Router endpoints (Enterprise). Legacy alias of /ai/{router}/v1/...:
		// routing itself happens in the gateway, after auth (ModelRouterResolver).
		if config.ModelRouterService != nil {
			log.Debug().Msg("Mounting Model Router handler (Enterprise)")
			modelRouterHandler := services.NewModelRouterHandler(
				func(w http.ResponseWriter, r *http.Request) {
					// Forward to the gateway handler - the mux.SetURLVars has already set routeId
					config.Gateway.Handler().ServeHTTP(w, r)
				},
			)
			// Mount router endpoints - OpenAI-compatible format (uses GinHandler for proper param extraction)
			gateway.POST("/router/:routerSlug/v1/chat/completions", modelRouterHandler.GinHandler())
			gateway.POST("/router/:routerSlug/v1/completions", modelRouterHandler.GinHandler())
		}
	}

	// Custom plugin endpoints - dispatches /plugins/{pluginName}/... to the owning plugin
	if config.PluginManager != nil {
		log.Debug().Msg("Mounting custom plugin endpoint handler at /plugins/*path")
		router.Any("/plugins/*path", handlePluginEndpoint(config))
	}

	// Metrics endpoint if enabled. Secure by default: requires METRICS_AUTH_TOKEN
	// (bearer auth), or an explicit METRICS_ALLOW_UNAUTHENTICATED=true opt-out
	// (e.g. for in-cluster Prometheus scraping). Otherwise not registered.
	if config.EnableMetrics {
		metricsPath := config.MetricsPath
		if metricsPath == "" {
			metricsPath = "/metrics"
		}
		middleware.RegisterMetricsEndpoint(router, middleware.MetricsEndpointConfig{
			Path:                 metricsPath,
			Handler:              config.MetricsHandler,
			AuthToken:            config.MetricsAuthToken,
			AllowUnauthenticated: config.MetricsAllowUnauthenticated,
			Warn:                 func(msg string) { log.Warn().Msg(msg) },
		})
	}

	// Swagger documentation if enabled
	if config.EnableSwagger {
		router.GET("/swagger/*any", handlers.SwaggerHandler())
	}
}

// respondTokenRefused answers a request to a plugin endpoint whose token was
// refused, in the endpoint's error shape: invalid_token for a JWT, as on the
// other routes (proxy/token_auth.go, refuseToken).
func respondTokenRefused(c *gin.Context) {
	if tokenauth.LooksLikeJWT(c.GetHeader("Authorization")) {
		ie := authidentity.NewError(authidentity.ErrInvalidToken, "")
		c.Header("WWW-Authenticate", proxy.IdentityChallenge(ie))
		c.JSON(ie.Status(), gin.H{"error": ie.Code})
		return
	}
	c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid credential"})
}

// handlePluginEndpoint dispatches HTTP requests to the appropriate plugin's custom endpoint handler.
// URL format: /plugins/{pluginName}/{subPath...}
func handlePluginEndpoint(config *RouterConfig) gin.HandlerFunc {
	agents := config.Agents
	if agents == nil {
		agents = services.InstalledAgents
	}
	resolveAgent := newResolveAgentHook(agents, services.TokenIssuer)
	// Limits the warnings of refusals that repeat on every request, per
	// refusal and plugin.
	refusalWarnings := &warnlimit.Limiter{}
	return func(c *gin.Context) {
		fullPath := c.Request.URL.Path

		// Parse the path into plugin name + sub-path
		pluginName, subPath, ok := plugins.ParsePluginEndpointPath(fullPath)
		if !ok || pluginName == "" {
			c.JSON(http.StatusNotFound, gin.H{"error": "invalid plugin endpoint path"})
			return
		}

		// Defense-in-depth: reject path traversal sequences.
		// Go's net/http and Gin/httprouter already clean ".." from paths before routing,
		// so this is belt-and-suspenders — the path is a string forwarded to the plugin,
		// not used for file operations by the gateway.
		if strings.Contains(subPath, "..") {
			c.JSON(http.StatusBadRequest, gin.H{"error": "path traversal not allowed"})
			return
		}

		method := c.Request.Method

		// Look up route
		route := config.PluginManager.GetEndpointRoute(method, pluginName, subPath)
		if route == nil {
			c.JSON(http.StatusNotFound, gin.H{"error": fmt.Sprintf("no endpoint registered for %s /plugins/%s%s", method, pluginName, subPath)})
			return
		}

		// With agent tracing on, the request is captured as a generic
		// plugin_endpoint span (status and timing; the body is not parsed).
		var capture proxy.PluginEndpointCapture
		c.Request, capture = proxy.BeginPluginEndpointCapture(c.Request, route.PluginID, pluginName)
		defer func() { capture.Finish(c.Writer.Status()) }()

		// Get request ID from context
		requestID := ""
		if rid := c.Request.Context().Value("request_id"); rid != nil {
			requestID, _ = rid.(string)
		}

		// Read request body with size limit (configurable via PLUGIN_ENDPOINT_MAX_BODY_SIZE, default 1MB)
		maxBodySize := config.PluginEndpointMaxBodySize
		if maxBodySize <= 0 {
			maxBodySize = 1 << 20 // 1 MB default
		}
		var body []byte
		if c.Request.Body != nil {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBodySize)
			var err error
			body, err = io.ReadAll(c.Request.Body)
			if err != nil {
				if err.Error() == "http: request body too large" {
					c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request body too large (max 1MB)"})
					return
				}
				log.Error().Err(err).Msg("Failed to read plugin endpoint request body")
				c.JSON(http.StatusBadRequest, gin.H{"error": "failed to read request body"})
				return
			}
		}

		// Collect headers. The client's X-Tyk-Project is not passed on:
		// an authenticated request's is checked and replaced below.
		hdrs := make(map[string]string)
		for k, vals := range c.Request.Header {
			if len(vals) > 0 {
				hdrs[k] = vals[0]
			}
		}
		endpointProjectHeader(hdrs, "")

		// Build path segments from the relative sub-path
		segments := plugins.SplitPathSegments(subPath)

		// Build the endpoint request
		endpointReq := &pb.EndpointRequest{
			Method:       method,
			Path:         fullPath,
			RelativePath: subPath,
			PathSegments: segments,
			Headers:      hdrs,
			Body:         body,
			QueryString:  c.Request.URL.RawQuery,
			RemoteAddr:   clientip.FromRequest(c.Request),
			Host:         c.Request.Host,
			Protocol:     "http",
			Context: &pb.PluginContext{
				RequestId: requestID,
			},
		}

		// Handle authentication if required. A plugin with auth plugins
		// attached is authenticated by them alone, as any other gateway
		// endpoint is; otherwise the same GatewayService.ValidateAPIToken path
		// as the LLM/Tool/Datasource proxy applies.
		if route.RequireAuth {
			var appID uint
			pluginAuthenticated := false
			tokenAuthenticated := false      // native token auth accepted the request
			tokenIssuer := ""                // its issuer's slug
			var identity *proxy.AuthIdentity // who authentication found
			var project *projects.Resolution // the project authentication resolved: a personal key's
			target := proxy.AuthTarget{Kind: proxy.AuthTargetPlugin, ID: route.PluginID, Slug: pluginName}
			// Native token auth first, so that a missing token is refused
			// with its reason too (missing_credential).
			if config.TokenAuth != nil {
				res := config.TokenAuth(c.Request, target, c.GetHeader("Authorization"))
				switch res.Outcome {
				case proxy.TokenAuthUnavailable:
					log.Error().Err(res.Err).Uint("plugin_id", route.PluginID).Msg("Token auth is on for this plugin endpoint but cannot run on this gateway; refusing the request")
					c.JSON(http.StatusServiceUnavailable, gin.H{"error": proxy.TokenAuthUnavailableMessage})
					return
				case proxy.TokenAuthRefused:
					if refuseEndpointCredential(c, config, refusalWarnings, capture, route.PluginID, res) {
						return
					}
					proxy.RecordTokenAuthRefusal(c.Request, target, res.IssuerSlug, res.Reason, res.Err)
					respondTokenRefused(c)
					return
				case proxy.TokenAuthAccepted:
					// A token acting for a user, an agent's (TAS-84
					// znqr.25) or the user's own (R12), is narrowed to the
					// user's entitlements, which name no plugin endpoints:
					// refused, never served as its App's own access.
					if res.ForUserID != 0 || res.UserID != 0 {
						user, detail := res.ForUserID, "the user the agent acts for is not entitled to plugin endpoints"
						if user == 0 {
							user, detail = res.UserID, "the user is not entitled to plugin endpoints"
						}
						ie := authidentity.NewError(authidentity.ErrSubjectNotEntitled, detail).ForApp(res.AppID)
						log.Warn().Str("code", ie.Code).Uint("plugin_id", route.PluginID).Uint("app_id", res.AppID).
							Uint("user_id", user).Bool("agent", res.ForUserID != 0).Str("issuer", res.IssuerSlug).Msg("identity refusal")
						capture.RefuseIdentity(ie, res.Identity, config.tracingOff)
						c.JSON(ie.Status(), gin.H{"error": ie.Code})
						return
					}
					// The App the client is bound to must exist and be
					// active: checked below, once it is loaded.
					appID = res.AppID
					pluginAuthenticated = true
					tokenAuthenticated = true
					tokenIssuer = res.IssuerSlug
					identity = proxy.TokenIdentity(res)
					endpointReq.Subject = res.Subject
					endpointReq.Claims = proxy.TokenAuthClaims(res)
				}
			}
			token := extractBearerToken(c)
			if !pluginAuthenticated && token == "" {
				c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
				return
			}

			if !pluginAuthenticated && config.PluginAuth != nil {
				credType := proxy.CredTypeAPIKey
				if strings.HasPrefix(c.GetHeader("Authorization"), "Bearer ") {
					credType = proxy.CredTypeBearer
				}
				result, err := config.PluginAuth(c.Request, target, token, credType)
				switch {
				case err != nil:
					log.Warn().Err(err).Uint("plugin_id", route.PluginID).Msg("Auth plugins could not be asked; refusing the plugin endpoint request")
					c.JSON(http.StatusServiceUnavailable, gin.H{"error": "authentication is unavailable, retry shortly"})
					return
				case result.Outcome == proxy.AuthRejected:
					c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid credential"})
					return
				case result.Outcome == proxy.AuthAccepted:
					appID = result.AppID
					pluginAuthenticated = true
					identity = proxy.PluginIdentity(result)
					endpointReq.Subject = result.Subject
					endpointReq.Claims = result.Claims
				}
			}

			if !pluginAuthenticated {
				tokenResult, err := config.Services.GatewayService.ValidateAPIToken(token)
				switch {
				case err != nil:
					identity = proxy.AppKeyIdentity(&models.App{}, nil) // a refused agent's; its App is the refusal's
				case tokenResult.PersonalUserID != 0:
					identity, project, err = endpointPersonalKey(c.Request.Context(), config.AppProjects, tokenResult, strings.TrimSpace(c.GetHeader(projects.HeaderProject)))
				default:
					identity = endpointAppKey(tokenResult)
				}
				if err != nil {
					refused := proxy.TokenAuthResult{Err: err}
					if identity != nil {
						refused.Identity = &identity.IdentityContext
					}
					if refuseEndpointCredential(c, config, refusalWarnings, capture, route.PluginID, refused) {
						return
					}
					// The error's text is for the log: it can name an App
					// or a failed lookup.
					log.Debug().Err(err).Uint("plugin_id", route.PluginID).Msg("Custom endpoint: invalid credential")
					c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid credential"})
					return
				}
				appID = identity.AppID
			}

			endpointReq.Authenticated = true
			capture.SetApp(appID)

			// Fetch the full App object for the plugin (cached, 30s TTL)
			var appLoadErr error // set when the App could not be read (not when it does not exist): refused below
			if appID > 0 {
				if cached, ok := endpointAppCache.get(appID); ok {
					endpointReq.App = cached
				} else if config.Services != nil && config.Services.Management != nil {
					dbApp, err := config.Services.Management.GetApp(appID)
					if err != nil {
						log.Warn().Uint("app_id", appID).Err(err).Msg("Failed to fetch app for plugin endpoint auth context")
						if !errors.Is(err, gorm.ErrRecordNotFound) {
							appLoadErr = err
						}
					} else if dbApp != nil {
						metadataMap := make(map[string]string)
						if dbApp.Metadata != nil {
							var rawMeta map[string]interface{}
							if err := json.Unmarshal(dbApp.Metadata, &rawMeta); err == nil {
								for k, v := range rawMeta {
									switch val := v.(type) {
									case string:
										metadataMap[k] = val
									case float64:
										if val == float64(int64(val)) {
											metadataMap[k] = fmt.Sprintf("%d", int64(val))
										} else {
											metadataMap[k] = fmt.Sprintf("%g", val)
										}
									case bool:
										metadataMap[k] = fmt.Sprintf("%t", val)
									case nil:
										metadataMap[k] = ""
									default:
										// Arrays, nested objects → serialize as JSON string
										if b, err := json.Marshal(val); err == nil {
											metadataMap[k] = string(b)
										}
									}
								}
							}
						}

						pbApp := &pb.App{
							Id:            uint32(dbApp.ID),
							Name:          dbApp.Name,
							Description:   dbApp.Description,
							OwnerEmail:    dbApp.OwnerEmail,
							IsActive:      dbApp.IsActive,
							MonthlyBudget: dbApp.MonthlyBudget,
							BudgetPeriod:  dbApp.BudgetPeriod,
							RateLimit:     int32(dbApp.RateLimitRPM),
							Metadata:      metadataMap,
						}

						// Populate plugin resource associations from synced data
						if pbApp.PluginResources, err = appPluginResources(dbApp); err != nil {
							appLoadErr = fmt.Errorf("its plugin resources: %w", err)
						} else {
							endpointAppCache.set(appID, pbApp, appTracingOff(dbApp.Tracing))
							endpointReq.App = pbApp
						}
					}
				} else {
					appLoadErr = errors.New("no App store")
				}
			}

			// An App with agent tracing switched off is not captured.
			if endpointAppCache.tracingOff(appID) {
				capture.Discard()
			}

			// Whatever the credential, its App must exist and be active: the
			// plugin never gets a request without its App. For a token that is
			// a token refusal, a 401 with its reason logged. refuseApp reports
			// whether it refused. An App that could not be read is refused
			// below.
			refuseApp := func(found, active bool) bool {
				if tokenAuthenticated {
					reason, _ := proxy.TokenAuthAppCheck(found, active, nil)
					if reason == "" {
						return false
					}
					proxy.RecordTokenAuthRefusal(c.Request, target, tokenIssuer, reason, nil)
					respondTokenRefused(c)
					return true
				}
				switch {
				case !found:
					c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid credential"})
				case !active:
					c.JSON(http.StatusForbidden, gin.H{"error": coresvc.AppInactiveMessage})
				default:
					return false
				}
				return true
			}
			if appLoadErr == nil && refuseApp(endpointReq.App != nil, endpointReq.App.GetIsActive()) {
				return
			}

			// From here on, the checks and the order of the LLM routes, where
			// the App above is checked while the request authenticates:
			// the request's Agent (TAS-84 znqr.12), its on-behalf-of hint,
			// its project, then what the Agent demands of the request.
			refuse := func(err error) {
				var ie *authidentity.Error
				if errors.As(err, &ie) {
					err = ie.ForApp(appID) // the trace is the caller's App's
				} else if proxy.ClassifyRefusal(err).Kind == proxy.RefusalInvalid {
					err = fmt.Errorf("%w: %w", coresvc.ErrCredentialCheckUnavailable, err)
				}
				if !refuseEndpointCredential(c, config, refusalWarnings, capture, route.PluginID,
					proxy.TokenAuthResult{Err: err, AppID: appID, Identity: &identity.IdentityContext, IssuerSlug: tokenIssuer,
						ClientID: identity.Claims[proxy.ClaimTokenClientID]}) {
					proxy.WriteCredentialCheckUnavailable(c.Writer) // never an empty 200
				}
			}

			// The App could not be read: not a refusal, a 503, for every
			// credential. As on the LLM routes, a token's or an auth
			// plugin's App comes before its Agent.
			appUnreadable := func() bool {
				if appLoadErr != nil {
					refuse(fmt.Errorf("the App %d: %w", appID, appLoadErr))
				}
				return appLoadErr != nil
			}
			if (tokenAuthenticated || pluginAuthenticated) && appUnreadable() {
				return
			}

			// A suspended or revoked Agent, from the actor, the client or
			// the App, is refused; an App key's whether or not its App
			// could be read.
			proxy.ApplyIdentitySources(c.Request, identity, services.InstalledAgentMatcher())
			if err := proxy.ResolveRequestAgent(c.Request, identity, resolveAgent); err != nil {
				refuse(err)
				return
			}

			if appUnreadable() {
				return
			}

			// The on-behalf-of hint (contract R9, znqr.24). The plugin gets
			// the header as it came: only its identity says what it is worth.
			if d := proxy.ApplyOnBehalfOfHint(config.OnBehalfOfHint, c.Request.Header, identity); d != nil {
				if !d.Ignored {
					identity = d.Identity // for the records
					refuse(d.Err)
					return
				}
				reportEndpointDenial(c, config, route.PluginID, d.Err, &d.Identity.IdentityContext, true)
			}

			// The project rules of the other routes: a member App of an
			// archived project is refused, should its key still be on here
			// (the hub switches it off), and X-Tyk-Project must name the
			// App's own project. Fails closed if they cannot run. The
			// plugin and the response get the resolved code. A personal
			// key's project was resolved by these rules already.
			budget := ""
			if project != nil {
				budget = project.BudgetCode
			} else {
				var err error
				if budget, err = appProjectRefusal(c.Request.Context(), config.AppProjects, appID, strings.TrimSpace(c.GetHeader(projects.HeaderProject))); err != nil {
					if errors.Is(err, errEndpointAppGone) {
						refuseApp(false, false)
					} else {
						refuse(err)
					}
					return
				}
			}
			if budget != "" {
				endpointProjectHeader(hdrs, budget)
				c.Header(projects.HeaderProject, budget)
			}

			// The Agent's minimum assurance, and the App of an acting
			// agent that is another one: the plugin gets only the plugin
			// resources that App holds too (TAS-84 znqr.307).
			var acting *database.App
			other, err := proxy.CheckAgent(identity, func(id uint) (*models.App, error) {
				var err error
				if acting, err = endpointAgentApp(config, id); err != nil {
					return nil, err
				}
				return &models.App{ID: acting.ID, IsActive: acting.IsActive}, nil
			})
			if err == nil && other != nil {
				endpointReq.App, err = sharedWithAgent(endpointReq.App, acting)
			}
			if err != nil {
				refuse(err)
				return
			}

			// The identity these checks used, as post-auth plugins get it.
			endpointReq.Context.Identity = authidentitypb.ToProto(identity.Context())
		}

		log.Debug().
			Str("plugin_name", pluginName).
			Uint("plugin_id", route.PluginID).
			Str("method", method).
			Str("sub_path", subPath).
			Bool("stream", route.StreamResponse).
			Bool("require_auth", route.RequireAuth).
			Str("request_id", requestID).
			Msg("Dispatching custom plugin endpoint request")

		// Dispatch to plugin
		if route.StreamResponse {
			handlePluginEndpointStream(c, config, route.PluginID, endpointReq)
		} else {
			handlePluginEndpointUnary(c, config, route.PluginID, endpointReq)
		}
	}
}

// appPluginResources are the plugin resources synced with an App. A list with
// a null entry is an error, so that no caller meets a nil one.
func appPluginResources(app *database.App) ([]*pb.AppPluginResourceAssociation, error) {
	if len(app.PluginResourcesJSON) == 0 {
		return nil, nil
	}
	var out []*pb.AppPluginResourceAssociation
	if err := json.Unmarshal(app.PluginResourcesJSON, &out); err != nil {
		return nil, err
	}
	for _, a := range out {
		if a == nil || slices.Contains(a.Instances, nil) {
			return nil, errors.New("a null entry")
		}
	}
	return out, nil
}

// endpointAgentApp reads what the checks need of the App of a request's acting
// agent, never from the endpoint cache: a grant the agent lost is gone at once.
func endpointAgentApp(config *RouterConfig, id uint) (*database.App, error) {
	if config.Services == nil || config.Services.Management == nil {
		return nil, fmt.Errorf("the App of acting agent %d: no App store", id)
	}
	app, err := config.Services.Management.GetAppGrants(id)
	if err == nil && app == nil {
		err = gorm.ErrRecordNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("the App of acting agent %d: %w", id, err)
	}
	return app, nil
}

// sharedWithAgent returns app with only the plugin resource instances that
// agent holds too. app itself is cached, so it is copied.
func sharedWithAgent(app *pb.App, agent *database.App) (*pb.App, error) {
	held, err := appPluginResources(agent)
	if err != nil {
		return nil, fmt.Errorf("the plugin resources of acting agent %d: %w", agent.ID, err)
	}
	out, _ := proto.Clone(app).(*pb.App)
	out.PluginResources = slices.DeleteFunc(out.PluginResources, func(a *pb.AppPluginResourceAssociation) bool {
		notHeld := func(id string) bool {
			return !slices.ContainsFunc(held, func(h *pb.AppPluginResourceAssociation) bool {
				return h.PluginId == a.PluginId && h.ResourceTypeSlug == a.ResourceTypeSlug && slices.Contains(h.InstanceIds, id)
			})
		}
		a.InstanceIds = slices.DeleteFunc(a.InstanceIds, notHeld)
		a.Instances = slices.DeleteFunc(a.Instances, func(i *pb.AppPluginResourceInstance) bool { return notHeld(i.Id) })
		return len(a.InstanceIds) == 0
	})
	return out, nil
}

// handlePluginEndpointUnary handles a non-streaming plugin endpoint request
func handlePluginEndpointUnary(c *gin.Context, config *RouterConfig, pluginID uint, req *pb.EndpointRequest) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 60*time.Second)
	defer cancel()

	resp, err := config.PluginManager.HandleEndpointRequest(ctx, pluginID, req)
	if err != nil {
		log.Error().Uint("plugin_id", pluginID).Err(err).Msg("Plugin endpoint request failed")
		c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("plugin endpoint error: %v", err)})
		return
	}

	if resp.ErrorMessage != "" {
		statusCode := int(resp.StatusCode)
		if statusCode == 0 {
			statusCode = http.StatusInternalServerError
		}
		c.JSON(statusCode, gin.H{"error": resp.ErrorMessage})
		return
	}

	// Write response headers
	for k, v := range resp.Headers {
		c.Header(k, v)
	}

	statusCode := int(resp.StatusCode)
	if statusCode == 0 {
		statusCode = http.StatusOK
	}

	c.Data(statusCode, c.Writer.Header().Get("Content-Type"), resp.Body)
}

// handlePluginEndpointStream handles a streaming plugin endpoint request (SSE)
func handlePluginEndpointStream(c *gin.Context, config *RouterConfig, pluginID uint, req *pb.EndpointRequest) {
	streamTimeout := config.PluginEndpointStreamTimeout
	if streamTimeout == 0 {
		streamTimeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), streamTimeout)
	defer cancel()

	stream, err := config.PluginManager.HandleEndpointRequestStream(ctx, pluginID, req)
	if err != nil {
		log.Error().Uint("plugin_id", pluginID).Err(err).Msg("Plugin streaming endpoint request failed")
		c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("plugin streaming endpoint error: %v", err)})
		return
	}

	// Get the http.Flusher for streaming
	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "streaming not supported"})
		return
	}

	headersWritten := false

	for {
		chunk, err := stream.Recv()
		if err != nil {
			if err == io.EOF {
				break
			}
			if headersWritten {
				// Already started writing, best effort log
				log.Error().Uint("plugin_id", pluginID).Err(err).Msg("Error during plugin streaming endpoint")
			} else {
				c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("stream error: %v", err)})
			}
			return
		}

		switch chunk.Type {
		case pb.EndpointResponseChunk_HEADERS:
			// Write status code and headers
			for k, v := range chunk.Headers {
				c.Header(k, v)
			}
			statusCode := int(chunk.StatusCode)
			if statusCode == 0 {
				statusCode = http.StatusOK
			}
			c.Status(statusCode)
			flusher.Flush()
			headersWritten = true

		case pb.EndpointResponseChunk_BODY:
			if !headersWritten {
				c.Status(http.StatusOK)
				headersWritten = true
			}
			if len(chunk.Data) > 0 {
				_, writeErr := c.Writer.Write(chunk.Data)
				if writeErr != nil {
					log.Debug().Err(writeErr).Msg("Client disconnected during plugin stream")
					return
				}
				flusher.Flush()
			}

		case pb.EndpointResponseChunk_DONE:
			// Stream complete
			return

		case pb.EndpointResponseChunk_ERROR:
			if !headersWritten {
				c.JSON(http.StatusInternalServerError, gin.H{"error": chunk.ErrorMessage})
			} else {
				log.Error().Str("error", chunk.ErrorMessage).Msg("Error chunk received during plugin stream")
			}
			return
		}
	}
}

// extractBearerToken extracts a Bearer token from the Authorization header or query param.
func extractBearerToken(c *gin.Context) string {
	authHeader := c.GetHeader("Authorization")
	if authHeader == "" {
		return c.Query("token")
	}
	if strings.HasPrefix(authHeader, "Bearer ") {
		return strings.TrimPrefix(authHeader, "Bearer ")
	}
	return authHeader
}
