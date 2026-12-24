// cmd/microgateway/main.go
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/grpc"
	"github.com/TykTechnologies/midsommar/microgateway/internal/licensing"
	"github.com/TykTechnologies/midsommar/microgateway/internal/overload"
	"github.com/TykTechnologies/midsommar/microgateway/internal/providers"
	"github.com/TykTechnologies/midsommar/microgateway/internal/server"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	aiconfig "github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/classify"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/filterscript"
	"github.com/TykTechnologies/midsommar/v2/pkg/fipsinfo"
	"github.com/TykTechnologies/midsommar/v2/pkg/pathcheck"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/joho/godotenv"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// Version information (set by build)
var (
	Version   = "dev"
	BuildHash = "unknown"
	BuildTime = "unknown"
)

func main() {
	// Print copyright notice FIRST before anything else
	fmt.Println("Starting Tyk AI Microgateway")
	fmt.Printf("Copyright Tyk Technologies, %d\n", time.Now().Year())
	fmt.Println()

	// Parse command line flags FIRST to get env file path
	var (
		envFile          = flag.String("env", ".env", "Path to environment file")
		migrate          = flag.Bool("migrate", false, "Run database migrations and exit")
		version          = flag.Bool("version", false, "Show version and exit")
		createAdminToken = flag.Bool("create-admin-token", false, "Create admin token and exit")
		adminName        = flag.String("admin-name", "Admin User", "Name for admin token")
		adminExpires     = flag.String("admin-expires", "720h", "Admin token expiration (e.g., 24h, 720h)")
		_                = flag.String("config", "", "Path to config file (optional)")
	)
	flag.Parse()

	// Pre-load .env file BEFORE setting up logging so LOG_LEVEL is available
	// This is a best-effort load - errors are ignored (config.Load will handle properly)
	_ = godotenv.Load(*envFile)

	// Set up early console logging before config is loaded
	// This ensures consistent log format from the very start
	setupEarlyLogging(os.Stdout)

	// Show version if requested
	if *version {
		fmt.Printf("Microgateway v%s\n", Version)
		fmt.Printf("Build Hash: %s\n", BuildHash)
		fmt.Printf("Build Time: %s\n", BuildTime)
		os.Exit(0)
	}

	// Load configuration
	cfg, err := config.Load(*envFile)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to load configuration")
	}

	// Reconfigure logging based on config (may switch to JSON if explicitly requested)
	setupLogging(cfg.Observability, os.Stdout)

	// An edge serves no /api/v1 management API, so an admin token minted
	// there could never be used. Refuse before touching the database.
	if *createAdminToken {
		if err := adminTokenAllowed(cfg); err != nil {
			log.Fatal().Msg(err.Error())
		}
	}

	log.Info().
		Str("version", Version).
		Str("build", BuildHash).
		Str("build_time", BuildTime).
		Str("gateway_mode", cfg.HubSpoke.Mode).
		Msg("Starting Microgateway")
	fips := fipsinfo.Current()
	log.Info().Bool("enabled", fips.Enabled).Str("version", fips.Version).Bool("enforced", fips.Enforced).
		Msg("FIPS 140-3")
	go logVertexADCState()

	// Garbage-collector defaults (GOGC, a soft GOMEMLIMIT under the memory
	// limit) unless the operator set them. Overload shedding judges against
	// the real limit, not the soft one set here.
	explicitLimit, _ := overload.ParseBytes(cfg.Gateway.OverloadMemoryLimit)
	tuning := overload.TuneRuntime(explicitLimit)
	if cfg.Gateway.OverloadMemoryLimit == "" && tuning.MemoryLimit > 0 {
		cfg.Gateway.OverloadMemoryLimit = strconv.FormatUint(tuning.MemoryLimit, 10)
	}
	log.Info().
		Int("gogc", tuning.GCPercent).
		Bool("gogc_default_applied", tuning.GCPercentSet).
		Bool("gogc_adaptive", tuning.GCPercentAdaptive).
		Uint64("memory_limit_bytes", tuning.MemoryLimit).
		Uint64("gomemlimit_set_bytes", tuning.SoftLimit).
		Msg("Go runtime tuning")

	// Report every configured path (grep 'startup path'); problems are WARNs.
	pathcheck.Log(log.Logger, "microgateway", pathcheck.Check(config.StartupPaths(cfg, *envFile)))
	if filterscript.OSModuleAllowed() {
		log.Error().Msg(filterscript.OSModuleWarning)
	}
	applyEdgeReferencePolicy(cfg)

	// The license first, then the database (licenseThenDatabase).
	licensingService, db := licenseThenDatabase(cfg, *migrate, licensing.NewService)
	defer func() {
		if err := database.Close(db); err != nil {
			log.Error().Err(err).Msg("Failed to close database connection")
		}
	}()
	defer licensingService.Stop()
	log.Debug().Msg("Licensing service initialized")

	// Initialize edge client FIRST if in edge mode (before creating services)
	var edgeClient *grpc.SimpleEdgeClient
	var budgetSyncHandler *services.BudgetSyncHandler
	// lastKnownGood is set when no control plane answered and the edge
	// starts from the snapshot stored in its database instead
	// (EDGE_START_FROM_LAST_KNOWN_GOOD).
	var lastKnownGood *services.LastKnownGood
	// tokenBindings is the edge's token binding table (TAS-51).
	var tokenBindings *services.TokenBindingStore
	if cfg.IsEdge() {
		log.Debug().
			Strs("control_endpoints", cfg.HubSpoke.Endpoints()).
			Str("edge_id", cfg.HubSpoke.EdgeID).
			Msg("Connecting to control server before initializing services")

		edgeClient = grpc.NewSimpleEdgeClient(cfg, Version, BuildHash, BuildTime)
		// The token binding table (TAS-51): loaded from the database, so it
		// is used before the control plane answers, and set before the
		// stream opens, so the full table sent on it is applied.
		// The control plane's lists are stored encrypted, as its snapshot
		// is. A key they cannot be stored with is left for the service
		// container to report.
		_ = services.PersistAppliedSnapshots(db, cfg.Security.EncryptionKey)
		tokenBindings, err = services.NewNamespaceTokenBindingStore(db, cfg.HubSpoke.EdgeNamespace)
		if err != nil {
			log.Fatal().Err(err).Msg("Failed to load the token binding table")
		}
		tokenBindings.SetMaxAge(cfg.HubSpoke.CredentialSyncMaxAge)
		defer tokenBindings.Close()
		edgeClient.SetTokenBindings(tokenBindings)
		lastKnownGood = mustStartEdgeClient(edgeClient, db)
		if lastKnownGood == nil {
			log.Debug().Msg("Successfully connected to control server")
		}
	}

	// Initialize hub-spoke service container based on gateway mode
	var serviceContainer *services.ServiceContainer
	// identityDenials reports identity refusals to the control plane; nil
	// off an edge.
	var identityDenials *identityaudit.Reporter
	var hubSpokeContainer *services.HubSpokeServiceContainer
	var edgeReloadHandler *services.EdgeReloadHandler // For setting gateway reloader after server creation
	// gatewayReloader refreshes the AI Gateway's in-memory LLMs; set once the
	// server exists. Every configuration sync calls it: the reload handler's
	// own reload is skipped when the pushed snapshot already arrived through
	// the config-change callback, which left the gateway serving stale LLMs.
	var gatewayReloader atomic.Pointer[func() error]

	// Always use hub-spoke container for control and edge modes
	if cfg.IsControl() || cfg.IsEdge() {
		log.Debug().
			Str("gateway_mode", cfg.HubSpoke.Mode).
			Msg("Initializing hub-spoke service container")
		hubSpokeContainer, err = services.NewHubSpokeServiceContainer(db, cfg)
		if err != nil {
			log.Fatal().Err(err).Msg("Failed to initialize hub-spoke services")
		}
		serviceContainer = hubSpokeContainer.ServiceContainer
		serviceContainer.TokenBindings = tokenBindings
		if edgeClient != nil {
			serviceContainer.TokenClients = edgeClient
			serviceContainer.TokenUsers = edgeClient
			serviceContainer.AccessTokens = edgeClient
			// Users for verified token subjects are provisioned on the
			// hub, which this edge asks on its control stream, never on
			// the event bus plugins see: the request carries the token
			// (TAS-84 znqr.27).
			serviceContainer.UserProvision = edgeClient.RequestUserProvision
			identityDenials = identityaudit.NewReporter(identityaudit.Interval, edgeClient.SendIdentityDenial)
			serviceContainer.IdentityDenied = identityDenials.Report
		}
		wirePluginLicensing(serviceContainer.PluginManager, licensingService)
		
		// Connect edge client to provider if in edge mode
		if cfg.IsEdge() && edgeClient != nil {
			if grpcProvider, ok := hubSpokeContainer.ConfigProvider.(*providers.GRPCProvider); ok {
				log.Debug().Msg("Connecting edge client to gRPC provider")

				// Set up callback for configuration updates
				edgeClient.SetOnConfigChange(func(config *pb.ConfigurationSnapshot) {
					log.Debug().
						Str("version", config.Version).
						Int("llm_count", len(config.Llms)).
						Int("app_count", len(config.Apps)).
						Int("model_router_count", len(config.ModelRouters)).
						Msg("Received configuration update from control, syncing to local SQLite")

					// Create sync service and sync to local SQLite with join tables
					syncService := services.NewEdgeSyncService(db, cfg.HubSpoke.EdgeNamespace)
					if err := syncService.SyncConfiguration(config); err != nil {
						log.Error().Err(err).Msg("Failed to sync configuration to local SQLite")
					} else {
						log.Debug().Msg("Configuration synced to local SQLite successfully")

						// Reload model routers after successful sync (Enterprise feature)
						if serviceContainer.ModelRouterService != nil {
							if err := serviceContainer.ModelRouterService.LoadRouters(cfg.HubSpoke.EdgeNamespace); err != nil {
								log.Error().Err(err).Msg("Failed to reload model routers after sync")
							} else {
								log.Debug().Msg("Model routers reloaded after configuration sync")
							}
						}
						if serviceContainer.SemanticRouterService != nil {
							if err := serviceContainer.SemanticRouterService.LoadRouters(cfg.HubSpoke.EdgeNamespace); err != nil {
								log.Error().Err(err).Msg("Failed to reload semantic routers after sync")
							}
						}
						if reload := gatewayReloader.Load(); reload != nil {
							if err := (*reload)(); err != nil {
								log.Error().Err(err).Msg("Failed to reload gateway after configuration sync")
							}
						}

						// Reconcile running plugins with updated DB state
						go serviceContainer.PluginManager.ReconcilePlugins(context.Background())
					}

					// Also update gRPC provider cache for compatibility
					grpcProvider.SetConfigurationCache(config)
				})

				grpcProvider.SetEdgeClient(edgeClient)
				// An OAuth token family revoked on the control plane (a reused
				// refresh token or code): delete its access tokens here now.
				edgeClient.GetEventBus().Subscribe(eventbridge.OAuthTokensRevokedTopic, services.OAuthTokensRevokedHandler(db))

				// /ready and microgateway_control_connected say which control
				// endpoint the edge is on.
				serviceContainer.ControlLink = func() (string, bool) {
					link := edgeClient.ControlLink()
					return link.Endpoint, link.Connected
				}
				// ... and /ready, microgateway_config_source and
				// microgateway_config_age_seconds where its configuration
				// came from and when it last had a control plane.
				serviceContainer.ConfigSource = edgeClient.ConfigSource

				// Heartbeats report the configuration applied to SQLite: a
				// snapshot that failed, or was applied without entries the
				// edge could not store, shows on the hub as not in sync.
				edgeClient.SetAppliedConfigSource(services.NewEdgeSyncService(db, cfg.HubSpoke.EdgeNamespace).ReportedConfig)
				// Heartbeats report the trusted prompt templates that matched,
				// so the hub's expiry counts edge traffic.
				edgeClient.SetTemplateMatchSource(services.PromptTemplateMatches)
				// ... and the guardrail exceptions that applied.
				edgeClient.SetExceptionHitSource(services.GuardrailExceptionHits)

				// If edge client already has configuration, sync it to SQLite
				if initialConfig := edgeClient.GetCurrentConfiguration(); initialConfig != nil {
					log.Debug().
						Str("version", initialConfig.Version).
						Int("model_router_count", len(initialConfig.ModelRouters)).
						Msg("Setting initial configuration from edge client, syncing to local SQLite")

					// Sync initial configuration to SQLite
					syncService := services.NewEdgeSyncService(db, cfg.HubSpoke.EdgeNamespace)
					if err := syncService.SyncConfiguration(initialConfig); err != nil {
						log.Error().Err(err).Msg("Failed to sync initial configuration to local SQLite")
					} else {
						log.Debug().Msg("Initial configuration synced to local SQLite successfully")

						// Reload model routers after successful initial sync (Enterprise feature)
						if serviceContainer.ModelRouterService != nil {
							if err := serviceContainer.ModelRouterService.LoadRouters(cfg.HubSpoke.EdgeNamespace); err != nil {
								log.Error().Err(err).Msg("Failed to reload model routers after initial sync")
							} else {
								log.Debug().Msg("Model routers reloaded after initial configuration sync")
							}
						}
						if serviceContainer.SemanticRouterService != nil {
							if err := serviceContainer.SemanticRouterService.LoadRouters(cfg.HubSpoke.EdgeNamespace); err != nil {
								log.Error().Err(err).Msg("Failed to reload semantic routers after initial sync")
							}
						}
					}

					grpcProvider.SetConfigurationCache(initialConfig)
				}

				// Also connect edge client to hybrid gateway service for on-demand token validation
				if hybridGateway, ok := hubSpokeContainer.GatewayService.(*services.HybridGatewayService); ok {
					hybridGateway.SetEdgeClient(edgeClient)
					log.Debug().Msg("Edge client connected to hybrid gateway service for token validation")
					// A credential changed on the control plane: drop what
					// this edge cached for it now, not at the cache TTL.
					edgeClient.GetEventBus().Subscribe(eventbridge.CredentialChangedTopic, hybridGateway.HandleCredentialChanged)

					// Full credential sync (Enterprise): the list syncs from
					// the control plane the edge is connected to. A
					// registration accepted (at start, after a reconnect or a
					// move to another control endpoint) forgets that a control
					// plane did not offer the sync; every contact, the
					// registration and each acknowledged heartbeat, asks for a
					// sync (the full list the first time, the changes after).
					if list := hybridGateway.CredentialSync(); list != nil {
						serviceContainer.CredentialSync = list
						// Added to the client's hooks: the contact recording
						// of mustStartEdgeClient keeps working.
						edgeClient.SyncCredentialsOnContact(list)
						go list.Run(context.Background(), edgeClient, credentialSyncTimeout)
						// The edge registered before the hooks were set.
						list.KickFor(services.SyncTriggerRegistration)
						log.Info().Msg("Full credential sync: keys are validated from the synced, hashed list")
					}
				}

				// Create and connect edge reload handler for distributed reload operations
				syncService := services.NewEdgeSyncService(db, cfg.HubSpoke.EdgeNamespace)
				edgeReloadHandler = services.NewEdgeReloadHandler(
					edgeClient,
					syncService,
					db,
					cfg.HubSpoke.EdgeID,
					func(response *pb.ConfigurationReloadResponse) {
						// Send reload status back to control via edge client
						if err := edgeClient.SendReloadStatus(response); err != nil {
							log.Error().Err(err).Msg("Failed to send reload status to control")
						}
					},
					nil, // Gateway reloader will be set after Server is created (srv.Reload)
				)
				edgeClient.SetReloadHandler(edgeReloadHandler)
				edgeReloadHandler.SetPluginReconciler(func() error {
					return serviceContainer.PluginManager.ReconcilePlugins(context.Background())
				})

				// An edge that started from last-known-good keeps looking for
				// a control plane now that it can apply what one sends. The
				// first registration brings the live configuration.
				if lastKnownGood != nil {
					edgeClient.StartReconnecting()
				}
				log.Debug().Msg("Edge reload handler created - gateway reloader will be set after server creation")

				// Create and connect budget sync handler for multi-edge budget synchronization
				budgetSyncHandler = services.NewBudgetSyncHandler(db)
				edgeClient.SetBudgetSyncHandler(budgetSyncHandler)
				log.Debug().Msg("Budget sync handler connected for multi-edge budget synchronization")

				// Connect edge client to plugin manager for built-in plugins
				serviceContainer.PluginManager.SetEdgeClient(edgeClient)
				log.Debug().Msg("Edge client connected to plugin manager for built-in plugin support")

				// Wire event bus from edge client to plugin manager for plugin pub/sub support
				serviceContainer.PluginManager.SetEventBus(edgeClient.GetEventBus(), cfg.HubSpoke.EdgeID)
				log.Debug().Str("edge_id", cfg.HubSpoke.EdgeID).Msg("Event bus wired to plugin manager for plugin event support")

				// Create and wire control payload queue for edge-to-control plugin communication
				if cfg.ControlPayload.Enabled {
					log.Debug().Msg("Creating control payload queue for edge-to-control plugin communication")

					controlPayloadQueue := grpc.NewControlPayloadQueue(
						db,
						&cfg.ControlPayload,
						cfg.HubSpoke.EdgeID,
						cfg.HubSpoke.EdgeNamespace,
					)

					// Start the queue (runs migrations if needed)
					if err := controlPayloadQueue.Start(); err != nil {
						log.Error().Err(err).Msg("Failed to start control payload queue")
					} else {
						// Wire queue to edge client for transmission during heartbeats
						edgeClient.SetControlPayloadQueue(controlPayloadQueue)
						log.Debug().Msg("Control payload queue wired to edge client")

						// Wire queue to management server for plugin access
						if mgmtServer := serviceContainer.PluginManager.GetManagementServer(); mgmtServer != nil {
							if setter, ok := mgmtServer.(interface {
								SetControlPayloadQueue(services.ControlPayloadQueueInterface)
							}); ok {
								setter.SetControlPayloadQueue(controlPayloadQueue)
								log.Debug().Msg("Control payload queue wired to management server")
							} else {
								log.Warn().Msg("Management server does not support SetControlPayloadQueue interface")
							}
						} else {
							log.Warn().Msg("Management server not available for control payload queue wiring")
						}
					}
				} else {
					log.Debug().Msg("Control payload queue disabled via configuration")
				}

				// Load any deferred built-in plugins (like analytics_pulse)
				if err := serviceContainer.PluginManager.LoadDeferredBuiltinPlugins(cfg.Plugins.DataCollectionPlugins); err != nil {
					log.Error().Err(err).Msg("Failed to load deferred built-in plugins")
				}

				// Pre-warm all plugins to establish event subscriptions
				// This must happen AFTER SetEventBus so plugins can subscribe to events
				log.Debug().Msg("Pre-warming plugins for event subscriptions")
				if err := serviceContainer.PluginManager.PrewarmAllPlugins(context.Background()); err != nil {
					log.Warn().Err(err).Msg("Some plugins failed to pre-warm - event subscriptions may not work")
				}

				log.Debug().Msg("Edge client connected to gRPC provider")
			}
		}
	} else {
		// Standalone instances use traditional service container
		log.Debug().Msg("Initializing traditional service container for standalone mode")
		serviceContainer, err = services.NewServiceContainer(db, cfg)
		if err != nil {
			log.Fatal().Err(err).Msg("Failed to initialize services")
		}
		wirePluginLicensing(serviceContainer.PluginManager, licensingService)
	}

	// Background writes (analytics, budget usage) get their own connection so
	// they never hold the connections request-path reads need.
	writeDB, err := database.OpenWriter(databaseConfig(cfg), db)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to open database writer")
	}
	if writeDB != db {
		defer func() {
			if err := database.Close(writeDB); err != nil {
				log.Error().Err(err).Msg("Failed to close database writer")
			}
		}()
	}
	serviceContainer.SetWriteDB(writeDB)
	// One writer batches analytics rows and budget usage onto writeDB.
	serviceContainer.StartAnalyticsWriter(&cfg.Analytics)

	// Create admin token if requested
	if *createAdminToken {
		token, err := createAdminTokenCommand(serviceContainer, *adminName, *adminExpires)
		if err != nil {
			log.Fatal().Err(err).Msg("Failed to create admin token")
		}
		
		fmt.Printf("✅ Admin token created successfully!\n")
		fmt.Printf("Token: %s\n", token)
		fmt.Printf("Name: %s\n", *adminName)
		fmt.Printf("Expires: %s\n", *adminExpires)
		fmt.Printf("\nSave this token - it won't be shown again!\n")
		fmt.Printf("Use it with the CLI: export MGW_TOKEN=\"%s\"\n", token)
		os.Exit(0)
	}

	// A gateway's own LLMs (standalone and control mode; edges get theirs
	// from AI Studio) are held to the licence's LLM limit.
	if limiter, ok := serviceContainer.Management.(interface {
		SetLLMLimit(services.LLMLimitFunc)
	}); ok {
		limiter.SetLLMLimit(licensingService.MaxLLMs)
	}
	if !cfg.IsEdge() {
		services.WarnIfAtLLMLimit(db, licensingService.MaxLLMs)
	}

	server.StartProfiling(&cfg.Observability)

	// Create and configure server
	srv, err := server.New(cfg, serviceContainer, Version, BuildHash, BuildTime)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to create server")
	}

	// Agent Call Tracing (Enterprise): the server set the analytics handler
	// the capture sink feeds, so the gate runs now.
	var captureTarget captureEnabler
	if serviceContainer.PluginManager != nil {
		captureTarget = serviceContainer.PluginManager
	}
	startAgentTracing(cfg, captureTarget, licensingService.IsValid)

	// The context ledger (Enterprise) records once the hub has sent its key.
	if pm := serviceContainer.PluginManager; cfg.IsEdge() && aiconfig.IsEnterprise() && pm != nil && pm.HasAnalyticsPulse() {
		if adapter, ok := srv.GatewayServices().(*services.GatewayServiceAdapter); ok {
			classifier := classify.New(pm, services.LedgerAsker(adapter))
			ledger := capture.New(classifier.Take, capture.Options{})
			pm.EnableContextLedger(ledger.On)
			services.StartContextLedger(ledger, classifier)
		} else {
			log.Error().Msg("Context ledger: the gateway's services do not support it; this edge records nothing")
		}
	}

	// Now that server is created, set the gateway reloader on edge reload handler
	// This enables proper LLM cache refresh after configuration sync
	if edgeReloadHandler != nil {
		edgeReloadHandler.SetGatewayReloader(srv.Reload)
		log.Debug().Msg("Gateway reloader (srv.Reload) set on edge reload handler")
	}
	if cfg.IsEdge() {
		reload := srv.Reload
		gatewayReloader.Store(&reload)
		// A sync that finished while the server was being built is picked up here.
		if err := srv.Reload(); err != nil {
			log.Error().Err(err).Msg("Failed to reload gateway after startup")
		}
	}

	// Setup signal handling for graceful shutdown
	ctx, stop := signal.NotifyContext(context.Background(),
		os.Interrupt,
		syscall.SIGTERM,
	)
	defer stop()

	// Start server in goroutine
	serverErrors := make(chan error, 1)
	go func() {
		log.Debug().
			Int("port", cfg.Server.Port).
			Str("host", cfg.Server.Host).
			Bool("tls", cfg.Server.TLSEnabled).
			Msg("Starting HTTP server")

		if err := srv.Start(); err != nil {
			serverErrors <- fmt.Errorf("server error: %w", err)
		}
	}()

	// Start gRPC control server if in control mode
	var controlServer *grpc.ControlServer
	var reloadCoordinator *services.ReloadCoordinator

	if cfg.IsControl() {
		log.Debug().
			Int("grpc_port", cfg.HubSpoke.GRPCPort).
			Msg("Starting gRPC control server for configuration synchronization")

		controlServer = grpc.NewControlServer(cfg, db)

		// Create reload coordinator and connect it to control server
		reloadCoordinator = services.NewReloadCoordinator(controlServer)
		controlServer.SetReloadCoordinator(reloadCoordinator)

		// Update server with reload coordinator for API endpoints
		srv.SetReloadCoordinator(reloadCoordinator)

		log.Debug().Msg("Reload coordinator created and connected to control server")
		
		go func() {
			if err := controlServer.Start(); err != nil {
				log.Error().Err(err).Msg("gRPC control server failed to start")
			}
		}()
	}
	
	// Start background tasks and hub-spoke specific services
	go func() {
		log.Debug().Msg("Starting background tasks")
		serviceContainer.StartBackgroundTasks(ctx)
		
		// Start hub-spoke specific services if available
		if hubSpokeContainer != nil {
			if err := hubSpokeContainer.StartHubSpokeServices(ctx); err != nil {
				log.Error().Err(err).Msg("Failed to start hub-spoke services")
			}
		}
	}()

	// Wait for shutdown signal or server error
	select {
	case err := <-serverErrors:
		log.Error().Err(err).Msg("Server error occurred")
		stop()
	case <-ctx.Done():
		log.Info().Msg("Shutdown signal received")
	}

	// Graceful shutdown
	log.Info().Msg("Starting graceful shutdown...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.Server.ShutdownTimeout)
	defer cancel()

	steps := shutdownSteps{
		stopServer:     srv.Shutdown,
		stopBackground: serviceContainer.StopBackgroundTasks,
		cleanup:        serviceContainer.Cleanup,
	}
	if controlServer != nil {
		steps.stopControlServer = controlServer.Stop
	}
	if edgeClient != nil {
		steps.stopEdgeClient = func() {
			if identityDenials != nil {
				identityDenials.Close()
			}
			edgeClient.Stop()
			if budgetSyncHandler != nil {
				budgetSyncHandler.Stop()
			}
		}
	}
	if hubSpokeContainer != nil {
		steps.stopHubSpoke = hubSpokeContainer.StopHubSpokeServices
	}
	runShutdown(shutdownCtx, steps)

	log.Info().Msg("Microgateway stopped gracefully")
}

