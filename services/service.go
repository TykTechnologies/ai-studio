package services

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/ociplugins"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/services/edge_management"
	"github.com/TykTechnologies/midsommar/v2/services/entitlements"
	"github.com/TykTechnologies/midsommar/v2/services/governed_metadata"
	"github.com/TykTechnologies/midsommar/v2/services/group_access"
	"github.com/TykTechnologies/midsommar/v2/services/licensing"
	"github.com/TykTechnologies/midsommar/v2/services/log_export"
	"github.com/TykTechnologies/midsommar/v2/services/model_router"
	"github.com/TykTechnologies/midsommar/v2/services/semantic_router"
	"github.com/TykTechnologies/midsommar/v2/services/plugin_security"
	"github.com/TykTechnologies/midsommar/v2/services/team_budget"
	"github.com/TykTechnologies/midsommar/v2/services/tykmcp"
	"github.com/TykTechnologies/midsommar/v2/services/webhooks"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
	"github.com/TykTechnologies/midsommar/v2/services/workspaces"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

type Service struct {
	DB     *gorm.DB
	// brandingAssets is this replica's copy of the uploaded logo and
	// favicon (branding_assets.go).
	brandingAssets brandingAssetCache
	// tokenAuthEndpoints is this Service's copy of the endpoints with token
	// auth on, for its embedded gateway (token_auth_embedded.go).
	tokenAuthEndpoints embeddedTokenAuthCache
	Budget budget.Service
	// identityAlerts are the alerts of the budgets per signed-in user and
	// agent type (identity_budget_alerts.go).
	identityAlerts identityBudgetAlerts
	// TeamBudget is the team (Group) budget feature (Enterprise). It takes
	// part in every Budget check; see InitBudgets.
	TeamBudget          team_budget.Service
	// Projects is billable projects (Enterprise; CE: 402 stub). Built by
	// InitBudgets with the budget services; use ProjectsService(), which
	// also covers hand-built Services.
	Projects            projects.Service
	GroupAccessService  group_access.Service
	NotificationService *NotificationService
	LogExportService    log_export.Service
	// Hub-and-Spoke Services
	EdgeService           *EdgeService
	NamespaceService      *NamespaceService
	EdgeManagementService edge_management.Service
	PluginService         *PluginService
	PluginManifestService *PluginManifestService
	AIStudioPluginManager *AIStudioPluginManager
	// PluginSecurityService verifies OCI plugin signatures; every OCI client
	// gets it (NewOCIPluginClient). Nil when OCI is not configured.
	PluginSecurityService plugin_security.Service
	// PluginResourceRPC creates plugin resource instances from approved
	// submissions. Defaults to AIStudioPluginManager; tests inject a fake.
	PluginResourceRPC    ResourceInstanceCreator
	PluginMetadataLoader *PluginMetadataLoader
	MarketplaceService    *MarketplaceService
	// PluginUpgradeService is built on first use by the API; tests inject their own.
	PluginUpgradeService *PluginUpgradeService
	// Object Hooks
	HookRegistry *HookRegistry
	HookManager  *HookManager
	// System Events
	EventBus     eventbridge.Bus
	SystemEvents *SystemEventEmitter
	// Licensing (set after creation via SetLicensingService)
	LicensingService licensing.Service
	// Model Router (Enterprise)
	ModelRouterService model_router.Service
	// Semantic Router (Enterprise)
	SemanticRouterService semantic_router.Service
	// Governed Metadata (Enterprise)
	GovernedMetadataService governed_metadata.Service
	// Sync Status (Hub-and-Spoke)
	SyncStatusService *SyncStatusService
	// Role-based access control (ENT: roles and bindings, CE: admin-or-not stub)
	RBAC rbac.Service
	// Workspaces management (ENT; CE: 402 stub). Use WorkspacesService(),
	// which also covers hand-built Services.
	Workspaces workspaces.Service
	// Entitlements applies license limits and App quotas (ENT); the CE stub
	// allows everything. Use EntitlementsService(), which also covers
	// hand-built Services.
	Entitlements entitlements.Service
	// Webhooks (Enterprise; set by InitWebhooks once the event bus is wired)
	Webhooks webhooks.Service
	// webhooksRequireDifferentApprover is the Webhooks configuration's
	// RequireDifferentApprover (InitWebhooks).
	webhooksRequireDifferentApprover bool
	// AgentTracing is Agent Call Tracing (Enterprise; set by InitAgentTracing)
	AgentTracing agenttracing.Service
	// AgentTraceRetention is how long trace metadata is kept (set by
	// InitAgentTracing); 0 = not known.
	AgentTraceRetention time.Duration
	// agentTracingStarted is set once the start gate passed and the service
	// started; SyncAgentTracingLicence acts only then.
	agentTracingStarted atomic.Bool
	// TykMCP is the Tyk Dashboard MCP integration (Enterprise; set by
	// InitTykMCP once the event bus is wired)
	TykMCP tykmcp.Service
	// tykMCPHost is the host application's Dashboard connection, passed to
	// the TykMCP service InitTykMCP builds.
	tykMCPHost *tykmcp.HostConnection

	// defaultWorkspaceID caches the Default workspace's id (0: not loaded
	// yet); see DefaultWorkspaceID.
	defaultWorkspaceID atomic.Uint64

	// auditService is the audit trail owned by the API and attached through
	// SetAuditService so background services (webhooks) can record non-HTTP
	// actions. Guarded because the API is built after plugins have started.
	auditMu      sync.RWMutex
	auditService audit.Service

	// behaviours caches the budget settings (BudgetBehaviour).
	behaviours budgetBehaviourCache

	// promptTemplates serves approved prompt templates to the request
	// guardrails; built on first use (PromptTemplateSource).
	promptTemplatesOnce sync.Once
	promptTemplates     *PromptTemplateSource

	// guardrailExceptionHits records guardrail exception hits; built on
	// first use (GuardrailExceptionHits).
	guardrailExceptionHitsOnce sync.Once
	guardrailExceptionHits     *GuardrailExceptionHits

	// guardrailExceptionSource serves approved guardrail exceptions to the
	// request guardrails; built on first use (GuardrailExceptionSource).
	guardrailExceptionSourceOnce sync.Once
	guardrailExceptionSource     *GuardrailExceptionSource
}

