// internal/services/container.go
package services

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/auth"
	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	"github.com/TykTechnologies/midsommar/v2/pkg/ociplugins"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/services/plugin_security"
	"github.com/rs/zerolog/log"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ServiceContainer holds all application services
type ServiceContainer struct {
	// Database
	DB         *gorm.DB
	Repository *database.Repository
	// WriteDB carries the background writes (analytics events, budget
	// usage); see database.OpenWriter. Nil means DB.
	WriteDB *gorm.DB
	// AnalyticsWriter batches the analytics rows and budget usage onto
	// WriteDB; see StartAnalyticsWriter.
	AnalyticsWriter *AnalyticsWriter
	BudgetLedger    *BudgetLedger

	// Core services
	GatewayService   GatewayServiceInterface
	BudgetService    BudgetServiceInterface
	AnalyticsService AnalyticsServiceInterface

	// Management services
	Management     ManagementServiceInterface
	Token          TokenServiceInterface
	FilterService  FilterServiceInterface
	PluginService  PluginServiceInterface

	// Authentication (simplified)
	AuthProvider auth.AuthProvider

	// Utilities
	Crypto CryptoServiceInterface

	// TokenBindings is an edge's token binding table (TAS-51): the client
	// a token authenticates as is looked up in it. Nil off an edge.
	TokenBindings *TokenBindingStore
	// TokenClients asks the control plane about token clients the edge
	// cannot serve itself (TAS-51 auto-provisioning); nil off an edge.
	TokenClients TokenClientResolver
	// UserProvision asks the control plane to provision a user for a
	// verified token subject this edge has none for (TAS-84 znqr.27,
	// tokenauth.UserProvisionTopic); nil off an edge. It must write on the
	// control stream, never on the edge's event bus: the request carries
	// the user's token, and gateway plugins subscribe to the bus.
	UserProvision func(tokenauth.UserProvisionRequest)
	// TokenUsers has the control plane give a user the groups of a token
	// (TAS-84 znqr.312); nil off an edge.
	TokenUsers TokenUserSyncer
	// IdentityDenied reports a request refused by an identity requirement
	// to the control plane's audit trail (pkg/identityaudit); nil off an
	// edge.
	IdentityDenied func(identityaudit.Denial)
	// AccessTokens asks the control plane about MCP OAuth access tokens
	// minted after the edge's last snapshot (C-H1); nil off an edge.
	AccessTokens AccessTokenResolver
	// ReportedRepositories knows what tyk-ai reported to the control plane
	// (TAS-114); nil off an edge.
	ReportedRepositories *ReportedRepositories

	// Plugin management
	PluginManager         *plugins.PluginManager
	PluginSecurityService plugin_security.Service

	// Model Router (Enterprise feature)
	ModelRouterService *ModelRouterService
	// Semantic Router (Enterprise feature)
	SemanticRouterService *SemanticRouterService

	// Edge identity (populated in edge mode)
	EdgeID        string
	EdgeNamespace string
	// ControlLink, set in edge mode, reports the control endpoint the edge
	// is on and whether its stream is open (for /ready).
	ControlLink func() (endpoint string, connected bool)
	// ConfigSource, set in edge mode, reports where the configuration the
	// edge runs came from ("control" or "last_known_good") and when the
	// edge last had contact with a control plane (zero if never).
	ConfigSource func() (source string, lastControlContact time.Time)
	// CredentialSync, set on an edge with full credential sync
	// (EDGE_CREDENTIAL_SYNC=full, Enterprise), is its synced credential
	// list; nil otherwise.
	CredentialSync *CredentialSync
}

