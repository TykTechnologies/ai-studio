// Package edge connects a Microgateway in edge mode to its control plane.
// cmd/microgateway and the end-to-end tests that run an assembled edge
// (tests/projectse2e) both use it, so the tests run the wiring of the real
// binary: its event subscriptions, handlers and services.
package edge

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/grpc"
	"github.com/TykTechnologies/midsommar/microgateway/internal/providers"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// credentialSyncTimeout bounds one credential sync: a full stream of 50,000
// credentials is about 8 MB and takes seconds.
const credentialSyncTimeout = 5 * time.Minute

// Edge is an edge's connection to its control plane. In order: New, start
// Client (setting LastKnownGood when it did not connect), create the service
// container, Attach, Connect, create the server, SetReloader.
type Edge struct {
	Client        *grpc.SimpleEdgeClient
	TokenBindings *services.TokenBindingStore // the token binding table (TAS-51)
	// LastKnownGood is set when no control plane answered and the edge
	// starts from the snapshot stored in its database instead
	// (EDGE_START_FROM_LAST_KNOWN_GOOD).
	LastKnownGood *services.LastKnownGood
	// IdentityDenials reports identity refusals to the control plane.
	IdentityDenials *identityaudit.EdgeReporter
	BudgetSync      *services.BudgetSyncHandler

	cfg           *config.Config
	db            *gorm.DB
	reloadHandler *services.EdgeReloadHandler
	// reloader refreshes the AI Gateway's in-memory LLMs; set once the
	// server exists. Every configuration sync calls it: the reload handler's
	// own reload is skipped when the pushed snapshot already arrived through
	// the config-change callback, which left the gateway serving stale LLMs.
	reloader atomic.Pointer[func() error]
}

// New creates the edge's client, not started, and loads its token binding
// table. An error is that the table could not be loaded.
func New(cfg *config.Config, db *gorm.DB, version, buildHash, buildTime string) (*Edge, error) {
	client := grpc.NewSimpleEdgeClient(cfg, version, buildHash, buildTime)
	// The token binding table (TAS-51): loaded from the database, so it
	// is used before the control plane answers, and set before the
	// stream opens, so the full table sent on it is applied.
	// The control plane's lists are stored encrypted, as its snapshot
	// is. A key they cannot be stored with is left for the service
	// container to report.
	_ = services.PersistAppliedSnapshots(db, cfg.Security.EncryptionKey)
	tokenBindings, err := services.NewNamespaceTokenBindingStore(db, cfg.HubSpoke.EdgeNamespace)
	if err != nil {
		return nil, err
	}
	tokenBindings.SetMaxAge(cfg.HubSpoke.CredentialSyncMaxAge)
	client.SetTokenBindings(tokenBindings)
	return &Edge{Client: client, TokenBindings: tokenBindings, cfg: cfg, db: db}, nil
}

// Attach has the services ask the control plane through the client.
func (e *Edge) Attach(serviceContainer *services.ServiceContainer) {
	edgeClient := e.Client
	serviceContainer.TokenBindings = e.TokenBindings
	serviceContainer.TokenClients = edgeClient
	serviceContainer.TokenUsers = edgeClient
	serviceContainer.AccessTokens = edgeClient
	serviceContainer.ReportedRepositories = services.NewReportedRepositories(edgeClient)
	// Users for verified token subjects are provisioned on the
	// hub, which this edge asks on its control stream, never on
	// the event bus plugins see: the request carries the token
	// (TAS-84 znqr.27).
	serviceContainer.UserProvision = edgeClient.RequestUserProvision
	e.IdentityDenials = identityaudit.NewEdgeReporter(0, edgeClient.SendIdentityDenial)
	serviceContainer.IdentityDenied = e.IdentityDenials.Report
}

// Connect wires the started client to the services of hub, applies the
// configuration it already has and starts the plugins.
func (e *Edge) Connect(hub *services.HubSpokeServiceContainer) {
	cfg, db, edgeClient := e.cfg, e.db, e.Client
	serviceContainer := hub.ServiceContainer
	grpcProvider, ok := hub.ConfigProvider.(*providers.GRPCProvider)
	if !ok {
		return
	}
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
			if reload := e.reloader.Load(); reload != nil {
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
	if hybridGateway, ok := hub.GatewayService.(*services.HybridGatewayService); ok {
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
			// of the start keeps working.
			edgeClient.SyncCredentialsOnContact(list)
			go list.Run(context.Background(), edgeClient, credentialSyncTimeout)
			// The edge registered before the hooks were set.
			list.KickFor(services.SyncTriggerRegistration)
			log.Info().Msg("Full credential sync: keys are validated from the synced, hashed list")
		}
	}

	// Create and connect edge reload handler for distributed reload operations
	syncService := services.NewEdgeSyncService(db, cfg.HubSpoke.EdgeNamespace)
	e.reloadHandler = services.NewEdgeReloadHandler(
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
		nil, // Gateway reloader will be set after Server is created (SetReloader)
	)
	edgeClient.SetReloadHandler(e.reloadHandler)
	e.reloadHandler.SetPluginReconciler(func() error {
		return serviceContainer.PluginManager.ReconcilePlugins(context.Background())
	})

	// An edge that started from last-known-good keeps looking for
	// a control plane now that it can apply what one sends. The
	// first registration brings the live configuration.
	if e.LastKnownGood != nil {
		edgeClient.StartReconnecting()
	}
	log.Debug().Msg("Edge reload handler created - gateway reloader will be set after server creation")

	// Create and connect budget sync handler for multi-edge budget synchronization
	e.BudgetSync = services.NewBudgetSyncHandler(db)
	edgeClient.SetBudgetSyncHandler(e.BudgetSync)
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

// SetReloader sets what reloads the server's gateway after a configuration
// sync, and calls it: a sync that finished while the server was being built
// is picked up here.
func (e *Edge) SetReloader(reload func() error) {
	if e.reloadHandler != nil {
		e.reloadHandler.SetGatewayReloader(reload)
		log.Debug().Msg("Gateway reloader (srv.Reload) set on edge reload handler")
	}
	e.reloader.Store(&reload)
	if err := reload(); err != nil {
		log.Error().Err(err).Msg("Failed to reload gateway after startup")
	}
}