// SetAuditService attaches the audit trail. Called by api.SetAuditService.
func (s *Service) SetAuditService(a audit.Service) {
	s.auditMu.Lock()
	s.auditService = a
	s.auditMu.Unlock()
}

// Audit returns the attached audit trail, or nil before the API is built
// (and always nil in proxy-only mode). Callers must handle nil.
func (s *Service) Audit() audit.Service {
	s.auditMu.RLock()
	defer s.auditMu.RUnlock()
	return s.auditService
}

// InitBudgets (re)builds the App/LLM budget service and the team budget
// service around the given notification service, and has the former consult
// the latter on every check. main calls it again once SMTP is configured, and
// must hand the resulting Budget to the proxy so both share one cache.
func (s *Service) InitBudgets(notifier *NotificationService) {
	s.identityAlerts.setNotifier(notifier)
	s.Budget = budget.NewService(s.DB, notifier)
	s.TeamBudget = team_budget.NewService(team_budget.Deps{
		DB:       s.DB,
		Bus:      func() eventbridge.Bus { return s.EventBus },
		Notifier: notifier,
		Audit:    s.Audit,
		NodeID:   "control",
	})
	if ta, ok := s.Budget.(budget.TeamAware); ok {
		ta.SetTeamChecker(s.TeamBudget)
	}
	for _, b := range []any{s.Budget, s.TeamBudget} {
		if ba, ok := b.(budget.BehaviourAware); ok {
			ba.SetBehaviourSource(s)
		}
	}
	s.Projects = s.newProjects(notifier)
}

// newProjects builds the projects service around the given notification
// service (nil: no notifications), and hands it to the budget service as
// its project checker.
func (s *Service) newProjects(notifier *NotificationService) projects.Service {
	deps := projects.Deps{
		DB:     s.DB,
		Bus:    func() eventbridge.Bus { return s.EventBus },
		Audit:  s.Audit,
		Authz:  s.Authz,
		NodeID: "control",

		ValidateAssets: s.ValidateProjectAssets,
		MemberApps:     s,
		PersonalKeys:   s,

		ApplyMemberAppBudgets: s.ApplyMemberAppBudgets,
	}
	if sp, ok := s.Budget.(budget.ProjectSpender); ok {
		deps.Spend = sp
	}
	if notifier != nil {
		deps.Notifier = notifier
	}
	p := projects.NewService(deps)
	// Project ceilings: the projects service supplies them, the budget
	// service enforces them (Enterprise; DESIGN section 8).
	if pa, ok := s.Budget.(budget.ProjectAware); ok {
		if pc, ok := p.(budget.ProjectChecker); ok {
			pa.SetProjectChecker(pc)
		}
	}
	return p
}