// NewServiceContainer creates a new service container with essential dependencies only
func NewServiceContainer(db *gorm.DB, cfg *config.Config) (*ServiceContainer, error) {
	// Initialize repository
	repo := database.NewRepository(db)

	// Initialize crypto service
	crypto := NewCryptoService(cfg.Security.EncryptionKey)
	setAgentTracingKeyCrypto(crypto)

	// API tokens are stored and looked up as hashes made with
	// ENCRYPTION_KEY. Rows written by a version that stored the tokens
	// themselves are converted now, before anything looks one up.
	if err := prepareAPITokenHashing(db, cfg.Security.EncryptionKey); err != nil {
		return nil, err
	}

	// Initialize auth provider (no caching)
	authProvider := auth.NewTokenAuthProvider(db)

	// Initialize management services first (needed for plugin manager)
	management := NewManagementService(db, repo, crypto)
	tokenService := NewTokenService(authProvider)
	filterService := NewFilterService(db, repo)
	pluginService := NewPluginService(db, repo)

	// Initialize Plugin Security service (ENT: full security enforcement, CE: stub allowing all operations)
	pluginSecurityService := newPluginSecurityService(cfg)

	// Create plugin service adapter to break circular dependency
	pluginServiceAdapter := NewPluginServiceAdapter(pluginService)
	pluginServiceAdapter.SetCrypto(crypto)
	pluginServiceAdapter.SetManagementService(management) // Enable LLM-based plugin pre-warming

	// Initialize plugin manager with OCI support if configured
	pluginManager := newPluginManager(cfg, pluginServiceAdapter, pluginSecurityService)
	var err error

	// Load global data collection plugins if configured
	if cfg.Plugins.ConfigPath != "" || cfg.Plugins.ConfigServiceURL != "" {
		log.Debug().Str("config_path", cfg.Plugins.ConfigPath).Msg("Loading global data collection plugins in service container...")
		
		// Load plugin configuration
		ctx := context.Background()
		if err = cfg.LoadPluginConfig(ctx); err != nil {
			log.Error().Err(err).Msg("Failed to load plugin configuration")
		} else {
			log.Debug().Int("count", len(cfg.Plugins.DataCollectionPlugins)).Msg("Plugin configurations loaded in service container")
			
			if len(cfg.Plugins.DataCollectionPlugins) > 0 {
				// Load global plugins
				if err := pluginManager.LoadGlobalDataCollectionPlugins(cfg.Plugins.DataCollectionPlugins); err != nil {
					log.Error().Err(err).Msg("Failed to load global data collection plugins")
				} else {
					log.Debug().Int("count", len(cfg.Plugins.DataCollectionPlugins)).Msg("Global data collection plugins loaded in service container")
				}
			} else {
				log.Debug().Msg("No data collection plugins configured")
			}
		}
	} else {
		log.Debug().Msg("No plugin configuration specified - skipping data collection plugins")
	}

	// Pre-warm OCI plugins during startup
	if err = pluginManager.PreWarmOCIPlugins(context.Background()); err != nil {
		log.Error().Err(err).Msg("Failed to pre-warm OCI plugins during startup")
		// Don't fail startup, but log the error for investigation
	}

	// Initialize core services with plugin manager support
	gatewayService := NewDatabaseGatewayService(db, repo)
	budgetService := NewDatabaseBudgetService(db, repo, pluginManager)
	analyticsService := NewDatabaseAnalyticsService(db, repo, cfg.Analytics)

	// Create microgateway management server for plugin service broker
	managementServer := NewMicrogatewayManagementServer(
		db,
		gatewayService,
		budgetService,
		management,
		crypto,
	)

	managementServer.SetStoreRequestBodies(cfg.Analytics.StoreRequestBodies)

	// Connect management server to plugin manager for bidirectional plugin communication
	pluginManager.SetManagementServer(managementServer)
	log.Debug().Msg("✅ Management server connected to plugin manager - plugins can now access service API")

	// Initialize Model Router Service (Enterprise feature)
	modelRouterService := NewModelRouterService(db)
	// Load routers from database - namespace will be empty for standalone mode
	if err := modelRouterService.LoadRouters(cfg.HubSpoke.EdgeNamespace); err != nil {
		log.Warn().Err(err).Msg("Failed to load model routers (Enterprise feature may not be enabled)")
		// Don't fail - model routers are optional
	} else {
		log.Debug().Int("router_count", modelRouterService.GetRouterCount()).Msg("Model routers loaded")
	}
	semanticRouterService := NewSemanticRouterService(db)
	if err := semanticRouterService.LoadRouters(cfg.HubSpoke.EdgeNamespace); err != nil {
		log.Warn().Err(err).Msg("Failed to load semantic routers")
	}

	return &ServiceContainer{
		DB:         db,
		Repository: repo,

		GatewayService:   gatewayService,
		BudgetService:    budgetService,
		AnalyticsService: analyticsService,

		Management:     management,
		Token:          tokenService,
		FilterService:  filterService,
		PluginService:  pluginService,

		AuthProvider: authProvider,
		Crypto:       crypto,

		PluginManager:         pluginManager,
		PluginSecurityService: pluginSecurityService,

		// Model Router (Enterprise feature)
		ModelRouterService:    modelRouterService,
		SemanticRouterService: semanticRouterService,

		// Edge identity from config (populated in edge mode)
		EdgeID:        cfg.HubSpoke.EdgeID,
		EdgeNamespace: cfg.HubSpoke.EdgeNamespace,
	}, nil
}

// StartBackgroundTasks starts minimal essential tasks only
func (sc *ServiceContainer) StartBackgroundTasks(ctx context.Context) {
	log.Debug().Msg("Starting essential background tasks")
	
	// Only start token cleanup (essential for security)
	if tokenAuthProvider, ok := sc.AuthProvider.(*auth.TokenAuthProvider); ok {
		go func() {
			sc.startTokenCleanup(ctx, tokenAuthProvider)
		}()
	}

	log.Debug().Msg("Essential background tasks started")
}