// shutdownSteps are the parts of a running gateway that a graceful shutdown
// stops. Nil steps are skipped.
type shutdownSteps struct {
	stopServer        func(context.Context) error
	stopBackground    func()
	stopControlServer func()
	stopEdgeClient    func()
	stopHubSpoke      func()
	cleanup           func()
}

// runShutdown stops the gateway in dependency order. The server goes first:
// it drains the requests in flight, waits for their analysis and then stops
// the plugins, and the analytics pulse sends what it still buffers to the
// control server through the edge client. Stopping the edge client earlier
// (as this used to) closed that connection first, so every graceful shutdown
// lost up to one pulse interval of edge analytics at the hub.
// credentialSyncTimeout bounds one credential sync: a full stream of 50,000
// credentials is about 8 MB and takes seconds.
const credentialSyncTimeout = 5 * time.Minute

func runShutdown(ctx context.Context, s shutdownSteps) {
	if s.stopServer != nil {
		if err := s.stopServer(ctx); err != nil {
			log.Error().Err(err).Msg("Server shutdown error")
		}
	}

	// Stop background tasks and hub-spoke services
	if s.stopBackground != nil {
		log.Debug().Msg("Stopping background tasks")
		s.stopBackground()
	}

	// Stop gRPC components
	if s.stopControlServer != nil {
		log.Debug().Msg("Stopping gRPC control server")
		s.stopControlServer()
	}

	if s.stopEdgeClient != nil {
		log.Debug().Msg("Stopping gRPC edge client")
		s.stopEdgeClient()
	}

	// Stop hub-spoke specific services
	if s.stopHubSpoke != nil {
		log.Debug().Msg("Stopping hub-spoke services")
		s.stopHubSpoke()
	}

	// Final cleanup: writes what the analytics writer still holds.
	if s.cleanup != nil {
		s.cleanup()
	}
}