// ProjectsService returns the projects service; InitBudgets sets it, and a
// hand-built Service (tests) gets one on first use (not concurrency-safe:
// only hand-built Services reach the lazy path).
func (s *Service) ProjectsService() projects.Service {
	if s.Projects == nil {
		s.Projects = s.newProjects(s.NotificationService)
	}
	return s.Projects
}

// WebhooksRequireDifferentApprover reports whether the webhooks service was
// built to refuse a target's approval by its submitter.
func (s *Service) WebhooksRequireDifferentApprover() bool {
	return s.webhooksRequireDifferentApprover
}

// InitWebhooks builds the webhooks service (Enterprise implementation when
// linked in, community stub otherwise). Call after SetEventBus so ingestion
// can subscribe; the audit trail is looked up lazily through Audit().
func (s *Service) InitWebhooks(cfg config.WebhooksConfig, version string) {
	if s.Webhooks != nil {
		s.Webhooks.Stop()
	}
	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "studio"
	}
	s.webhooksRequireDifferentApprover = cfg.RequireDifferentApprover
	s.Webhooks = webhooks.NewService(webhooks.Deps{
		DB:       s.DB,
		Bus:      s.EventBus,
		Notifier: s.NotificationService,
		Audit:    s.Audit,
		Config:   cfg,
		NodeID:   fmt.Sprintf("%s-%d", hostname, os.Getpid()),
		Version:  version,
	})
	if webhooks.IsEnterpriseAvailable() {
		logger.Info("Webhooks service initialized")
	}
}

// InitAgentTracing applies the Agent Call Tracing start gate (Enterprise
// implementation linked in, licence valid, AGENT_TRACING_ENABLED) and starts
// the service. Call after SetLicensingService. When the gate is closed the
// result is inert and the gateway's capture flag stays off.
func (s *Service) InitAgentTracing(ctx context.Context, cfg config.AgentTracingConfig, nodeID, version string) {
	s.agentTracingStarted.Store(false)
	if s.AgentTracing != nil {
		s.AgentTracing.Stop()
	}
	var licenseValid func() bool
	if s.LicensingService != nil {
		licenseValid = s.LicensingService.IsValid
	}
	s.AgentTraceRetention = time.Duration(cfg.MetadataRetentionDays) * 24 * time.Hour
	s.AgentTracing = agenttracing.NewService(agenttracing.Deps{
		DB:           s.DB,
		Config:       cfg,
		LicenseValid: licenseValid,
		Audit:        s.Audit,
		Bus:          func() eventbridge.Bus { return s.EventBus },
		NodeID:       nodeID,
		Version:      version,
	})
	// Capture turns on only after the Enterprise service started (keys,
	// sealer and content pipeline installed), never before.
	if !agenttracing.GateOpen(s.AgentTracing) {
		return
	}
	if err := s.AgentTracing.Start(ctx); err != nil {
		logger.Errorf("Agent Call Tracing failed to start; capture stays off: %v", err)
		return
	}
	agenttrace.SetEnabled(true)
	s.agentTracingStarted.Store(true)
	logger.Info("Agent Call Tracing service started")
}

// SyncAgentTracingLicence keeps capture in step with the Enterprise licence
// after start-up (jyx.56): capture stops while the licence is not valid and
// resumes once a renewed one is (no restart). The standalone binaries exit
// when a periodic re-check fails, so this matters to an embedding host that
// keeps Studio running (Options.OnLicenceInvalid). Only a service the start
// gate started is affected; the stored traces and the API stay as they are.
func (s *Service) SyncAgentTracingLicence() {
	if !s.agentTracingStarted.Load() || s.LicensingService == nil {
		return
	}
	valid := s.LicensingService.IsValid()
	if agenttrace.Enabled() == valid {
		return
	}
	agenttrace.SetEnabled(valid)
	if valid {
		logger.Info("Enterprise licence valid again; Agent Call Tracing capture resumed")
	} else {
		logger.Warn("Enterprise licence no longer valid; Agent Call Tracing capture stopped")
	}
}