// StopBackgroundTasks stops background tasks gracefully  
func (sc *ServiceContainer) StopBackgroundTasks() {
	log.Debug().Msg("Stopping background tasks")
	// Token cleanup will stop when context is cancelled
}

// Cleanup performs final cleanup of all services
func (sc *ServiceContainer) Cleanup() {
	log.Debug().Msg("Starting service container cleanup")

	// Write what the analytics writer still holds.
	if sc.AnalyticsWriter != nil {
		sc.AnalyticsWriter.Stop()
	}

	log.Debug().Msg("Service container cleanup completed")
}

// writeDBSetter is implemented by services that can move their background
// writes to the writer handle.
type writeDBSetter interface {
	SetWriteDB(*gorm.DB)
}

// SetWriteDB routes the background writes of the analytics handler and the
// budget service to w (see database.OpenWriter).
func (sc *ServiceContainer) SetWriteDB(w *gorm.DB) {
	sc.WriteDB = w
	if s, ok := sc.BudgetService.(writeDBSetter); ok {
		s.SetWriteDB(w)
	}
}

// ledgerSetter is implemented by budget services that can record usage in
// the ledger.
type ledgerSetter interface {
	SetLedger(*BudgetLedger)
}

// spendStorer is implemented by budget services with budgets whose spend the
// writer stores.
type spendStorer interface {
	spendSources() []spendSource
}

// StartAnalyticsWriter starts the single writer for analytics rows and budget
// usage on the writer handle, and moves the budget service's usage recording
// to an in-memory ledger that the writer flushes. Call it after SetWriteDB.
func (sc *ServiceContainer) StartAnalyticsWriter(acfg *config.AnalyticsConfig) {
	queueSize, batchSize, interval := 0, 0, time.Duration(0)
	if acfg != nil {
		queueSize, batchSize, interval = acfg.WriterQueueSize, acfg.WriterBatchSize, acfg.WriterFlushInterval
	}
	w := NewAnalyticsWriter(sc.Writer(), queueSize, batchSize, interval)
	if acfg != nil {
		// Evaluated on every retention pass: the pulse is loaded after
		// the writer starts.
		analytics := *acfg
		pm := sc.PluginManager
		w.SetRetention(func() int {
			return analytics.EffectiveRetentionDays(pm != nil && pm.HasAnalyticsPulse())
		})
	}
	ledger := NewBudgetLedger(sc.DB)
	w.SetLedger(ledger)
	if s, ok := sc.BudgetService.(spendStorer); ok {
		w.SetBudgetSpend(s.spendSources()...)
	} else {
		w.SetBudgetSpend(edgeLLMBudgetSpend, edgeIdentityBudgets)
	}
	w.SetSessionSpends(edgeSessionSpends)
	if s, ok := sc.BudgetService.(ledgerSetter); ok {
		s.SetLedger(ledger)
	}
	edgeBudgetLedger.Store(ledger)
	w.Start()
	sc.AnalyticsWriter = w
	sc.BudgetLedger = ledger
}

// Writer returns the handle for background writes: WriteDB, or DB when none
// was set.
func (sc *ServiceContainer) Writer() *gorm.DB {
	if sc.WriteDB != nil {
		return sc.WriteDB
	}
	return sc.DB
}

// GetEdgeID returns the edge ID (for plugin context)
func (sc *ServiceContainer) GetEdgeID() string {
	return sc.EdgeID
}

// GetEdgeNamespace returns the edge namespace (for plugin context)
func (sc *ServiceContainer) GetEdgeNamespace() string {
	return sc.EdgeNamespace
}

// GetGatewayService returns the gateway service (for plugin middleware interface)
func (sc *ServiceContainer) GetGatewayService() GatewayServiceInterface {
	return sc.GatewayService
}

// Health reports whether the gateway can serve at all: today, whether its
// database answers. It is what /ready fails on.
//
// It does not look at plugins. A plugin that has failed to load, or is still
// loading, affects the LLMs it is attached to and no others: requests to
// those LLMs are refused (503 plugin_load_failed) and every other LLM is
// served. That is a steady state a gateway can be in for hours (a missing
// signature key, a source PLUGINS_ALLOWED_SOURCES refuses, an unreachable
// grpc:// host, an edge on its last-known-good configuration). Failing
// readiness on it made Kubernetes take every pod of the edge out of the
// Service, since they all have the same configuration, and turned one LLM's
// plugin fault into an outage of all LLMs. Plugin state is reported by
// PluginsReady and in /ready's body.
func (sc *ServiceContainer) Health() error {
	// Check database health
	if err := database.IsHealthy(sc.DB); err != nil {
		return fmt.Errorf("database unhealthy: %w", err)
	}

	if sc.PluginManager != nil {
		// Check OCI plugin system health if enabled
		if ociClient := sc.PluginManager.GetOCIClient(); ociClient != nil {
			ociStats := sc.PluginManager.GetOCIStats()
			if enabled, ok := ociStats["enabled"].(bool); ok && enabled {
				// Add OCI-specific health checks here if needed
				log.Debug().Interface("oci_stats", ociStats).Msg("OCI plugin system health check")
			}
		}
	}

	return nil
}