// setupEarlyLogging sets up logging before config is loaded, writing to w.
// It applies LOG_FORMAT and LOG_LEVEL from the environment (main pre-loads
// the .env file) so config-loading lines already use the configured format
// and level.
func setupEarlyLogging(w io.Writer) {
	log.Logger = buildLogger(os.Getenv("LOG_FORMAT"), w)

	// Apply log level early from environment variable
	// This ensures logs during config.Load() respect the configured level;
	// unset or invalid, it is LOG_LEVEL's default, info.
	level := zerolog.InfoLevel
	if logLevel := os.Getenv("LOG_LEVEL"); logLevel != "" {
		if parsed, err := zerolog.ParseLevel(logLevel); err == nil {
			level = parsed
		}
	}
	zerolog.SetGlobalLevel(level)
	// Studio packages log through the logger package; without Use their
	// lines are discarded on the edge. Same level as the edge's own lines.
	logger.Use(log.Logger.Level(level))
}

// setupLogging configures the global logger from configuration, writing to w.
func setupLogging(cfg config.ObservabilityConfig, w io.Writer) {
	// Set log level
	level, err := zerolog.ParseLevel(cfg.LogLevel)
	if err != nil {
		level = zerolog.InfoLevel
	}
	zerolog.SetGlobalLevel(level)

	log.Logger = buildLogger(cfg.LogFormat, w)
	// The explicit level matters: Use takes the logger package's level from
	// GetLevel, which is trace on a logger without one, and would make
	// logger.IsDebugEnabled true on an info edge.
	logger.Use(log.Logger.Level(level))
}