// InitTykMCP builds the Tyk Dashboard MCP integration service (Enterprise
// implementation when linked in, community stub otherwise). Call after
// SetEventBus; the audit trail is looked up lazily through Audit().
func (s *Service) InitTykMCP(cfg config.TykMCPConfig, version string) {
	if s.TykMCP != nil {
		s.TykMCP.Stop()
	}
	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "studio"
	}
	s.TykMCP = tykmcp.NewService(tykmcp.Deps{
		DB:       s.DB,
		Bus:      s.EventBus,
		Notifier: s.NotificationService,
		Audit:    s.Audit,
		Config:   cfg,
		NodeID:   fmt.Sprintf("%s-%d", hostname, os.Getpid()),
		Version:  version,
		Host:     s.tykMCPHost,
	})
	if tykmcp.IsEnterpriseAvailable() {
		logger.Info("Tyk MCP integration service initialized")
	}
}

// SetTykMCPHost sets the Dashboard connection the host application
// provides; InitTykMCP hands it to the service it builds.
func (s *Service) SetTykMCPHost(h *tykmcp.HostConnection) {
	s.tykMCPHost = h
}

func NewService(db *gorm.DB) *Service {
	return NewServiceWithOCI(db, nil)
}

func NewServiceWithOCI(db *gorm.DB, ociConfig *ociplugins.OCIConfig) *Service {
	secrets.SetDBRef(db)
	notificationService := NewNotificationService(db, "", "", 0, "", "", nil) // SMTP will be configured when needed
	groupAccessSvc := group_access.NewService(db)
	modelRouterSvc := model_router.NewService(db)

	// Initialize log export service with storage path from configuration
	appConf := config.Get("")
	logExportSvc := log_export.NewService(db, notificationService, appConf.ExportStoragePath, appConf.SiteURL)

	// Initialize hub-and-spoke services
	edgeService := NewEdgeService(db)
	namespaceService := NewNamespaceService(db, edgeService)
	edgeManagementService := edge_management.NewService(db)
	syncStatusService := NewSyncStatusService(db)
	if err := EnsurePendingChangeIndexes(db); err != nil {
		logger.Warnf("Could not create pending-change indexes: %v", err)
	}

	// Initialize plugin services with OCI support
	var pluginService *PluginService
	var pluginManifestService *PluginManifestService
	var err error

	var ociClient *ociplugins.OCIPluginClient
	var aiStudioPluginManager *AIStudioPluginManager

	// Build the plugin security service before any OCI client, so every
	// client verifies signatures through it (CE: the community stub).
	var secService plugin_security.Service
	if ociConfig != nil {
		secService = plugin_security.NewService(&plugin_security.Config{
			OCIConfig:                  ociConfig,
			AllowInternalNetworkAccess: os.Getenv("ALLOW_INTERNAL_NETWORK_ACCESS") == "true",
			SourcePolicy:               appConf.PluginSourcePolicy,
		})
	}

	if ociConfig != nil {
		// Create plugin service with OCI support
		pluginService, err = NewPluginServiceWithOCI(db, ociConfig)
		if err != nil {
			// Fallback to basic plugin service if OCI setup fails
			pluginService = NewPluginService(db)
			pluginManifestService = NewPluginManifestService(db, nil)
			aiStudioPluginManager = NewAIStudioPluginManager(db, nil)
		} else {
			// Create OCI client and services with OCI support
			ociClient = newSecuredOCIClient(ociConfig, secService)
			pluginManifestService = NewPluginManifestService(db, ociClient)
			aiStudioPluginManager = NewAIStudioPluginManager(db, ociClient)
		}
	} else {
		// No OCI support
		pluginService = NewPluginService(db)
		pluginManifestService = NewPluginManifestService(db, nil)
		aiStudioPluginManager = NewAIStudioPluginManager(db, nil)
	}

	// Wire up manifest service to plugin manager for auto-manifest functionality
	if aiStudioPluginManager != nil && pluginManifestService != nil {
		aiStudioPluginManager.SetManifestService(pluginManifestService)
	}

	// Wire up plugin manager to plugin service for config schema functionality
	if pluginService != nil && aiStudioPluginManager != nil {
		pluginService.SetPluginManager(aiStudioPluginManager)
		logger.Debug("Wired AI Studio plugin manager to plugin service for config schema functionality")
	} else {
		logger.Debugf("Failed to wire plugin manager to plugin service (plugin_service_nil: %v, ai_studio_plugin_manager_nil: %v)",
			pluginService == nil, aiStudioPluginManager == nil)
	}

	// Wire the security service to the remaining OCI clients for signature verification
	if secService != nil {
		if pluginService != nil {
			pluginService.SetSecurityService(secService)
		}
		if aiStudioPluginManager != nil {
			aiStudioPluginManager.SetSecurityService(secService)
		}
		logger.Debug("Wired plugin security service to OCI clients")
	}

	// Initialize plugin metadata loader with enhanced config provider support
	var pluginMetadataLoader *PluginMetadataLoader
	if aiStudioPluginManager != nil {
		pluginMetadataLoader = NewPluginMetadataLoader(db, aiStudioPluginManager)
		logger.Debug("Initialized plugin metadata loader with enhanced config provider support")
	} else {
		logger.Debug("AI Studio plugin manager not available - plugin metadata loader will not be available")
	}

	// Initialize marketplace service (will be started separately in main.go)
	var marketplaceService *MarketplaceService
	if ociClient != nil && pluginService != nil && aiStudioPluginManager != nil {
		// Marketplace requires OCI support
		// Configuration will be passed from main.go when starting the service
		marketplaceService = nil // Will be initialized in main.go with proper config
		logger.Debug("Marketplace service will be initialized with configuration from main.go")
	}

	// Initialize object hooks system
	hookRegistry := NewHookRegistry()
	var hookManager *HookManager
	if aiStudioPluginManager != nil {
		hookManager = NewHookManager(hookRegistry, aiStudioPluginManager)
		logger.Debug("Initialized object hooks system")
	} else {
		logger.Debug("AI Studio plugin manager not available - object hooks will not be available")
	}

	// Create service instance
	service := &Service{
		DB:                    db,
		NotificationService:   notificationService,
		GroupAccessService:    groupAccessSvc,
		LogExportService:      logExportSvc,
		EdgeService:           edgeService,
		NamespaceService:      namespaceService,
		EdgeManagementService: edgeManagementService,
		PluginService:         pluginService,
		PluginManifestService: pluginManifestService,
		AIStudioPluginManager: aiStudioPluginManager,
		PluginSecurityService: secService,
		PluginMetadataLoader:  pluginMetadataLoader,
		MarketplaceService:    marketplaceService,
		HookRegistry:          hookRegistry,
		HookManager:           hookManager,
		ModelRouterService:    modelRouterSvc,
		SemanticRouterService: semantic_router.NewService(db),
		SyncStatusService:     syncStatusService,
		RBAC:                  rbac.NewService(db),
	}

	service.InitBudgets(notificationService)

	service.Entitlements = service.newEntitlements()
	service.Workspaces = workspaces.NewService(db, service.RBAC)

	// Governed metadata: hooks are optional (nil when no plugin manager); the event
	// emitter is resolved lazily because SetEventBus runs after construction.
	service.GovernedMetadataService = governed_metadata.NewService(db, governed_metadata.Deps{
		Hooks: newMetadataHookRunner(hookManager),
		Events: func() governed_metadata.EventEmitter {
			if service.SystemEvents == nil {
				return nil
			}
			return service.SystemEvents
		},
		// Plugin resource instances live in the plugin; the compliance report
		// lists them through the plugin manager, which is attached later.
		ResourceInstances: func(pluginID uint, slug string) ([]governed_metadata.NamedInstance, error) {
			if service.AIStudioPluginManager == nil {
				return nil, fmt.Errorf("plugin manager not available")
			}
			instances, err := service.AIStudioPluginManager.ListResourceInstances(pluginID, slug)
			if err != nil {
				return nil, err
			}
			out := make([]governed_metadata.NamedInstance, 0, len(instances))
			for _, inst := range instances {
				if inst.IsActive {
					out = append(out, governed_metadata.NamedInstance{ID: inst.Id, Name: inst.Name})
				}
			}
			return out, nil
		},
	})

	// Wire service reference to AI Studio plugin manager for proper service provider injection
	if aiStudioPluginManager != nil {
		aiStudioPluginManager.SetService(service)

		// Set global service reference for GRPCServer access
		SetGlobalServiceReference(service)

		logger.Debug("Wired service reference to AI Studio plugin manager for service provider injection")
	}

	// Keep the RBAC catalogue's per-plugin resources in step with the
	// plugins table (see plugin_permissions.go).
	if pluginService != nil {
		pluginService.SetPermissionSync(service.syncPluginPermissionsHook)
	}
	if pluginManifestService != nil {
		pluginManifestService.SetPermissionSync(service.syncPluginPermissionsHook)
	}

	return service
}