// PluginsReady reports whether every plugin the gateway tracks has loaded:
// an error says how many have failed or are still loading. It does not
// decide readiness (see Health); the detailed health status reports it.
func (sc *ServiceContainer) PluginsReady() error {
	if sc.PluginManager == nil || sc.PluginManager.IsAllPluginsReady() {
		return nil
	}
	healthSummary := sc.PluginManager.GetPluginHealthSummary()
	if failedCount, ok := healthSummary["failed_plugins"].(int); ok && failedCount > 0 {
		return fmt.Errorf("plugin health check failed: %d plugins failed", failedCount)
	}
	if loadingCount, ok := healthSummary["loading_plugins"].(int); ok && loadingCount > 0 {
		return fmt.Errorf("plugin health check failed: %d plugins still loading", loadingCount)
	}
	return nil
}

// GetStats returns basic statistics about services
func (sc *ServiceContainer) GetStats() map[string]interface{} {
	stats := make(map[string]interface{})

	// Auth provider stats
	if tokenAuthProvider, ok := sc.AuthProvider.(*auth.TokenAuthProvider); ok {
		if tokenStats, err := tokenAuthProvider.GetStats(); err == nil {
			stats["tokens"] = tokenStats
		}
	}

	// Analytics stats
	if analyticsService, ok := sc.AnalyticsService.(*DatabaseAnalyticsService); ok {
		stats["analytics"] = analyticsService.GetStats()
	}

	return stats
}

// startTokenCleanup runs periodic cleanup of expired tokens
func (sc *ServiceContainer) startTokenCleanup(ctx context.Context, provider *auth.TokenAuthProvider) {
	ticker := time.NewTicker(1 * time.Hour) // Cleanup every hour
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := provider.CleanupExpiredTokens(); err != nil {
				log.Error().Err(err).Msg("Failed to cleanup expired tokens")
			} else {
				log.Debug().Msg("Cleaned up expired tokens")
			}
		}
	}
}
// newPluginManager builds the plugin manager every service container uses:
// OCI support when configured (with the security service that verifies
// signatures) and this gateway's plugin source policy, both in place before
// any plugin loads.
func newPluginManager(cfg *config.Config, pluginService plugins.PluginServiceInterface, securityService plugin_security.Service) *plugins.PluginManager {
	var pluginManager *plugins.PluginManager
	if cfg.OCIPlugins.CacheDir != "" {
		// OCI support enabled
		ociConfig := cfg.OCIPlugins.ToOCIConfig()
		var err error
		pluginManager, err = plugins.NewPluginManagerWithOCI(pluginService, ociConfig, securityService)
		if err != nil {
			log.Error().Err(err).Msg("Failed to initialize OCI plugin support, using standard plugin manager")
			pluginManager = plugins.NewPluginManager(pluginService)
		} else {
			log.Debug().
				Str("cache_dir", ociConfig.CacheDir).
				Int("public_keys", len(ociConfig.DefaultPublicKeys)).
				Bool("require_signature", ociConfig.RequireSignature).
				Msg("OCI plugin support enabled")
		}
	} else {
		// Standard plugin manager
		pluginManager = plugins.NewPluginManager(pluginService)
		log.Debug().Msg("OCI plugin support disabled - using standard plugin manager")
	}
	pluginManager.SetSourcePolicy(cfg.Plugins.SourcePolicy)
	pluginManager.SetGRPCHostValidator(securityService)
	return pluginManager
}

// newPluginSecurityService builds the plugin security service (ENT: full
// security enforcement, CE: the community stub) every service container
// gives its plugin manager.
func newPluginSecurityService(cfg *config.Config) plugin_security.Service {
	var ociLibConfig *ociplugins.OCIConfig
	if cfg.OCIPlugins.CacheDir != "" {
		ociLibConfig = cfg.OCIPlugins.ToOCIConfig()
	}
	return plugin_security.NewService(&plugin_security.Config{
		OCIConfig:                  ociLibConfig,
		AllowInternalNetworkAccess: os.Getenv("ALLOW_INTERNAL_NETWORK_ACCESS") == "true",
		SourcePolicy:               cfg.Plugins.SourcePolicy,
	})
}