// buildLogger returns the edge logger for format ("json"; anything else is
// console text) writing to w. Both carry the trace hook, so lines logged with
// a traced context get trace_id and span_id. It also sets the global
// zerolog.TimeFieldFormat to suit the format.
func buildLogger(format string, w io.Writer) zerolog.Logger {
	if format == "json" {
		// One JSON object per line (machine-readable)
		zerolog.TimeFieldFormat = time.RFC3339Nano
		return zerolog.New(w).With().Timestamp().Logger().Hook(logger.TraceHook)
	}
	zerolog.TimeFieldFormat = zerolog.TimeFormatUnix
	return zerolog.New(zerolog.ConsoleWriter{
		Out:        w,
		TimeFormat: "2006-01-02T15:04:05.000-0700",
		NoColor:    false,
	}).With().Timestamp().Logger().Hook(logger.TraceHook)
}

// adminTokenAllowed refuses -create-admin-token where no management API
// would accept the token: an edge serves no /api/v1.
func adminTokenAllowed(cfg *config.Config) error {
	if cfg.IsEdge() {
		return errors.New("-create-admin-token is not available in edge mode (GATEWAY_MODE=edge): edges have no management API; configure them from AI Studio")
	}
	return nil
}

// createAdminTokenCommand creates an admin token for management API access
func createAdminTokenCommand(serviceContainer *services.ServiceContainer, name, expiresStr string) (string, error) {
	// Parse expiration duration
	expires, err := time.ParseDuration(expiresStr)
	if err != nil {
		return "", fmt.Errorf("invalid expiration format '%s' (use format like '24h', '720h'): %w", expiresStr, err)
	}

	// Ensure admin app exists (ID = 1, reserved for admin operations)
	adminApp, err := ensureAdminAppExists(serviceContainer)
	if err != nil {
		return "", fmt.Errorf("failed to create admin app: %w", err)
	}

	// Generate admin token with admin scope
	scopes := []string{"admin"}
	token, err := serviceContainer.AuthProvider.GenerateToken(adminApp.ID, name, scopes, expires)
	if err != nil {
		return "", fmt.Errorf("failed to generate admin token: %w", err)
	}

	return token, nil
}