func (s *Service) GetDB() *gorm.DB {
	return s.DB
}

// GovernedMetadata returns the governed metadata service, falling back to the
// edition-appropriate default when the Service was constructed by hand (tests).
func (s *Service) GovernedMetadata() governed_metadata.Service {
	if s == nil {
		return governed_metadata.NewService(nil, governed_metadata.Deps{})
	}
	if s.GovernedMetadataService == nil {
		s.GovernedMetadataService = governed_metadata.NewService(s.DB, governed_metadata.Deps{})
	}
	return s.GovernedMetadataService
}

// GetPluginClient gets a loaded plugin client by plugin ID
func (s *Service) GetPluginClient(pluginID uint) (pb.PluginServiceClient, error) {
	if s.AIStudioPluginManager == nil {
		return nil, fmt.Errorf("AI Studio plugin manager not available")
	}

	loadedPlugin, err := s.AIStudioPluginManager.LoadPlugin(pluginID)
	if err != nil {
		return nil, fmt.Errorf("failed to load plugin: %w", err)
	}

	return loadedPlugin.GRPCClient, nil
}

// Cleanup stops the service (see Stop) and closes its database.
func (s *Service) Cleanup() error {
	err := s.Stop()

	// Close database connections
	if s.DB != nil {
		logger.Info("Closing database connections...")
		sqlDB, dbErr := s.DB.DB()
		if dbErr == nil {
			if dbErr := sqlDB.Close(); dbErr != nil {
				logger.Errorf("Failed to close database: %v", dbErr)
				err = errors.Join(err, fmt.Errorf("database close: %w", dbErr))
			} else {
				logger.Info("Database connections closed")
			}
		}
	}
	return err
}

// Stop stops the service's background workers and plugins, leaving the
// database open for whoever owns it.
func (s *Service) Stop() error {
	logger.Info("Starting service cleanup...")

	var errors []error

	// Stop background workers that write to the database first: Cleanup
	// closes it once Stop returns.
	if s.AgentTracing != nil {
		logger.Info("Stopping Agent Call Tracing service...")
		s.AgentTracing.Stop()
	}
	if s.TykMCP != nil {
		logger.Info("Stopping Tyk MCP integration service...")
		s.TykMCP.Stop()
	}
	if s.Webhooks != nil {
		logger.Info("Stopping webhooks service...")
		s.Webhooks.Stop()
		logger.Info("Webhooks service stopped")
	}

	// Stop log export service (cleanup goroutine)
	if s.LogExportService != nil {
		logger.Info("Stopping log export service...")
		s.LogExportService.Stop()
		logger.Info("Log export service stopped")
	}

	// Shutdown plugin manager first (most critical)
	if s.AIStudioPluginManager != nil {
		if err := s.AIStudioPluginManager.Shutdown(); err != nil {
			logger.Errorf("Failed to shutdown plugin manager: %v", err)
			errors = append(errors, fmt.Errorf("plugin manager shutdown: %w", err))
		} else {
			logger.Info("Plugin manager shutdown completed")
		}
	}

	// Stop marketplace service if running
	if s.MarketplaceService != nil {
		logger.Info("Stopping marketplace service...")
		// MarketplaceService.Stop() would need context - it's already managed via defer cancel() in main.go
		// No explicit stop needed as context cancellation handles it
		logger.Info("Marketplace service will be stopped via context cancellation")
	}

	// Cleanup hook registry
	if s.HookRegistry != nil {
		logger.Info("Cleaning up hook registry...")
		// Hook registry cleanup if needed
		// Currently no explicit cleanup required
	}

	logger.Info("Service cleanup completed")

	if len(errors) > 0 {
		return fmt.Errorf("errors during cleanup: %v", errors)
	}
	return nil
}