// ensureAdminAppExists creates the admin app if it doesn't exist
func ensureAdminAppExists(serviceContainer *services.ServiceContainer) (*database.App, error) {
	// Try to get existing admin app (ID = 1)
	adminApp, err := serviceContainer.Management.GetApp(1)
	if err == nil {
		// Admin app already exists
		return adminApp, nil
	}

	// Create admin app
	adminAppReq := &services.CreateAppRequest{
		Name:           "Admin System",
		Description:    "Administrative access for microgateway management",
		OwnerEmail:     "admin@microgateway.local",
		MonthlyBudget:  0, // No budget limit for admin
		BudgetResetDay: 1,
		RateLimitRPM:   0, // No rate limit for admin
	}

	adminApp, err = serviceContainer.Management.CreateApp(adminAppReq)
	if err != nil {
		return nil, fmt.Errorf("failed to create admin app: %w", err)
	}

	log.Debug().Uint("app_id", adminApp.ID).Msg("Created admin app for token management")
	return adminApp, nil
}
// applyEdgeReferencePolicy makes an edge never resolve $ENV/ references: the
// hub resolves what its operator allows into the snapshot, and sends what it
// refused as a bare "$ENV/". A standalone microgateway keeps the operator
// allowlist (AI_STUDIO_ENV_REF_ALLOWLIST) for its own configuration.
func applyEdgeReferencePolicy(cfg *config.Config) {
	if cfg.IsEdge() {
		secrets.DisableEnvRefs()
	}
}