// CleanupWithContext performs graceful cleanup with a timeout context
func (s *Service) CleanupWithContext(ctx context.Context) error {
	// Create a channel to signal completion
	done := make(chan error, 1)

	go func() {
		done <- s.Cleanup()
	}()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		logger.Warn("Service cleanup timeout exceeded")
		return fmt.Errorf("cleanup timeout: %w", ctx.Err())
	}
}

// SetEventBus sets the event bus and initializes the system event emitter
func (s *Service) SetEventBus(bus eventbridge.Bus) {
	s.EventBus = bus
	if bus != nil {
		s.SystemEvents = NewSystemEventEmitter(bus, "control")
		s.SystemEvents.SetPluginSecrets(func(commands []string) map[string]*PluginConfigSecrets {
			return s.PluginService.ConfigSecretsForCommands(commands)
		})
		s.SubscribeResourceInstanceChanges(bus)
		watchEntitlementChanges(s.DB, s.SystemEvents)
		logger.Debug("Initialized system event emitter")
	}
}

// SetLicensingService sets the licensing service for plugin license checks
func (s *Service) SetLicensingService(svc licensing.Service) {
	s.LicensingService = svc
	if svc != nil {
		// Like the other Enterprise features (groups, model router, multi-tenant),
		// roles are on in an Enterprise build; a licence may switch them off
		// explicitly with feature_rbac=false.
		s.Authz().SetLicenseCheck(func() bool {
			ent, ok := svc.Entitlement(licensing.FeatureRBAC)
			return !ok || ent.Bool()
		})
	}
	logger.Debug("Licensing service set on main service")
}

// WorkspacesService returns the Workspaces service; NewService sets it,
// and a hand-built Service (tests) gets one on first use.
func (s *Service) WorkspacesService() workspaces.Service {
	if s.Workspaces == nil {
		s.Workspaces = workspaces.NewService(s.DB, s.Authz())
	}
	return s.Workspaces
}

// Authz returns the RBAC service, falling back to the edition-appropriate
// default when the Service was constructed by hand (tests).
func (s *Service) Authz() rbac.Service {
	if s == nil {
		return rbac.NewService(nil)
	}
	if s.RBAC == nil {
		s.RBAC = rbac.NewService(s.DB)
	}
	return s.RBAC
}

// newEntitlements builds the entitlements service over this Service's
// database and (late-bound) licensing service.
func (s *Service) newEntitlements() entitlements.Service {
	return entitlements.NewService(entitlements.Deps{
		DB:        s.DB,
		Licensing: func() licensing.Service { return s.LicensingService },
		Notifier: func() entitlements.Notifier {
			if s.NotificationService == nil {
				return nil
			}
			return s.NotificationService
		},
	})
}

// EntitlementsService returns the entitlements service, building the
// edition-appropriate one when the Service was constructed by hand (tests).
func (s *Service) EntitlementsService() entitlements.Service {
	if s == nil {
		return entitlements.NewCommunityService()
	}
	if s.Entitlements == nil {
		s.Entitlements = s.newEntitlements()
	}
	return s.Entitlements
}

// NewOCIPluginClient creates an OCI plugin client wired to the shared plugin
// security service, for OCI clients built outside NewServiceWithOCI (the
// marketplace). Never call ociplugins.NewOCIPluginClient directly in Studio.
func (s *Service) NewOCIPluginClient(cfg *ociplugins.OCIConfig) (*ociplugins.OCIPluginClient, error) {
	client, err := ociplugins.NewOCIPluginClient(cfg)
	if err != nil {
		return nil, err
	}
	client.SetSecurityService(s.PluginSecurityService)
	return client, nil
}

// newSecuredOCIClient creates an OCI client wired to secService, or returns
// nil if the client cannot be created.
func newSecuredOCIClient(cfg *ociplugins.OCIConfig, secService plugin_security.Service) *ociplugins.OCIPluginClient {
	client, err := ociplugins.NewOCIPluginClient(cfg)
	if err != nil {
		logger.Warnf("Could not create OCI plugin client: %v", err)
		return nil
	}
	client.SetSecurityService(secService)
	return client
}