// databaseConfig is the database part of the configuration as the database
// package takes it.
func databaseConfig(cfg *config.Config) database.DatabaseConfig {
	return database.DatabaseConfig{
		Type:            cfg.Database.Type,
		DSN:             cfg.Database.DSN,
		MaxOpenConns:    cfg.Database.MaxOpenConns,
		MaxIdleConns:    cfg.Database.MaxIdleConns,
		ConnMaxLifetime: cfg.Database.ConnMaxLifetime,
		AutoMigrate:     cfg.Database.AutoMigrate,
		LogLevel:        cfg.Database.LogLevel,
	}
}

// wirePluginLicensing gives the plugins' service broker the licensing service
// that answers their GetLicenseInfo calls. It runs right after the service
// container is built, before anything can start a plugin process (the
// pre-warm, a configuration sync's reconcile, a request): Enterprise plugins
// ask for the license as soon as their session is ready, and one that is told
// "community" exits. The plugin manager refuses to start a plugin until this
// has run (plugins.ErrLicensingNotConfigured).
func wirePluginLicensing(pm interface{ GetManagementServer() interface{} }, licensingService services.LicensingServiceInterface) {
	setter, ok := pm.GetManagementServer().(interface {
		SetLicensingService(services.LicensingServiceInterface)
	})
	if !ok {
		log.Warn().Msg("The plugin management server takes no licensing service; plugins cannot check the license")
		return
	}
	setter.SetLicensingService(licensingService)
	log.Debug().Msg("Licensing service wired to management server for plugin access")
}

// licenseThenDatabase is the start of the microgateway in the order that
// matters: the license is validated before the database is opened.
//
// Starting on a database changes it: the migration adds what this version
// needs, and since 2.3 a standalone gateway's first start replaces the API
// tokens it stored with their hashes, which an earlier version cannot use.
// A microgateway that will not run (Enterprise, with a license that is
// missing, expired or not valid for it) must exit before any of that, so
// the database is still the one the previous version left and that version
// can be started on it again. Validating a license needs no database.
//
// It exits the process when the license is refused, when the database
// cannot be opened or migrated, and, with migrateOnly, after the migration.
// newLicensing is licensing.NewService (Community: nothing to validate).
func licenseThenDatabase(cfg *config.Config, migrateOnly bool, newLicensing func(licensing.Config) licensing.Service) (licensing.Service, *gorm.DB) {
	// Initialize and start licensing service (ENT: validates license, CE: no-op)
	licensingService := newLicensing(licensing.Config{
		LicenseKey:          os.Getenv("TYK_AI_LICENSE"),
		ValidityCheckPeriod: 24 * time.Hour, // Re-validate every 24 hours
	})
	if err := licensingService.Start(); err != nil {
		log.Fatal().Err(err).Msg("License validation failed; the database was not opened")
	}

	// Connect to database
	db, err := database.Connect(databaseConfig(cfg))
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to connect to database")
	}

	// Run migrations if requested or auto-migrate is enabled
	if migrateOnly || cfg.Database.AutoMigrate {
		log.Info().Msg("Running database migrations...")
		if err := database.Migrate(db); err != nil {
			log.Fatal().Err(err).Msg("Failed to run migrations")
		}
		if migrateOnly {
			log.Info().Msg("Migrations completed successfully")
			os.Exit(0)
		}
	}

	// Check database health
	if err := database.IsHealthy(db); err != nil {
		log.Fatal().Err(err).Msg("Database health check failed")
	}
	return licensingService, db
}

// mustStartEdgeClient connects the edge to a control plane, or, with
// EDGE_START_FROM_LAST_KNOWN_GOOD and no control plane answering, returns
// the stored snapshot the edge will serve (nil when connected). When neither
// is possible the edge cannot run: it logs the reason and exits non-zero.
func mustStartEdgeClient(edgeClient *grpc.SimpleEdgeClient, db *gorm.DB) *services.LastKnownGood {
	// Each contact with a control plane is recorded, so that a later start
	// without one knows how long the edge has been on its own.
	edgeClient.RecordControlContactsIn(db)
	lastKnownGood, err := edgeClient.StartWithLastKnownGood(db)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to connect to control server - edge cannot start without configuration")
	}
	return lastKnownGood
}
