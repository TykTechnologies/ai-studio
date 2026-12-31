// grpc/control_server.go
package grpc

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/TykTechnologies/midsommar/v2/pkg/fipsinfo"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity/authidentitypb"
	"github.com/TykTechnologies/midsommar/v2/pkg/config"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestid"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/pkg/snapshotguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services/pushes"
	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/services/edge_management"
	"github.com/TykTechnologies/midsommar/v2/services/entitlements"
	"github.com/TykTechnologies/midsommar/v2/services/governed_metadata"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/pkg/tracing"
)

// DEFAULT_ENCRYPTION_KEY is used when MICROGATEWAY_ENCRYPTION_KEY is not set
// CRITICAL SECURITY WARNING: This MUST be changed in production!
const DEFAULT_ENCRYPTION_KEY = "DEFAULT_INSECURE_KEY_CHANGE_ME!!"

// EdgePayloadRouter interface for routing edge payloads to plugins
type EdgePayloadRouter interface {
	RouteEdgePayload(ctx context.Context, payload *pb.PluginControlPayload) error
}

// EdgePayloadForwarder takes an edge's plugin payloads to another replica
// that hosts the plugins, for a replica without them (a headless control
// plane): a whole batch at once, all or none. A nil error means they are
// queued for that replica, not that a plugin has handled them.
type EdgePayloadForwarder interface {
	ForwardEdgePayloads(ctx context.Context, payloads []*pb.PluginControlPayload) error
}

// EdgeInstance represents an active edge instance connection
type EdgeInstanceConnection struct {
	EdgeID        string
	Namespace     string
	Status        string
	Version       string
	SessionID     string
	Stream        pb.ConfigurationSyncService_SubscribeToChangesServer
	LastHeartbeat time.Time

	// openedAt is when the stream registered; heartbeatSeen is set by its
	// first heartbeat (under mu). Together they say whether the edge is
	// ready for pushes (see pushReady).
	openedAt      time.Time
	heartbeatSeen bool

	// Event bridge components for this connection
	streamAdapter *eventbridge.StreamAdapter
	eventBridge   *eventbridge.Bridge
	bridgeCtx     context.Context
	bridgeCancel  context.CancelFunc

	// reportClosed: the push coordinator hears once that the stream ended.
	reportClosed sync.Once

	// Mutex to protect concurrent access to EdgeInstanceConnection fields
	mu sync.RWMutex

	// tokenBindings is the token binding table last sent (token_bindings.go).
	tokenBindings edgeTokenBindings

	// identityDenials records the refusals the edge reports
	// (identity_denial.go).
	identityDenials *identityaudit.EdgeReporter
	// denialIntake limits what the edge's reports cost before that.
	denialIntake denialIntake
}

// ControlServer implements the ConfigurationSyncService for AI Studio control instances
type ControlServer struct {
	pb.UnimplementedConfigurationSyncServiceServer

	// tokenBindingsPushTimer debounces token binding table pushes
	// (tokenBindingsChanged), under tokenBindingsPushMu.
	tokenBindingsPushMu    sync.Mutex
	tokenBindingsPushTimer *time.Timer
	// entitlementsRecheckTimer is the next of the pushes
	// entitlementsRechecks after the last TopicEntitlementsChanged, under
	// tokenBindingsPushMu.
	entitlementsRecheckTimer *time.Timer
	// configCoalesce coalesces bursts of configuration changes into few
	// checksum recomputes (config_change_coalesce.go).
	configCoalesce configChangeCoalescer
	// tokenBindingTables caches each namespace's binding table for pushes
	// and heartbeats (token_bindings.go).
	tokenBindingTables tokenBindingTables

	// edgeExceptionHits records the guardrail exception hits edges report
	// (exceptionHitRecorder).
	edgeExceptionHitsOnce sync.Once
	edgeExceptionHits     *services.GuardrailExceptionHits

	// tokenClientProvisioner auto-provisions Apps for token clients
	// (ProvisionTokenClient); nil: bound clients only.
	tokenClientProvisioner TokenClientProvisioner

	db     *gorm.DB
	config *Config

	// Governed metadata reader (Enterprise); nil means no governed metadata in snapshots.
	governedMetadata governed_metadata.SnapshotReader

	// projects: the projects settings and App projects edges get
	// (snapshot_projects.go); nil: none.
	projects ProjectsSource

	// snapshotDigests holds the keyed plaintext digest of each secret
	// ciphertext encryptForMicrogateway returned, until the snapshot that
	// carries it is checksummed (snapshot_secret_digests.go).
	snapshotDigests snapshotDigests

	// logOnlyWithheld says, per canonical namespace, whether the last snapshot
	// this replica built left the log-only filters out
	// (withholdLogOnlyFilters): string -> bool.
	logOnlyWithheld sync.Map

	// Edge instance management
	edgeConnections      map[string]*EdgeInstanceConnection
	edgeMutex            sync.RWMutex
	maxConcurrentStreams int // Maximum number of concurrent gRPC streams

	// Edge management service (CE: forces "default", ENT: multi-tenant)
	edgeManagementService edge_management.Service

	// entitlements decides which namespaces are licensed (ENT: licence
	// namespace slots; CE: all). Set by SetEntitlements; read through
	// entitlementsService.
	entMu           sync.RWMutex
	entitlementsSvc entitlements.Service
	// entChanged wakes the namespace sweep loop when the service changes.
	entChanged chan struct{}

	// gRPC server, set by Serve and read by Stop
	serverMu   sync.Mutex
	grpcServer *grpc.Server

	// Cleanup ticker for stale connections
	cleanupTicker *time.Ticker

	// stopping is closed by Stop: every edge stream handler returns, so
	// the edges reconnect (to another replica) and pushes in flight on
	// them are requeued at once.
	stopping     chan struct{}
	// receivers counts the receive loops and event bridges of the edge
	// streams, which can outlive their handlers. Stop waits for them.
	receivers    sync.WaitGroup
	stoppingOnce sync.Once

	// pushes delivers configuration pushes to the edges whose streams this
	// replica holds (services/pushes; set after creation).
	pushes PushDelivery
	// pushReadyGrace: a stream gets pushes once it has sent a heartbeat, or
	// once it has been open this long (see pushReady).
	pushReadyGrace time.Duration

	// Plugin manager for routing edge payloads to plugins
	pluginManager EdgePayloadRouter
	// edgePayloads takes the payloads to a replica with plugins when this
	// one has none (a headless control plane).
	edgePayloads EdgePayloadForwarder

	// Event bridge: local event bus for control node
	eventBus eventbridge.Bus

	// tokenUserProvision provisions the users edges ask for for verified
	// token subjects (TAS-84 znqr.27); nil drops their requests.
	tokenUserProvision atomic.Pointer[tokenUserProvisioner]
	// identityDenialRecorder audits the refusals edges report
	// (SetIdentityDenialRecorder).
	identityDenialRecorder atomic.Pointer[IdentityDenialRecorder]

	// Budget sync service for multi-edge budget synchronization
	budgetSyncService *BudgetSyncService

	// encryptionKey is the validated key credentials are encrypted with for edges.
	encryptionKey string

	// nodeID is this replica's cluster node ID, recorded as the owner of the
	// edge streams it holds.
	nodeID string
}

// Config holds the control server configuration
type Config struct {
	GRPCPort             int
	GRPCHost             string
	TLSEnabled           bool
	TLSCertPath          string
	TLSKeyPath           string
	// TLSConfig, when set, is used for TLS instead of TLSCertPath and
	// TLSKeyPath (and whatever TLSEnabled says): an embedding host supplies
	// its own certificates, cipher suites and minimum version.
	TLSConfig            *tls.Config
	AuthToken            string
	NextAuthToken        string
	MaxConcurrentStreams int // Maximum number of concurrent gRPC streams (default 1000)
	// EncryptionKey is the 32-character key edges use to decrypt the
	// credentials sent to them. Empty means MICROGATEWAY_ENCRYPTION_KEY.
	EncryptionKey string
	// NodeID identifies this Studio replica (pkg/cluster). It is recorded as
	// the owner of every edge stream this server holds. Empty means
	// "control", for a single replica.
	NodeID string
	// Headless: this server belongs to a headless control plane
	// (studio.NewControlPlane), which has no Studio service to update users
	// with. Edges are told so, instead of taking it for an older version.
	Headless bool
	// BudgetSyncInterval is how often budget usage is synced to edges.
	// Zero means BUDGET_SYNC_INTERVAL, or 30s.
	BudgetSyncInterval time.Duration

	// MaxMessageSize bounds a message in either direction, in bytes (zero:
	// 16 MB, the edge's own GRPC_MAX_MESSAGE_SIZE default). Configuration
	// snapshots and analytics pulses outgrow gRPC's 4 MB default.
	MaxMessageSize int
	// KeepaliveMinTime is the shortest interval between client pings the
	// server accepts, with or without an open stream (zero: 10s; edges ping
	// every 30s). A client pinging more often is disconnected.
	KeepaliveMinTime time.Duration
	// MaxConnectionAge, when set, closes each connection after about this
	// long, so edges spread again over replicas behind a load balancer;
	// streams get MaxConnectionAgeGrace to finish. Zero keeps connections
	// open: an edge's stream is long-lived, and pushes in flight on a closed
	// stream go back to pending.
	MaxConnectionAge      time.Duration
	MaxConnectionAgeGrace time.Duration
}

// Keepalive and size defaults for the control server.
const (
	defaultMaxMessageSize   = 16 * 1024 * 1024
	defaultKeepaliveMinTime = 10 * time.Second
	// The server pings a connection idle this long and drops it when the
	// ping is not answered within the timeout (a half-open edge).
	defaultKeepaliveTime    = 30 * time.Second
	defaultKeepaliveTimeout = 5 * time.Second
)

// serverTuning is Config's transport settings with the defaults applied.
type serverTuning struct {
	maxMessageSize                          int
	keepaliveMinTime                        time.Duration
	keepaliveTime, keepaliveTimeout         time.Duration
	maxConnectionAge, maxConnectionAgeGrace time.Duration
}

func (c *Config) serverTuning() serverTuning {
	t := serverTuning{
		maxMessageSize:        c.MaxMessageSize,
		keepaliveMinTime:      c.KeepaliveMinTime,
		keepaliveTime:         defaultKeepaliveTime,
		keepaliveTimeout:      defaultKeepaliveTimeout,
		maxConnectionAge:      c.MaxConnectionAge,
		maxConnectionAgeGrace: c.MaxConnectionAgeGrace,
	}
	if t.maxMessageSize <= 0 {
		t.maxMessageSize = defaultMaxMessageSize
	}
	if t.keepaliveMinTime <= 0 {
		t.keepaliveMinTime = defaultKeepaliveMinTime
	}
	return t
}

// serverOptions are the transport options every control server listener
// gets: keepalive that admits the edges' pings and message sizes that fit a
// full snapshot. (MaxConcurrentStreams limits edge streams across all
// connections, in SubscribeToChanges, not HTTP/2 streams per connection.)
func (t serverTuning) serverOptions() []grpc.ServerOption {
	params := keepalive.ServerParameters{Time: t.keepaliveTime, Timeout: t.keepaliveTimeout}
	if t.maxConnectionAge > 0 {
		params.MaxConnectionAge = t.maxConnectionAge
		params.MaxConnectionAgeGrace = t.maxConnectionAgeGrace
	}
	return []grpc.ServerOption{
		grpc.KeepaliveParams(params),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             t.keepaliveMinTime,
			PermitWithoutStream: true,
		}),
		grpc.MaxRecvMsgSize(t.maxMessageSize),
		grpc.MaxSendMsgSize(t.maxMessageSize),
	}
}

// validateEncryptionKey checks the key edges use to decrypt the credentials
// the control server sends them.
func validateEncryptionKey(key string) error {
	switch {
	case key == "":
		return errors.New("MICROGATEWAY_ENCRYPTION_KEY is required but not set; set a secure 32-character random key")
	case len(key) != 32:
		return fmt.Errorf("MICROGATEWAY_ENCRYPTION_KEY must be exactly 32 characters long, got %d", len(key))
	case key == DEFAULT_ENCRYPTION_KEY:
		return errors.New("MICROGATEWAY_ENCRYPTION_KEY cannot use the default insecure key; generate a secure 32-character random key")
	}
	return nil
}

// NewControlServer creates a new control server for AI Studio. It fails when
// the microgateway encryption key is missing or insecure.
func NewControlServer(cfg *Config, db *gorm.DB) (*ControlServer, error) {
	// Edges' RPCs fail fast during a database failover rather than wait
	// for a new primary: an edge answered "unavailable" moves to its other
	// control plane (pkg/dbhold).
	db = dbhold.Unheld(db)
	// Set default connection limit if not specified
	maxStreams := cfg.MaxConcurrentStreams
	if maxStreams <= 0 {
		maxStreams = 1000 // Sensible default
	}

	encryptionKey := cfg.EncryptionKey
	if encryptionKey == "" {
		encryptionKey = os.Getenv("MICROGATEWAY_ENCRYPTION_KEY")
	}
	if err := validateEncryptionKey(encryptionKey); err != nil {
		return nil, err
	}

	logger.Log.Info().Msg("🔒 MICROGATEWAY_ENCRYPTION_KEY configured correctly")

	server := &ControlServer{
		config:                cfg,
		db:                    db,
		edgeConnections:       make(map[string]*EdgeInstanceConnection),
		stopping:              make(chan struct{}),
		maxConcurrentStreams:  maxStreams,
		edgeManagementService: edge_management.NewService(db),
		// No licensing service yet: on Enterprise no non-default
		// namespace is licensed until the host calls SetEntitlements.
		entitlementsSvc: entitlements.NewService(entitlements.Deps{DB: db}),
		entChanged:      make(chan struct{}, 1),
		eventBus:        eventbridge.NewBus(),
		encryptionKey:   encryptionKey,
		nodeID:          cfg.NodeID,
		pushReadyGrace:  defaultPushReadyGrace,
	}
	if server.nodeID == "" {
		server.nodeID = "control"
	}

	// Edge analytics pulses are recorded through the process-wide analytics
	// handler, which the host starts (pkg/studio does, after its migrations,
	// with a context it cancels on Stop). Starting it here used to create
	// analytics tables outside the migration lock.

	logger.Log.Debug().Msg("Event bridge bus initialized for control server")

	// Subscribe to config change events to trigger checksum recomputation
	server.subscribeToConfigChanges()

	// Initialize budget sync service for multi-edge budget synchronization
	server.budgetSyncService = NewBudgetSyncService(db, server.eventBus)
	if cfg.BudgetSyncInterval > 0 {
		server.budgetSyncService.syncInterval = cfg.BudgetSyncInterval
	}
	server.budgetSyncService.Start()
	logger.Log.Debug().Msg("Budget sync service initialized for control server")

	// Start cleanup routine
	server.startCleanupRoutine()

	return server, nil
}

// SetEntitlements sets the entitlements service that decides which edge
// namespaces are licensed. The host passes the one its licence feeds.
func (s *ControlServer) SetEntitlements(e entitlements.Service) {
	s.entMu.Lock()
	s.entitlementsSvc = e
	s.entMu.Unlock()
	select {
	case s.entChanged <- struct{}{}:
	default:
	}
}

func (s *ControlServer) entitlementsService() entitlements.Service {
	s.entMu.RLock()
	defer s.entMu.RUnlock()
	return s.entitlementsSvc
}

// admitNamespace claims a licensed slot for ns if it has none and one is
// free, and records the outcome on every edge in ns. An edge never moves
// between namespaces (it is bound to the one it registered in), so there
// is no slot to move with it. A failure to decide is treated as
// unlicensed.
func (s *ControlServer) admitNamespace(ns string) bool {
	licensed, err := s.entitlementsService().AdmitNamespace(s.db, ns)
	if err != nil {
		logger.Log.Error().Err(err).Str("namespace", ns).Msg("Failed to check the namespace's licence; treating it as unlicensed")
		licensed = false
	}
	state := ""
	if !licensed {
		state = models.EdgeLicenseStateUnlicensed
	}
	if err := s.db.Model(&models.EdgeInstance{}).Where("namespace IN ?", models.NamespaceAliases(ns)).
		Update("license_state", state).Error; err != nil {
		logger.Log.Warn().Err(err).Str("namespace", ns).Msg("Failed to record the namespace's licence state on its edges")
	}
	return licensed
}

// sweepNamespaces releases idle namespace slots and admits waiting
// namespaces (Enterprise).
func (s *ControlServer) sweepNamespaces() {
	if err := s.entitlementsService().Sweep(s.db); err != nil {
		logger.Log.Warn().Err(err).Msg("Namespace licence sweep failed")
	}
}

// namespaceLicensed reports whether ns holds a licensed slot (or is the
// default namespace).
func (s *ControlServer) namespaceLicensed(ns string) bool {
	return s.entitlementsService().IsNamespaceLicensed(s.db, ns)
}

// unlicensedNamespaceMessage tells an edge why it gets no configuration.
func unlicensedNamespaceMessage(ns string) string {
	return fmt.Sprintf("namespace %q is not licensed: the licence has no free namespace slot, so edges in it get no configuration", ns)
}

// SetEdgeBudgetSource has the budget sync push budget blocks to edges and
// raise budget alerts for edge spend (Enterprise).
func (s *ControlServer) SetEdgeBudgetSource(src EdgeBudgetSource) {
	if s.budgetSyncService != nil {
		s.budgetSyncService.SetEdgeBudgetSource(src)
	}
}

// SetIdentityAlerts has the budget sync raise the alerts of budgets per
// signed-in user and agent type (Enterprise).
func (s *ControlServer) SetIdentityAlerts(raise func([]budget.IdentityBudgetData)) {
	if s.budgetSyncService != nil {
		s.budgetSyncService.SetIdentityAlerts(raise)
	}
}

// Start listens on the configured host and port and serves the gRPC control
// server until Stop is called.
func (s *ControlServer) Start() error {
	addr := fmt.Sprintf("%s:%d", s.config.GRPCHost, s.config.GRPCPort)
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("failed to listen on %s: %w", addr, err)
	}
	return s.Serve(listener)
}

// Serve serves the gRPC control server on listener until Stop is called. An
// embedding host uses it to supply its own listener.
func (s *ControlServer) Serve(listener net.Listener) error {
	// Setup gRPC server options
	opts := s.config.serverTuning().serverOptions()

	// Add TLS: the host's own configuration, or the configured files
	if s.config.TLSConfig != nil {
		opts = append(opts, grpc.Creds(credentials.NewTLS(s.config.TLSConfig)))
	} else if s.config.TLSEnabled {
		creds, err := credentials.NewServerTLSFromFile(
			s.config.TLSCertPath,
			s.config.TLSKeyPath,
		)
		if err != nil {
			listener.Close()
			return fmt.Errorf("failed to load TLS credentials: %w", err)
		}
		opts = append(opts, grpc.Creds(creds))
	}

	// Panic recovery, then authentication
	opts = append(opts, s.interceptors()...)
	// A server span per edge RPC, joined to the edge's client span. The
	// SubscribeToChanges stream lives as long as the connection: not traced.
	opts = append(opts, grpc.StatsHandler(tracing.GRPCServerHandler(pb.ConfigurationSyncService_SubscribeToChanges_FullMethodName)))

	// Create gRPC server
	server := grpc.NewServer(opts...)
	pb.RegisterConfigurationSyncServiceServer(server, s)
	s.serverMu.Lock()
	select {
	case <-s.stopping:
		// Stop ran before this server existed, so it had nothing to stop.
		s.serverMu.Unlock()
		listener.Close()
		return nil
	default:
	}
	s.grpcServer = server
	s.serverMu.Unlock()

	logger.Log.Info().Str("address", listener.Addr().String()).Msg("Starting AI Studio gRPC control server")

	// Start serving
	if err := server.Serve(listener); err != nil {
		// Stop between building the server and serving it: the shutdown
		// asked for, not a failure.
		if errors.Is(err, grpc.ErrServerStopped) {
			return nil
		}
		return fmt.Errorf("gRPC server failed: %w", err)
	}

	return nil
}

// Stop stops the gRPC server gracefully
func (s *ControlServer) Stop() {
	logger.Log.Info().Msg("Stopping AI Studio gRPC control server")

	// Stop budget sync service
	if s.budgetSyncService != nil {
		s.budgetSyncService.Stop()
	}

	// Stop cleanup routine
	if s.cleanupTicker != nil {
		s.cleanupTicker.Stop()
	}

	// End the edge streams first: GracefulStop waits for every stream to
	// end, and an edge's stream only ends when this side or the edge ends
	// it. The edges reconnect with backoff, to another replica if there is
	// one. (No ShutdownRequested notice: the edge client stops for good on
	// it, which is wrong when only this replica is going away.)
	s.stoppingOnce.Do(func() { close(s.stopping) })
	s.stopTokenBindingsPush()
	s.stopConfigChanges()

	s.serverMu.Lock()
	server := s.grpcServer
	s.serverMu.Unlock()
	if server != nil {
		limit := time.After(stopGracePeriod)
		done := make(chan struct{})
		go func() {
			defer close(done)
			server.GracefulStop()
			// The handlers have returned, which ends their streams, but a
			// receive loop may still be handling a message and have to clean
			// up after it, and a bridge may still be publishing an event.
			s.receivers.Wait()
		}()
		select {
		case <-done:
			return
		case <-time.After(stopGracePeriod * 9 / 10):
			logger.Log.Warn().Msg("gRPC control server did not stop gracefully in time; closing remaining connections")
			server.Stop()
		}
		select {
		case <-done:
		case <-limit:
			logger.Log.Warn().Dur("grace", stopGracePeriod).Msg("gRPC calls or edge streams are still being handled after the stop; an edge may show as connected until it reconnects")
		}
	}
}

// stopGracePeriod bounds how long Stop waits, for in-flight unary calls and
// the receive loops of the edge streams together: Studio's whole shutdown has
// 30 seconds. After nine tenths of it the remaining connections are closed,
// and what is left is for the cleanup after that.
var stopGracePeriod = 10 * time.Second

// RegisterEdge handles edge instance registration
func (s *ControlServer) RegisterEdge(ctx context.Context, req *pb.EdgeRegistrationRequest) (*pb.EdgeRegistrationResponse, error) {
	// The namespace is the credential's (CE: always "default"). A request
	// naming another one is refused.
	namespace, err := s.requestNamespace(ctx, req.EdgeNamespace)
	if err != nil {
		return nil, err
	}

	logger.Log.Debug().
		Str("edge_id", req.EdgeId).
		Str("requested_namespace", req.EdgeNamespace).
		Str("assigned_namespace", namespace).
		Str("version", req.Version).
		Msg("AI Studio control server: edge registration request")

	// Generate session ID
	sessionID := uuid.New().String()

	// Create or update edge instance in database
	var edgeInstance models.EdgeInstance
	err = edgeInstance.GetByEdgeID(s.db, req.EdgeId)
	if err != nil && err != gorm.ErrRecordNotFound {
		return nil, status.Error(codes.Internal, "failed to check edge instance")
	}

	if err == gorm.ErrRecordNotFound {
		// Create new edge instance
		edgeInstance = models.EdgeInstance{
			EdgeID:    req.EdgeId,
			Namespace: namespace, // Use normalized namespace
			Version:   req.Version,
			BuildHash: req.BuildHash,
			Status:    models.EdgeStatusRegistered,
			SessionID: sessionID,
			FIPS:      edgeFIPSStatus(req.GetHealth()),
		}

		// Convert metadata
		if req.Metadata != nil {
			metadata := make(map[string]interface{})
			for k, v := range req.Metadata {
				metadata[k] = v
			}
			edgeInstance.Metadata = metadata
		}

		if err := edgeInstance.Create(s.db); err != nil {
			return nil, status.Error(codes.Internal, "failed to create edge instance")
		}
	} else {
		// An edge ID is bound to the namespace it registered in: the same
		// namespace re-registers (a restart), another is refused.
		if models.CanonicalNamespace(edgeInstance.Namespace) != namespace {
			logger.Log.Warn().Str("edge_id", req.EdgeId).Str("registered_namespace", edgeInstance.Namespace).Str("token_namespace", namespace).
				Msg("Edge registration refused: the edge ID is registered in another namespace")
			return nil, status.Error(codes.PermissionDenied, edgeElsewhereMessage(req.EdgeId, edgeInstance.Namespace, namespace)+
				"; an administrator must delete the edge before it can register in another namespace")
		}
		edgeInstance.Namespace = namespace // canonical spelling
		edgeInstance.Version = req.Version
		edgeInstance.BuildHash = req.BuildHash
		edgeInstance.Status = models.EdgeStatusRegistered
		edgeInstance.SessionID = sessionID
		// What this registration reports, so an edge downgraded to a release
		// that does not report it shows as unknown again.
		edgeInstance.FIPS = edgeFIPSStatus(req.GetHealth())

		if req.Metadata != nil {
			metadata := make(map[string]interface{})
			for k, v := range req.Metadata {
				metadata[k] = v
			}
			edgeInstance.Metadata = metadata
		}

		// Omit the stream ownership columns: a stream on another replica may
		// have claimed the edge since the row was read.
		if err := s.db.Omit("OwnerNodeID", "StreamSessionID").Save(&edgeInstance).Error; err != nil {
			return nil, status.Error(codes.Internal, "failed to update edge instance")
		}
	}

	// An edge in a namespace over the licence registers but gets no
	// configuration.
	if !s.admitNamespace(namespace) {
		logger.Log.Warn().Str("edge_id", req.EdgeId).Str("namespace", namespace).Msg("Edge registered in an unlicensed namespace; it gets no configuration")
		return &pb.EdgeRegistrationResponse{
			Success:   true,
			Message:   "Edge registered with AI Studio, but " + unlicensedNamespaceMessage(namespace),
			SessionId: sessionID,
		}, nil
	}

	// Get initial configuration using normalized namespace
	initialConfig, err := s.getConfigurationSnapshot(namespace)
	if err != nil {
		// No initial configuration rather than an empty one: an edge applies
		// what it is sent, and an empty snapshot would retire its whole
		// configuration. It keeps what it has and gets the next snapshot.
		logger.Log.Error().Err(err).Str("edge_id", req.EdgeId).Msg("Failed to get initial configuration; the edge keeps its current configuration")
		initialConfig = nil
	}

	// Update edge sync status - since the edge is receiving the latest config at registration,
	// it should be marked as in_sync to avoid false "pending" status before first heartbeat
	if initialConfig != nil && initialConfig.Checksum != "" {
		// UpdateSyncStatus sets the fields and compares with the stored
		// state to decide whether the ack time advances.
		if err := edgeInstance.UpdateSyncStatus(s.db, initialConfig.Checksum, initialConfig.Version, models.EdgeSyncStatusInSync); err != nil {
			logger.Log.Error().Err(err).Str("edge_id", req.EdgeId).Msg("Failed to update edge sync status on registration")
		} else {
			logger.Log.Debug().
				Str("edge_id", req.EdgeId).
				Str("checksum", initialConfig.Checksum).
				Str("version", initialConfig.Version).
				Msg("Set edge sync status to in_sync on registration")
		}
	}

	return &pb.EdgeRegistrationResponse{
		Success:       true,
		Message:       "Edge registered successfully with AI Studio",
		SessionId:     sessionID,
		InitialConfig: initialConfig,
	}, nil
}

// GetFullConfiguration retrieves a complete configuration snapshot for an edge.
// This is the path a reload uses (microgateway RequestFullSync). The namespace
// is the credential's; an edge ID registered in another namespace is
// refused, and an unknown one cannot pick a namespace. The pulling edge is
// marked in sync at once, as the stream ConfigRequest path does, rather than
// waiting for a heartbeat.
func (s *ControlServer) GetFullConfiguration(ctx context.Context, req *pb.ConfigurationRequest) (*pb.ConfigurationSnapshot, error) {
	namespace, err := s.requestNamespace(ctx, req.EdgeNamespace)
	if err != nil {
		return nil, err
	}
	edgeKnown, err := s.edgeInNamespace(ctx, namespace, req.EdgeId)
	if err != nil {
		return nil, err
	}

	logger.Log.Debug().
		Str("edge_id", req.EdgeId).
		Str("requested_namespace", req.EdgeNamespace).
		Str("namespace", namespace).
		Msg("AI Studio control server: full configuration request")

	if !s.namespaceLicensed(namespace) {
		return nil, status.Error(codes.FailedPrecondition, unlicensedNamespaceMessage(namespace))
	}

	snapshot, own, err := s.snapshotForEdge(req.EdgeId, namespace)
	if err != nil {
		return nil, status.Error(codes.Internal, fmt.Sprintf("failed to get configuration: %v", err))
	}
	if own {
		return snapshot, nil
	}

	// After the snapshot: getConfigurationSnapshot may have marked every edge
	// in the namespace pending (checksum changed); this edge now holds it.
	if edgeKnown {
		s.markEdgeInSync(req.EdgeId, snapshot)
	}

	return snapshot, nil
}

// markEdgeInSync records that the edge has just been handed the snapshot:
// sync status in_sync, loaded checksum/version and the ack time. Shared by
// the unary GetFullConfiguration and the stream ConfigRequest paths.
func (s *ControlServer) markEdgeInSync(edgeID string, snapshot *pb.ConfigurationSnapshot) {
	if snapshot == nil || snapshot.Checksum == "" {
		return
	}
	var edgeInstance models.EdgeInstance
	if err := edgeInstance.GetByEdgeID(s.db, edgeID); err != nil {
		logger.Log.Debug().Err(err).Str("edge_id", edgeID).Msg("Edge not found; sync status not updated after config delivery")
		return
	}
	if err := edgeInstance.UpdateSyncStatus(s.db, snapshot.Checksum, snapshot.Version, models.EdgeSyncStatusInSync); err != nil {
		logger.Log.Warn().Err(err).Str("edge_id", edgeID).Msg("Failed to update edge sync status after config delivery")
		return
	}
	logger.Log.Debug().
		Str("edge_id", edgeID).
		Str("checksum", snapshot.Checksum).
		Msg("Updated edge sync status to in_sync after config delivery")
}

// SubscribeToChanges handles bidirectional streaming for real-time updates
func (s *ControlServer) SubscribeToChanges(stream pb.ConfigurationSyncService_SubscribeToChangesServer) error {
	// Check concurrent stream limits to prevent DoS attacks
	s.edgeMutex.RLock()
	currentConnections := len(s.edgeConnections)
	s.edgeMutex.RUnlock()

	if currentConnections >= s.maxConcurrentStreams {
		logger.Log.Warn().
			Int("current_connections", currentConnections).
			Int("max_concurrent_streams", s.maxConcurrentStreams).
			Msg("🚨 SECURITY: Maximum concurrent streams exceeded - rejecting new connection")
		return status.Error(codes.ResourceExhausted, "maximum concurrent streams exceeded")
	}

	// Heartbeat responses, events, config snapshots and pushes are sent on
	// this stream from different goroutines; gRPC allows one Send at a time.
	stream = &serialSendStream{ConfigurationSyncService_SubscribeToChangesServer: stream}

	// registered is this stream's connection once the edge has registered.
	// The receive goroutine sets it; everything outside that goroutine reads
	// it from here, as the goroutine may still run when the stream is ended.
	var registered atomic.Pointer[EdgeInstanceConnection]
	registeredID := func() string {
		if c := registered.Load(); c != nil {
			return c.EdgeID
		}
		return ""
	}

	// Who cleans up: this handler sets ended, then reads registered and
	// releases that connection. The receive goroutine sets registered, and
	// reads ended after every message. A message it was still handling when
	// ended was set may have registered the edge, or claimed the stream, too
	// late for the handler: then the goroutine releases it (again) itself.
	// Whichever of the two writes last sees what the other wrote.
	var ended atomic.Bool

	// Handle incoming messages from edge. A panic handling one ends this
	// edge's stream (the edge reconnects and its pushes are retried), not
	// the process.
	recvPanicked := make(chan struct{})
	recvDone := make(chan struct{})
	// endStream ends the stream with an error the edge sees: a refused
	// registration or a token revoked since the stream opened.
	endStream := make(chan error, 1)
	s.receivers.Add(1)
	go func() {
		defer s.receivers.Done()
		defer func() {
			// Only this loop reports refusals. It waits for those being
			// recorded, which Stop does through receivers, but the cleanup
			// of the stream (recvDone) does not.
			if c := registered.Load(); c != nil {
				c.denialIntake.logHeld(c.EdgeID)
				c.identityDenials.Close()
			}
		}()
		defer close(recvDone)
		handling := false // a message, possibly since before ended was set
		defer func() {
			defer safe.Recover("edge stream end")
			if c := registered.Load(); c != nil && handling && ended.Load() {
				s.endEdgeStream(c)
			}
		}()
		defer safe.RecoverWith("edge stream receive", func() { close(recvPanicked) })
		var edgeID string
		var edgeConnection *EdgeInstanceConnection
		for {
			if handling && ended.Load() {
				return
			}
			handling = false
			msg, err := stream.Recv()
			if err != nil {
				logger.Log.Debug().Err(err).Str("edge_id", edgeID).Msg("Edge stream receive error")
				break
			}
			handling = true

			switch m := msg.Message.(type) {
			case *pb.EdgeMessage_Registration:
				// Handle registration in stream
				if edgeConnection == nil {
					// The namespace is the credential's; the edge ID must
					// not be registered in another one.
					// Not cancelled with the stream: a stream closing during
					// its registration is released below as before.
					normalizedNamespace, err := s.callerNamespace(context.WithoutCancel(stream.Context()), m.Registration.EdgeNamespace, m.Registration.EdgeId)
					if err != nil {
						logger.Log.Warn().Err(err).Str("edge_id", m.Registration.EdgeId).Msg("Edge stream registration refused")
						endStream <- err
						return
					}
					if ended.Load() {
						return
					}
					edgeID = m.Registration.EdgeId

					// Create bridge context for this connection
					bridgeCtx, bridgeCancel := context.WithCancel(context.Background())

					// Create stream adapter for event bridge
					streamAdapter := eventbridge.NewStreamAdapter(func(frame *eventbridge.EventFrame) error {
						logger.Log.Debug().
							Str("edge_id", edgeID).
							Str("event_id", frame.ID).
							Str("topic", frame.Topic).
							Str("origin", frame.Origin).
							Int32("direction", frame.Dir).
							Int("payload_len", len(frame.Payload)).
							Msg("Control sending event to edge via stream")

						err := stream.Send(&pb.ControlMessage{
							Message: &pb.ControlMessage_Event{
								Event: &pb.EventFrame{
									Id:      frame.ID,
									Topic:   frame.Topic,
									Origin:  frame.Origin,
									Dir:     frame.Dir,
									Payload: frame.Payload,
								},
							},
						})
						if err != nil {
							logger.Log.Error().
								Err(err).
								Str("edge_id", edgeID).
								Str("event_id", frame.ID).
								Msg("Control failed to send event to edge")
						} else {
							logger.Log.Debug().
								Str("edge_id", edgeID).
								Str("event_id", frame.ID).
								Str("topic", frame.Topic).
								Msg("Control successfully sent event to edge")
						}
						return err
					}, 100)

					// Create and start event bridge for this edge connection
					bridge := eventbridge.NewBridge(eventbridge.BridgeConfig{
						NodeID:    "control",
						IsControl: true,
					}, s.eventBus, streamAdapter)
					bridge.Start(bridgeCtx)
					s.receivers.Add(1)
					go func() {
						defer s.receivers.Done()
						<-bridgeCtx.Done() // endEdgeStream
						bridge.Wait(stopGracePeriod)
					}()

					// Every stream gets a session of its own: writes that end
					// it are conditional on it (see models.ReleaseEdgeStream).
					streamSession := uuid.New().String()

					s.edgeMutex.Lock()
					edgeConnection = &EdgeInstanceConnection{
						EdgeID:        m.Registration.EdgeId,
						Namespace:     normalizedNamespace, // Use normalized namespace for in-memory connection
						Status:        "connected",
						Version:       m.Registration.Version,
						SessionID:     streamSession,
						Stream:        stream,
						LastHeartbeat: time.Now(),
						openedAt:      time.Now(),
						streamAdapter: streamAdapter,
						eventBridge:   bridge,
						bridgeCtx:     bridgeCtx,
						bridgeCancel:  bridgeCancel,

						identityDenials: s.edgeIdentityDenials(edgeID, normalizedNamespace),
					}
					s.edgeConnections[edgeID] = edgeConnection
					registered.Store(edgeConnection)
					s.edgeMutex.Unlock()

					if found, err := models.ClaimEdgeStream(s.db, edgeID, s.nodeID, streamSession); err != nil {
						logger.Log.Error().Err(err).Str("edge_id", edgeID).Msg("Failed to record this replica as the edge's stream owner; pushes to it may not be routed here until its next heartbeat")
					} else if !found {
						logger.Log.Warn().Str("edge_id", edgeID).Msg("Edge opened a stream without being registered; it cannot receive pushes until it registers")
					}
					if ended.Load() {
						return // the deferred endEdgeStream releases the claim
					}

					logger.Log.Debug().Str("edge_id", edgeID).Str("stream_session", streamSession).Msg("Event bridge started for edge connection")

					// Deliver any push waiting for this edge.
					if p := s.pushDelivery(); p != nil {
						p.StreamOpened(edgeID)
					}

					// Send registration response
					streamMessage := "Stream connected to AI Studio"
					if !s.admitNamespace(normalizedNamespace) {
						streamMessage += ", but " + unlicensedNamespaceMessage(normalizedNamespace)
					}
					response := &pb.ControlMessage{
						Message: &pb.ControlMessage_RegistrationResponse{
							RegistrationResponse: &pb.EdgeRegistrationResponse{
								Success:   true,
								Message:   streamMessage,
								SessionId: edgeConnection.SessionID,
							},
						},
					}
					stream.Send(response)

					if err := s.sendTokenBindings(edgeConnection, stream, true, nil); err != nil {
						logger.Log.Warn().Err(err).Str("edge_id", edgeID).Msg("Failed to send the token binding table; the edge asks again at its next heartbeat")
					}
				}

			case *pb.EdgeMessage_TokenBindingRequest:
				if edgeConnection != nil {
					if err := s.sendTokenBindings(edgeConnection, stream, true, nil); err != nil {
						logger.Log.Warn().Err(err).Str("edge_id", edgeID).Msg("Failed to send the token binding table the edge asked for")
					}
				}

			case *pb.EdgeMessage_Heartbeat:
				// A revoked edge token ends the stream at the next
				// heartbeat, on the replica that holds it.
				if s.edgeTokenRevoked(stream.Context()) {
					logger.Log.Warn().Str("edge_id", edgeID).Msg("Edge token revoked; closing the edge's stream")
					endStream <- status.Error(codes.Unauthenticated, "edge token revoked")
					return
				}
				// Handle heartbeat
				if edgeConnection != nil {
					edgeConnection.mu.Lock()
					edgeConnection.LastHeartbeat = time.Now()
					firstHeartbeat := !edgeConnection.heartbeatSeen
					edgeConnection.heartbeatSeen = true
					edgeConnection.mu.Unlock()

					s.recordEdgeTemplateMatches(edgeID, m.Heartbeat.MatchedPromptTemplateIds)
					s.recordEdgeGuardrailExceptionHits(edgeID, edgeConnection.Namespace, m.Heartbeat.HitGuardrailExceptionIds, m.Heartbeat.GuardrailExceptionHitCounts)

					// Get loaded config info from heartbeat
					loadedChecksum := m.Heartbeat.LoadedConfigChecksum
					fipsStatus := edgeFIPSStatus(m.Heartbeat.GetHealth())
					loadedVersion := m.Heartbeat.LoadedConfigVersion

					// Update database with heartbeat and sync tracking
					var edgeInstance models.EdgeInstance
					var expectedChecksum string
					var isInSync bool
					var requestFullSync bool

					if err := edgeInstance.GetByEdgeID(s.db, edgeID); err == nil {
						// Edges that report no FIPS status keep the one
						// their registration recorded (unknown for old edges).
						if fipsStatus != nil && (edgeInstance.FIPS == nil || *edgeInstance.FIPS != *fipsStatus) {
							if err := edgeInstance.UpdateFIPS(s.db, fipsStatus); err != nil {
								logger.Log.Warn().Err(err).Str("edge_id", edgeID).Msg("Failed to record edge FIPS status")
							}
						}
						if reclaimed, err := models.TouchEdgeStream(s.db, edgeID, s.nodeID, edgeConnection.SessionID); err != nil {
							logger.Log.Warn().Err(err).Str("edge_id", edgeID).Msg("Failed to record edge heartbeat")
						} else if reclaimed {
							logger.Log.Info().Str("edge_id", edgeID).Msg("Edge stream ownership restored from its heartbeat")
						}
						// An edge waiting for a licensed slot: admit it as
						// soon as one is free, without a reconnect.
						if edgeInstance.LicenseState == models.EdgeLicenseStateUnlicensed {
							s.sweepNamespaces()
						}

						// Check sync status against namespace expected checksum
						// The checksum is updated via config change events, so we use the cached value
						var syncStatus models.NamespaceSyncStatus
						if err := syncStatus.GetByNamespace(s.db, edgeInstance.Namespace); err == nil {
							expectedChecksum = syncStatus.ExpectedChecksum
							isInSync = loadedChecksum != "" && loadedChecksum == expectedChecksum

							// Update edge sync status
							syncStatusValue := models.EdgeSyncStatusPending
							if isInSync {
								syncStatusValue = models.EdgeSyncStatusInSync
							} else if loadedChecksum == "" {
								syncStatusValue = models.EdgeSyncStatusUnknown
							}
							edgeInstance.UpdateSyncStatus(s.db, loadedChecksum, loadedVersion, syncStatusValue)

							// Log sync status change for audit if out of sync
							if !isInSync && loadedChecksum != "" {
								auditLog := &models.SyncAuditLog{
									EventType:     models.SyncEventEdgeOutOfSync,
									Namespace:     edgeInstance.Namespace,
									EdgeID:        &edgeID,
									Checksum:      loadedChecksum,
									ConfigVersion: loadedVersion,
									Details:       fmt.Sprintf("Edge out of sync. Expected: %s, Got: %s", expectedChecksum, loadedChecksum),
								}
								auditLog.Create(s.db)

								// NOTE: We intentionally do NOT set requestFullSync = true here.
								// Config pushes are manual-only per design requirement.
								// Users must explicitly push config changes via the UI or API.
							}
						}
					}

					// Send heartbeat response with sync info
					tokens := s.heartbeatTokenState(edgeConnection.Namespace)
					response := &pb.ControlMessage{
						Message: &pb.ControlMessage_HeartbeatResponse{
							HeartbeatResponse: &pb.HeartbeatResponse{
								Acknowledged:       true,
								Message:            "Heartbeat received by AI Studio",
								ExpectedChecksum:   expectedChecksum,
								IsInSync:           isInSync,
								RequestFullSync:    requestFullSync,
								TokenBindingHash:   tokens.hash,
								AgentStatusHash:    tokens.agentHash,
								UserLinksHash:      tokens.linkHash,
								AgentsHash:         tokens.agentCfgsHash,
								SpiffeBindingsHash: tokens.spiffeHash,
								UserGroupsHash:     tokens.groupsHash,
							},
						},
					}
					stream.Send(response)

					// The edge is ready for pushes now; deliver any waiting.
					if firstHeartbeat {
						if p := s.pushDelivery(); p != nil {
							p.StreamOpened(edgeID)
						}
					}
				}

			case *pb.EdgeMessage_ConfigRequest:
				// Handle configuration request
				if edgeConnection != nil && !s.namespaceLicensed(edgeConnection.Namespace) {
					logger.Log.Warn().Str("edge_id", edgeID).Str("namespace", edgeConnection.Namespace).Msg("Configuration request from an edge in an unlicensed namespace; not answered")
				} else if edgeConnection != nil {
					snapshot, own, err := s.snapshotForEdge(edgeID, edgeConnection.Namespace)
					if err != nil {
						logger.Log.Error().Err(err).Str("edge_id", edgeID).Msg("Failed to get configuration snapshot")
					} else {
						response := &pb.ControlMessage{
							Message: &pb.ControlMessage_Configuration{
								Configuration: snapshot,
							},
						}
						stream.Send(response)

						// Update edge sync status immediately since it's receiving the latest config
						if !own {
							s.markEdgeInSync(edgeID, snapshot)
						}
					}
				}

			case *pb.EdgeMessage_ReloadResponse:
				// Handle reload status response
				if m.ReloadResponse != nil {
					logger.Log.Info().
						Str("operation_id", m.ReloadResponse.OperationId).
						Str("edge_id", edgeID).
						Str("phase", m.ReloadResponse.Phase.String()).
						Bool("success", m.ReloadResponse.Success).
						Msg("Received reload status from edge")

					if edgeConnection == nil {
						logger.Log.Warn().Str("operation_id", m.ReloadResponse.OperationId).Msg("Reload status on a stream that has not registered; ignored")
					} else if p := s.pushDelivery(); p != nil {
						// The stream says which edge this is, not the message.
						resp := proto.Clone(m.ReloadResponse).(*pb.ConfigurationReloadResponse)
						resp.EdgeId = edgeID
						p.HandleReloadResponse(resp)
					}
				}

			case *pb.EdgeMessage_Event:
				// Handle event bridge message from edge
				if m.Event != nil && edgeConnection != nil && edgeConnection.streamAdapter != nil {
					logger.Log.Trace().
						Str("event_id", m.Event.Id).
						Str("topic", m.Event.Topic).
						Str("origin", m.Event.Origin).
						Str("edge_id", edgeID).
						Msg("Received event from edge")

					// A request to provision a user carries a bearer token:
					// it is handled here and never reaches the event bus
					// (its plugins, webhooks and the other replicas).
					switch m.Event.Topic {
					case tokenauth.UserProvisionTopic:
						s.handleTokenUserProvisionFrame(edgeID, edgeConnection.Namespace, m.Event.Payload)
					case eventbridge.IdentityDenialTopic:
						// For the audit trail only, as this connection's edge.
						s.handleIdentityDenialFrame(edgeConnection, m.Event.Payload)
					default:
						// Enqueue the event for the bridge to process
						edgeConnection.streamAdapter.EnqueueProtoEvent(m.Event)
					}
				}
			}
		}
	}()

	// Keep connection alive and handle outgoing messages
	var streamErr error
	select {
	case <-stream.Context().Done():
	case <-s.stopping:
		logger.Log.Debug().Str("edge_id", registeredID()).Msg("Control server stopping; ending edge stream")
	case <-recvPanicked:
		logger.Log.Error().Str("edge_id", registeredID()).Msg("Ending the edge's stream after a panic handling its messages; the edge reconnects")
		streamErr = errRecovered
	case streamErr = <-endStream:
	}

	// When the stream has ended, let the receive loop finish the message it
	// is handling first: a heartbeat (or the registration) handled after the
	// release below would claim the dead stream again and leave the edge
	// "connected" until the stale sweep. Recv fails as soon as the stream's
	// context is done, so this is quick; on shutdown the stream may still be
	// open, so it is not waited for.
	if stream.Context().Err() != nil {
		select {
		case <-recvDone:
		case <-time.After(5 * time.Second):
			logger.Log.Warn().Str("edge_id", registeredID()).Msg("Edge stream's receive loop did not finish; recording the stream's end anyway")
		}
	}

	// Cleanup when stream closes
	ended.Store(true)
	if c := registered.Load(); c != nil {
		s.endEdgeStream(c)
	}

	logger.Log.Debug().Str("edge_id", registeredID()).Msg("Edge stream closed")
	return streamErr
}

// endEdgeStream releases everything a registered stream holds. It runs twice
// for one connection, possibly at the same time, when the stream was ended while
// the receive loop handled a message (see ended in SubscribeToChanges).
func (s *ControlServer) endEdgeStream(conn *EdgeInstanceConnection) {
	edgeID := conn.EdgeID
	// Stop event bridge for this connection
	if conn.bridgeCancel != nil {
		conn.bridgeCancel()
	}
	if conn.eventBridge != nil {
		conn.eventBridge.Stop()
	}
	if conn.streamAdapter != nil {
		conn.streamAdapter.Close()
	}

	s.edgeMutex.Lock()
	if existingEdge, exists := s.edgeConnections[edgeID]; exists && existingEdge == conn {
		existingEdge.Status = "disconnected"
		existingEdge.Stream = nil
	}
	s.edgeMutex.Unlock()

	// Mark the edge disconnected only if this is still its current
	// stream: it may already have reconnected, here or to another replica.
	if changed, err := models.ReleaseEdgeStream(s.db, edgeID, conn.SessionID); err != nil {
		logger.Log.Warn().Err(err).Str("edge_id", edgeID).Msg("Failed to record the end of the edge's stream")
	} else if !changed {
		logger.Log.Debug().Str("edge_id", edgeID).Msg("Edge already on a newer stream, or released before; its state is left as is")
	}

	// Pushes sent on this stream and not yet answered are retried on
	// the edge's next stream, on whichever replica it reaches.
	conn.reportClosed.Do(func() {
		if p := s.pushDelivery(); p != nil {
			p.StreamClosed(edgeID, conn.SessionID)
		}
	})

	logger.Log.Debug().Str("edge_id", edgeID).Msg("Event bridge stopped for edge connection")
}

// SendHeartbeat handles unary heartbeat requests, a deprecated RPC: edges
// heartbeat on their stream (SubscribeToChanges), which also tracks stream
// ownership. The unary call is answered from the
// database, so it works on any replica, not only the one holding the edge's
// stream; it records the heartbeat and leaves ownership alone.
func (s *ControlServer) SendHeartbeat(ctx context.Context, req *pb.HeartbeatRequest) (*pb.HeartbeatResponse, error) {
	var edgeInstance models.EdgeInstance
	if err := edgeInstance.GetByEdgeID(s.db.WithContext(ctx), req.EdgeId); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, status.Error(codes.NotFound, "edge instance not found")
		}
		return nil, status.Error(codes.Unavailable, "failed to look up edge instance")
	}
	if ns := edgeNamespace(ctx); models.CanonicalNamespace(edgeInstance.Namespace) != ns {
		return nil, status.Error(codes.PermissionDenied, edgeElsewhereMessage(req.EdgeId, edgeInstance.Namespace, ns))
	}
	if err := edgeInstance.UpdateHeartbeat(s.db.WithContext(ctx)); err != nil {
		return nil, status.Error(codes.Unavailable, "failed to record heartbeat")
	}
	s.recordEdgeTemplateMatches(req.EdgeId, req.MatchedPromptTemplateIds)
	s.recordEdgeGuardrailExceptionHits(req.EdgeId, edgeInstance.Namespace, req.HitGuardrailExceptionIds, req.GuardrailExceptionHitCounts)

	// This replica holds the edge's stream: keep its view current too.
	s.edgeMutex.RLock()
	edge, exists := s.edgeConnections[req.EdgeId]
	s.edgeMutex.RUnlock()
	if exists {
		edge.mu.Lock()
		edge.LastHeartbeat = time.Now()
		edge.mu.Unlock()
	}

	return &pb.HeartbeatResponse{
		Acknowledged: true,
		Message:      "Heartbeat acknowledged by AI Studio",
	}, nil
}

// GetEventBus returns the control server's event bus for subscribing to events.
// This allows other AI Studio components to subscribe to events from edges.
func (s *ControlServer) GetEventBus() eventbridge.Bus {
	return s.eventBus
}

// UnregisterEdge handles edge instance unregistration
func (s *ControlServer) UnregisterEdge(ctx context.Context, req *pb.EdgeUnregistrationRequest) (*emptypb.Empty, error) {
	logger.Log.Info().Str("edge_id", req.EdgeId).Str("reason", req.Reason).Msg("Edge unregistration request")

	// Only an edge of the credential's namespace can be unregistered.
	if _, err := s.edgeInNamespace(ctx, edgeNamespace(ctx), req.EdgeId); err != nil {
		return nil, err
	}

	s.edgeMutex.Lock()
	delete(s.edgeConnections, req.EdgeId)
	s.edgeMutex.Unlock()

	// Update database
	var edgeInstance models.EdgeInstance
	if err := edgeInstance.GetByEdgeID(s.db, req.EdgeId); err == nil {
		edgeInstance.UpdateStatus(s.db, "unregistered")
	}

	return &emptypb.Empty{}, nil
}

// ValidateToken validates an API token on-demand with namespace filtering
func (s *ControlServer) ValidateToken(ctx context.Context, req *pb.TokenValidationRequest) (*pb.TokenValidationResponse, error) {
	tokenPrefix := req.Token
	if len(req.Token) > 8 {
		tokenPrefix = req.Token[:8]
	}

	logger.Log.Debug().
		Str("token_prefix", tokenPrefix).
		Str("edge_id", req.EdgeId).
		Str("edge_namespace", req.EdgeNamespace).
		Msg("AI Studio control server: on-demand token validation request")

	// Edges in an unlicensed namespace validate no tokens. The namespace is
	// the credential's, as for the edge's configuration.
	edgeNamespace, err := s.callerNamespace(ctx, req.EdgeNamespace, req.EdgeId)
	if err != nil {
		return nil, err
	}
	if !s.namespaceLicensed(edgeNamespace) {
		return &pb.TokenValidationResponse{Valid: false, ErrorMessage: unlicensedNamespaceMessage(edgeNamespace)}, nil
	}

	// Query credential (secret) - tokens are global in AI Studio
	// Found by the secret's lookup hash: the secret is encrypted at rest,
	// and it is not read here (nothing is decrypted to validate a key).
	var credential models.Credential
	err = s.db.Omit("secret").Where("secret_hash = ? AND active = ?", secrets.LookupHash(req.Token), true).
		First(&credential).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			// A key switched off because its agent App is suspended or
			// revoked: the agent is told so (contract section 5).
			suspended, aerr := s.suspendedAgentKey(secrets.LookupHash(req.Token), edgeNamespace)
			if aerr != nil {
				logger.Log.Error().Err(aerr).Str("token_prefix", tokenPrefix).Msg("AI Studio control server: agent key lookup database error during token validation")
				return nil, status.Error(codes.Internal, "token validation failed")
			}
			if suspended != 0 {
				logger.Log.Debug().Str("token_prefix", tokenPrefix).Msg("AI Studio control server: key of a suspended or revoked agent App")
				// The App only tells the edge whose refusal it is (its log
				// and agent trace): Valid is false.
				return &pb.TokenValidationResponse{Valid: false, ErrorMessage: AgentSuspendedMessage, AppId: uint32(suspended)}, nil
			}
			logger.Log.Info().
				Str("token_prefix", tokenPrefix).
				Str("edge_namespace", req.EdgeNamespace).
				Msg("AI Studio control server: credential not found")

			return &pb.TokenValidationResponse{
				Valid:        false,
				ErrorMessage: services.CredentialInvalidMessage,
			}, nil
		}

		logger.Log.Error().Err(err).Str("token_prefix", tokenPrefix).Msg("AI Studio control server: credential validation database error")
		return nil, status.Error(codes.Internal, "token validation failed")
	}

	// A personal key has no App of its own: edges resolve it only from the
	// credential sync (DESIGN section 9). Said in so many words, so the edge
	// refuses it as such rather than as a bad key.
	if credential.Kind == models.CredentialKindPersonal {
		logger.Log.Debug().Str("token_prefix", tokenPrefix).Uint("credential_id", credential.ID).Msg("AI Studio control server: personal key validated on demand; refused")
		return &pb.TokenValidationResponse{Valid: false, ErrorMessage: projects.PersonalKeyOnDemandMessage}, nil
	}

	// Get the associated app with LLM/Tool/Datasource relationships (preload for pull-on-miss sync)
	var app models.App
	if err := s.db.Where("credential_id = ?", credential.ID).
		Preload("LLMs").Preload("Tools").Preload("Datasources").Preload("ModelRouters").Preload("SemanticRouters").First(&app).Error; err != nil {
		// Only a missing or inactive App is a rejection. Any other error is
		// the hub's own fault and goes back as one: the edge then treats the
		// hub as unavailable (keeping its cache, and its stale grace if
		// configured) instead of refusing a valid credential with 401.
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			logger.Log.Error().Err(err).Str("token_prefix", tokenPrefix).Uint("credential_id", credential.ID).Msg("AI Studio control server: app lookup database error during token validation")
			return nil, status.Error(codes.Internal, "token validation failed")
		}
		logger.Log.Debug().Str("token_prefix", tokenPrefix).Uint("credential_id", credential.ID).Msg("AI Studio control server: app not found or inactive")
		return &pb.TokenValidationResponse{
			Valid:        false,
			ErrorMessage: "Associated app not found or inactive",
		}, nil
	}
	// An App of another namespace is not served here: answered exactly as an
	// unknown key, so an edge cannot use the hub to test other namespaces'
	// keys or learn their Apps (E-H4).
	if !s.shouldIncludeAppInResponse(app.Namespace, edgeNamespace) {
		logger.Log.Info().Str("token_prefix", tokenPrefix).Str("edge_namespace", edgeNamespace).
			Msg("AI Studio control server: credential belongs to an App of another namespace")
		return &pb.TokenValidationResponse{
			Valid:        false,
			ErrorMessage: services.CredentialInvalidMessage,
		}, nil
	}
	if !app.AgentUsable() {
		// A suspended or revoked agent App whose key is still on (switched
		// on by hand): refused as the agent, before "app is inactive".
		logger.Log.Debug().Str("token_prefix", tokenPrefix).Uint("app_id", app.ID).Msg("AI Studio control server: key of a suspended or revoked agent App")
		return &pb.TokenValidationResponse{Valid: false, ErrorMessage: AgentSuspendedMessage, AppId: uint32(app.ID)}, nil
	}
	if !app.IsActive {
		// Said in so many words: the edge answers 403 "app is inactive" for
		// this, as the embedded gateway does, rather than 401 for a bad key.
		logger.Log.Debug().Str("token_prefix", tokenPrefix).Uint("app_id", app.ID).Msg("AI Studio control server: app is inactive")
		return &pb.TokenValidationResponse{
			Valid:        false,
			ErrorMessage: services.AppInactiveMessage,
		}, nil
	}

	logger.Log.Debug().
		Str("token_prefix", tokenPrefix).
		Uint("app_id", app.ID).
		Str("app_name", app.Name).
		Msg("AI Studio control server: token validation successful")

	if err := models.ReadAppBudgetModes(s.db, &app); err != nil {
		logger.Log.Error().Err(err).Uint("app_id", app.ID).Msg("AI Studio control server: reading the mode of the App's budget failed during token validation")
		return nil, status.Error(codes.Internal, "token validation failed")
	}
	response := &pb.TokenValidationResponse{
		Valid:     true,
		AppId:     uint32(app.ID),
		AppName:   app.Name,
		UserId:    uint32(app.OwnerUserID()), // Owner user ID: none for an App its project owns
		Scopes:    []string{},         // AI Studio doesn't use scopes like microgateway
		ExpiresAt: nil,                // AI Studio credentials don't expire
	}

	// The App for pull-on-miss sync (its namespace was checked above).
	{
		if response.App, err = s.convertAppToProto(&app); err != nil {
			logger.Log.Error().Err(err).Uint("app_id", app.ID).Msg("AI Studio control server: converting the App failed during token validation")
			return nil, status.Error(codes.Internal, "token validation failed")
		}

		logger.Log.Debug().
			Uint("app_id", app.ID).
			Str("app_namespace", app.Namespace).
			Str("edge_namespace", edgeNamespace).
			Int("llm_count", len(app.LLMs)).
			Msg("Including App in token validation response for pull-on-miss sync")
	}

	return response, nil
}

// SendAnalyticsPulse handles analytics pulse data from edge instances
func (s *ControlServer) SendAnalyticsPulse(ctx context.Context, req *pb.AnalyticsPulse) (*pb.AnalyticsPulseResponse, error) {
	// Performance monitoring: track total processing time
	startTime := time.Now()

	logger.Log.Debug().
		Str("edge_id", req.EdgeId).
		Str("edge_namespace", req.EdgeNamespace).
		Uint64("sequence_number", req.SequenceNumber).
		Uint32("total_records", req.TotalRecords).
		Int("analytics_events", len(req.AnalyticsEvents)).
		Int("budget_events", len(req.BudgetEvents)).
		Int("proxy_summaries", len(req.ProxySummaries)).
		Int("compliance_events", len(req.ComplianceEvents)).
		Int("tool_calls", len(req.ToolCalls)).
		Msg("AI Studio control server: received analytics pulse from edge")

	// Only for an edge of the credential's namespace, and only records for
	// that namespace's Apps, LLMs and tools.
	namespace, err := s.callerNamespace(ctx, req.EdgeNamespace, req.EdgeId)
	if err != nil {
		return nil, err
	}
	if err := s.scopePulseRecords(ctx, namespace, req); err != nil {
		return nil, err
	}

	// Agent tracing capture events first: a capture-only pulse that cannot
	// be staged fails here, before anything else is recorded.
	processedRecords, err := s.ingestCaptureEvents(ctx, req)
	if err != nil {
		return nil, err
	}

	// The pulse's records are built first and stored together below
	// (storePulseRecords): a batch that carries an identity is stored in
	// one transaction and at most once.
	var records pulseRecords

	// Process analytics events using AI Studio's native analytics system with batch processing
	if len(req.AnalyticsEvents) > 0 {
		proxyLogs := make([]*models.ProxyLog, len(req.AnalyticsEvents))
		chatRecords := make([]*models.LLMChatRecord, len(req.AnalyticsEvents))

		for i, event := range req.AnalyticsEvents {
			// Use model name and vendor from pulse event (extracted from actual request)
			modelName := event.ModelName
			vendor := event.Vendor
			if modelName == "" {
				modelName = "unknown-model"
			}
			if vendor == "" {
				vendor = s.extractVendorFromEvent(event)
			}

			// Create ProxyLog for request/response tracking.
			// LLMID must be propagated from the pulse event so that the LLM
			// detail view can isolate logs by specific LLM entry — without
			// it, edge-sourced logs land with llm_id = 0 and are invisible
			// to GetProxyLogsForLLM, which filters on llm_id directly.
			proxyLogs[i] = &models.ProxyLog{
				AppID:        uint(event.AppId),
				UserID:       uint(event.UserId), // User ID synced from edge (via config sync)
				LLMID:        uint(event.LlmId),
				Vendor:       vendor,
				ModelName:    modelName,
				RequestBody:  event.RequestBody,  // Now included from pulse if configured
				ResponseBody: event.ResponseBody, // Now included from pulse if configured
				ResponseCode: int(event.StatusCode),
				TimeStamp:    event.Timestamp.AsTime(),
			}
			// Failover marker: which primary this rung was failing over from.
			// The attempt index is copied on its own so a rung reported
			// without a from-id is still not counted as a primary request.
			if event.FailoverFromLlmId != 0 {
				from := uint(event.FailoverFromLlmId)
				proxyLogs[i].FailoverFromLLMID = &from
			}
			if event.FailoverAttempt != 0 {
				proxyLogs[i].FailoverAttempt = int(event.FailoverAttempt)
			}
			// Routing decision, when the request was addressed to a router.
			proxyLogs[i].RouterKind = event.RouterKind
			proxyLogs[i].RouterSlug = event.RouterSlug
			proxyLogs[i].RouterPool = event.RouterPool
			proxyLogs[i].Route = event.Route
			proxyLogs[i].RouteReason = event.RouteReason
			proxyLogs[i].RouteSourceModel = event.RouteSourceModel
			proxyLogs[i].RouteTargetModel = event.RouteTargetModel
			proxyLogs[i].RouteSelection = event.RouteSelection
			proxyLogs[i].RouteScore = event.RouteScore
			proxyLogs[i].ShadowRoute = event.ShadowRoute
			// Who the call was for and the agent that made it, and the rest
			// of its identity (contract section 9), bounded (edge values are
			// untrusted).
			proxyLogs[i].OnBehalfOf = models.BoundTraceIdentity(event.OnBehalfOf)
			proxyLogs[i].ActingAgent = models.BoundTraceIdentity(event.ActingAgent)
			proxyLogs[i].Identity = authidentitypb.FromProto(event.Identity)
			proxyLogs[i].AnalyticsIdentity = models.NewAnalyticsIdentity(proxyLogs[i].Identity)
			// The agent tracing link, kept only when well-formed (edge
			// values are untrusted).
			proxyLogs[i].TraceSpanID = edgeTraceSpanID(event.TraceSpanId)

			// Create LLMChatRecord for analytics (tokens, cost, usage tracking)
			chatRecords[i] = &models.LLMChatRecord{
				LLMID:                  uint(event.LlmId),
				AppID:                  uint(event.AppId),
				Name:                   modelName, // Use actual model name from request
				Vendor:                 vendor,
				TotalTokens:            int(event.TotalTokens),
				PromptTokens:           int(event.RequestTokens),
				ResponseTokens:         int(event.ResponseTokens),
				CacheWritePromptTokens: int(event.CacheWritePromptTokens),
				CacheReadPromptTokens:  int(event.CacheReadPromptTokens),
				Cost:                   event.Cost, // Already in AI Studio format (dollars * 10000)
				Currency:               edgeCurrency(event.Currency),
				TotalTimeMS:            int(event.LatencyMs),
				TimeStamp:              event.Timestamp.AsTime(),
				InteractionType:        edgeInteractionType(event.InteractionType),
				UserID:                 uint(event.UserId),      // User ID synced from edge (via config sync)
				ChatID:                 "",                      // Not applicable for proxy
				Choices:                1,                       // Default
				ToolCalls:              int(event.ToolCalls),
				OnBehalfOf:             proxyLogs[i].OnBehalfOf,
				ActingAgent:            proxyLogs[i].ActingAgent,
				AnalyticsIdentity:      proxyLogs[i].AnalyticsIdentity,
			}
			// The requested model and price multiplier let a price
			// recalculation reach and reprice the row (kq3b.1/.7); edge
			// values are untrusted, so both are bounded.
			chatRecords[i].RequestedModel = edgeRequestedModel(event.RequestedModel)
			chatRecords[i].PriceMultiplier = edgePriceMultiplier(event.PriceMultiplier)
			// The 1 hour cache writes are a part of the cache writes; an edge
			// value is untrusted, so it is kept within them.
			chatRecords[i].CacheWrite1hPromptTokens = int(min(event.CacheWrite_1HPromptTokens, event.CacheWritePromptTokens))
			// Model class. A decision call's choices are its answered
			// questions, so the edge's count is kept instead of the default.
			kind := models.RequestKind(event.RequestKind)
			proxyLogs[i].RequestKind = kind
			chatRecords[i].RequestKind = kind
			// Vendor service tier (batch, priority...): the cost already has
			// the tier's multiplier; the tier lets analytics break it down.
			proxyLogs[i].ServiceTier = event.ServiceTier
			chatRecords[i].ServiceTier = event.ServiceTier
			// The gateway's request id (and the caller's), for matching a
			// compliance event's request_id to its log row. Edge values are
			// untrusted: the gateway id is kept only in the shape
			// requestid mints (the column is 64 wide), else the edge's own
			// request id as before #821 (older edges), bounded.
			if requestid.Valid(event.GatewayRequestId) {
				proxyLogs[i].RequestID = event.GatewayRequestId
			} else {
				proxyLogs[i].RequestID = edgeRequestID(event.RequestId)
			}
			proxyLogs[i].ClientRequestID = requestid.SanitizeClient(event.ClientRequestId)
			// Policy block, as the edge classified it. An older edge sends
			// none: the row stays NULL and the compliance counts fall back
			// to its body and block events. The type is an edge value, so
			// only a known one is kept.
			if event.Blocked != nil {
				blocked := event.GetBlocked()
				proxyLogs[i].Blocked = &blocked
				if blocked && models.KnownViolationType(event.BlockType) {
					proxyLogs[i].BlockType = event.BlockType
				}
			}
			// Performance timings and attempt markers (TAS-135); NULL from
			// older edges.
			applyEdgePerformance(event, proxyLogs[i], chatRecords[i])
			chatRecords[i].AgentCall = edgeAgentCall(event, proxyLogs[i].Identity)
			// The repository the client named, cleaned here too.
			chatRecords[i].VCS, _ = vcsref.Clean(event.VcsType, event.VcsRepository, event.VcsRevision)
			// The spend record links to its proxy log by the same id, and
			// says it came from an edge.
			chatRecords[i].RequestID = proxyLogs[i].RequestID
			chatRecords[i].Source = models.RecordSourceEdge
			if kind == models.DecisionRequest {
				chatRecords[i].Choices = int(event.Choices)
				chatRecords[i].DecisionQuestions = int(event.DecisionQuestions)
				chatRecords[i].DecisionRefusals = int(event.DecisionRefusals)
			}

			logger.Log.Debug().
				Str("edge_id", req.EdgeId).
				Str("request_id", event.RequestId).
				Str("model", modelName).
				Int("total_tokens", int(event.TotalTokens)).
				Float64("cost", event.Cost).
				Bool("has_request_body", len(event.RequestBody) > 0).
				Bool("has_response_body", len(event.ResponseBody) > 0).
				Msg("Analytics event processed for batch")
		}

		// A request with no usage (a policy block, an error) is a request
		// log row only: no chat record, so it adds no interaction or spend.
		withUsage := chatRecords[:0]
		for i, event := range req.AnalyticsEvents {
			if !event.NoUsage {
				withUsage = append(withUsage, chatRecords[i])
			}
		}

		records.proxyLogs = proxyLogs
		records.chatRecords = withUsage
		processedRecords += uint64(len(req.AnalyticsEvents))

		logger.Log.Debug().
			Str("edge_id", req.EdgeId).
			Int("analytics_events", len(req.AnalyticsEvents)).
			Msg("Analytics events processed via batch operations")
	}

	// Process compliance events from edge filter scripts
	if len(req.ComplianceEvents) > 0 {
		complianceEvents := make([]*models.ComplianceEvent, len(req.ComplianceEvents))
		for i, ce := range req.ComplianceEvents {
			complianceEvents[i] = &models.ComplianceEvent{
				AppID:       uint(ce.AppId),
				UserID:      uint(ce.UserId),
				LLMID:       uint(ce.LlmId),
				FilterName:  ce.FilterName,
				FilterScope: ce.FilterScope,
				EventType:   ce.EventType,
				Severity:    ce.Severity,
				Description: ce.Description,
				Metadata:    ce.Metadata,
				Vendor:      ce.Vendor,
				ModelName:   ce.ModelName,
				TimeStamp:   ce.Timestamp.AsTime(),
			}
		}
		records.complianceEvents = complianceEvents
		processedRecords += uint64(len(req.ComplianceEvents))

		logger.Log.Debug().
			Str("edge_id", req.EdgeId).
			Int("compliance_events", len(req.ComplianceEvents)).
			Msg("Compliance events processed from edge pulse")
	}

	// Process per-operation tool calls served by the edge. Without these the
	// tool analytics endpoints only ever counted calls served by the control
	// plane's embedded gateway, so the figures under-reported by whatever
	// share of traffic a distributed deployment routes through its edges.
	for _, tc := range req.ToolCalls {
		timestamp := time.Now()
		if tc.Timestamp != nil {
			timestamp = tc.Timestamp.AsTime()
		}
		records.toolCalls = append(records.toolCalls, &models.ToolCallRecord{
			ToolID:    uint(tc.ToolId),
			Name:      tc.OperationId,
			ExecTime:  int(tc.ExecTimeMs),
			TimeStamp: timestamp,
		})
		processedRecords++
	}
	if len(req.ToolCalls) > 0 {
		logger.Log.Debug().
			Str("edge_id", req.EdgeId).
			Int("tool_calls", len(req.ToolCalls)).
			Msg("Tool calls processed from edge pulse")
	}

	// Process budget events (for now just log - AI Studio budget integration would need budget service)
	for _, budget := range req.BudgetEvents {
		logger.Log.Debug().
			Str("edge_id", req.EdgeId).
			Uint32("app_id", budget.AppId).
			Uint32("llm_id", budget.LlmId).
			Int64("tokens_used", budget.TokensUsed).
			Float64("cost", budget.Cost).
			Msg("Budget usage data from edge - processed")
		processedRecords++
	}

	// Process proxy summaries (for now just log - could be stored in separate summary table)
	for _, proxy := range req.ProxySummaries {
		logger.Log.Debug().
			Str("edge_id", req.EdgeId).
			Uint32("app_id", proxy.AppId).
			Str("vendor", proxy.Vendor).
			Uint32("request_count", proxy.RequestCount).
			Float64("total_cost", proxy.TotalCost).
			Msg("Proxy summary from edge - processed")
		processedRecords++
	}

	if records.ledgerCalls, err = s.ledgerCallsOf(ctx, namespace, req); err != nil {
		return nil, err
	}
	processedRecords += uint64(len(records.ledgerCalls))

	// Store what was built above. A batch this hub (any replica) has stored
	// before is acknowledged without being stored again: the edge sent it
	// again because it never got the first acknowledgement.
	message := "Analytics pulse processed successfully"
	repeated, err := s.storePulseRecords(ctx, req, &records)
	if err != nil {
		return nil, err
	}
	if repeated {
		message = "Analytics pulse already processed"
	}

	// Performance monitoring: calculate total processing time
	totalProcessingTime := time.Since(startTime)

	logger.Log.Debug().
		Str("edge_id", req.EdgeId).
		Uint64("sequence_number", req.SequenceNumber).
		Bool("repeated", repeated).
		Uint64("processed_records", processedRecords).
		Int64("total_processing_time_ms", totalProcessingTime.Milliseconds()).
		Float64("records_per_second", float64(processedRecords)/totalProcessingTime.Seconds()).
		Msg("Analytics pulse processed via AI Studio native analytics system with batch processing")

	return &pb.AnalyticsPulseResponse{
		Success:          true,
		Message:          message,
		ProcessedRecords: processedRecords,
		SequenceNumber:   req.SequenceNumber,
		ProcessedAt:      timestamppb.Now(),
		// UpdatedConfig: nil, // No config updates for now
	}, nil
}

// SendPluginControlBatch handles plugin control payloads from edge instances
// This enables plugins running on edge (microgateway) to send data back to AI Studio control plane
func (s *ControlServer) SendPluginControlBatch(ctx context.Context, req *pb.PluginControlBatch) (*pb.PluginControlBatchResponse, error) {
	startTime := time.Now()

	logger.Log.Debug().
		Str("edge_id", req.EdgeId).
		Str("edge_namespace", req.EdgeNamespace).
		Uint64("sequence_number", req.SequenceNumber).
		Uint32("total_payloads", req.TotalPayloads).
		Int("payloads_count", len(req.Payloads)).
		Msg("AI Studio control server: received plugin control batch from edge")

	namespace, err := s.callerNamespace(ctx, req.EdgeNamespace, req.EdgeId)
	if err != nil {
		return nil, err
	}
	// A payload for a plugin of another namespace is refused for good
	// (Retry false); the rest of the batch is delivered.
	outside, err := s.pluginsOutside(ctx, namespace, req.Payloads)
	if err != nil {
		return nil, err
	}

	var processedCount, forwardedCount uint64
	var errors []*pb.PluginPayloadError
	deliver := make([]*pb.PluginControlPayload, 0, len(req.Payloads))
	deliverIndex := make([]int, 0, len(req.Payloads))
	for i, payload := range req.Payloads {
		if outside[payload.PluginId] {
			logger.Log.Warn().Str("edge_id", req.EdgeId).Str("namespace", namespace).Uint32("plugin_id", payload.PluginId).
				Msg("Edge payload refused: the plugin does not run in the edge's namespace")
			errors = append(errors, &pb.PluginPayloadError{
				PluginId:      payload.PluginId,
				CorrelationId: payload.CorrelationId,
				ErrorMessage:  fmt.Sprintf("plugin %d does not run in namespace %q", payload.PluginId, namespace),
				PayloadIndex:  uint32(i),
			})
			continue
		}
		deliver = append(deliver, payload)
		deliverIndex = append(deliverIndex, i)
	}

	// A replica without plugins forwards the batch in one write.
	if s.pluginManager == nil && s.edgePayloads != nil {
		if len(deliver) == 0 {
			// Nothing left to forward.
			logger.Log.Debug().Str("edge_id", req.EdgeId).Msg("No edge payloads left to forward")
		} else if err := s.edgePayloads.ForwardEdgePayloads(ctx, deliver); err != nil {
			logger.Log.Warn().Err(err).Str("edge_id", req.EdgeId).Int("payloads", len(deliver)).
				Msg("Failed to queue edge payloads for the plugin host")
			for j, payload := range deliver {
				errors = append(errors, &pb.PluginPayloadError{
					PluginId:      payload.PluginId,
					CorrelationId: payload.CorrelationId,
					ErrorMessage:  fmt.Sprintf("could not queue the payload for the plugin host: %v", err),
					Retry:         true,
					PayloadIndex:  uint32(deliverIndex[j]),
				})
			}
		} else {
			processedCount = uint64(len(deliver))
			forwardedCount = processedCount
		}
	} else {
		// Process each payload - route to corresponding plugin
		for j, payload := range deliver {
			err := s.routeEdgePayloadToPlugin(ctx, payload)
			if err != nil {
				logger.Log.Warn().
					Err(err).
					Uint32("plugin_id", payload.PluginId).
					Str("correlation_id", payload.CorrelationId).
					Msg("Failed to route edge payload to plugin")

				// A failure that may pass (rlk) keeps the payload queued on
				// the edge; the plugin's own refusal is final.
				errors = append(errors, &pb.PluginPayloadError{
					PluginId:      payload.PluginId,
					CorrelationId: payload.CorrelationId,
					ErrorMessage:  err.Error(),
					Retry:         edgePayloadRetryable(err),
					PayloadIndex:  uint32(deliverIndex[j]),
				})
			} else {
				processedCount++
			}
		}
	}

	totalProcessingTime := time.Since(startTime)

	logger.Log.Debug().
		Str("edge_id", req.EdgeId).
		Uint64("sequence_number", req.SequenceNumber).
		Uint64("processed_count", processedCount).
		Int("error_count", len(errors)).
		Int64("processing_time_ms", totalProcessingTime.Milliseconds()).
		Msg("Plugin control batch processed")

	message := fmt.Sprintf("Processed %d/%d payloads", processedCount, len(req.Payloads))
	if forwardedCount > 0 {
		message += fmt.Sprintf(" (%d queued for the plugin host)", forwardedCount)
	}
	return &pb.PluginControlBatchResponse{
		Success:        len(errors) == 0,
		Message:        message,
		ProcessedCount: processedCount,
		SequenceNumber: req.SequenceNumber,
		ProcessedAt:    timestamppb.Now(),
		Errors:         errors,
	}, nil
}

// edgePayloadRetryable reports whether a payload's failure may pass, so its
// edge sends it again (services.ErrEdgePayloadRetry).
func edgePayloadRetryable(err error) bool {
	return errors.Is(err, services.ErrEdgePayloadRetry)
}

// routeEdgePayloadToPlugin routes an edge payload to the corresponding AI
// Studio plugin (a replica without plugins forwards whole batches instead,
// in SendPluginControlBatch).
func (s *ControlServer) routeEdgePayloadToPlugin(ctx context.Context, payload *pb.PluginControlPayload) error {
	if s.pluginManager != nil {
		// Route to plugin manager which will handle AcceptEdgePayload call
		return s.pluginManager.RouteEdgePayload(ctx, payload)
	}
	return fmt.Errorf("plugin manager not available")
}

// SetEdgePayloadForwarder has a replica without plugins (no SetPluginManager)
// forward edges' plugin payloads to one that has them. Set it before Serve.
func (s *ControlServer) SetEdgePayloadForwarder(f EdgePayloadForwarder) {
	s.edgePayloads = f
}

// SetPluginManager sets the plugin manager reference for routing edge payloads
func (s *ControlServer) SetPluginManager(manager interface{}) {
	if pm, ok := manager.(EdgePayloadRouter); ok {
		s.pluginManager = pm
		logger.Log.Debug().Msg("Plugin manager set for edge payload routing")
	} else {
		logger.Log.Warn().Msg("Plugin manager does not implement EdgePayloadRouter interface")
	}
}

// extractVendorFromEvent extracts vendor from analytics event
func (s *ControlServer) extractVendorFromEvent(event *pb.AnalyticsEvent) string {
	// Fallback: lookup LLM vendor from database
	if event.LlmId > 0 {
		var llm models.LLM
		if err := s.db.First(&llm, event.LlmId).Error; err == nil {
			return string(llm.Vendor)
		}
	}

	// Extract vendor from endpoint as fallback
	if event.Endpoint != "" {
		if strings.Contains(event.Endpoint, "openai") || strings.Contains(event.Endpoint, "/v1/chat") {
			return "openai"
		}
		if strings.Contains(event.Endpoint, "anthropic") {
			return "anthropic"
		}
		// Vertex's service hosts: {region}-aiplatform.googleapis.com,
		// aiplatform.{us|eu}.rep.googleapis.com and aiplatform.googleapis.com.
		if strings.Contains(event.Endpoint, "vertex") || strings.Contains(event.Endpoint, "aiplatform.") {
			return "vertex"
		}
	}

	return "unknown"
}

// extractModelNameFromEvent extracts model name from analytics event
func (s *ControlServer) extractModelNameFromEvent(event *pb.AnalyticsEvent) string {
	// Primary source: lookup LLM default model from database
	if event.LlmId > 0 {
		var llm models.LLM
		if err := s.db.First(&llm, event.LlmId).Error; err == nil {
			if llm.DefaultModel != "" {
				return llm.DefaultModel
			}
			// Fallback to LLM name if no default model
			return llm.Name
		}
	}

	// Extract model from endpoint as fallback
	if event.Endpoint != "" {
		if strings.Contains(event.Endpoint, "gpt-4") {
			return "gpt-4"
		}
		if strings.Contains(event.Endpoint, "gpt-3.5") {
			return "gpt-3.5-turbo"
		}
		if strings.Contains(event.Endpoint, "claude") {
			return "claude-3-sonnet"
		}
	}

	return "unknown-model"
}

// Authentication interceptor for unary RPCs: the handler's context
// carries the edge's identity (edgeNamespace).
func (s *ControlServer) authInterceptor(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (interface{}, error) {
	ctx, err := s.authenticate(ctx)
	if err != nil {
		return nil, err
	}
	return handler(ctx, req)
}

// Authentication interceptor for streaming RPCs: the stream's context
// carries the edge's identity.
func (s *ControlServer) streamAuthInterceptor(srv interface{}, stream grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	ctx, err := s.authenticate(stream.Context())
	if err != nil {
		return err
	}
	return handler(srv, &identityStream{ServerStream: stream, ctx: ctx})
}

// snapshotApps narrows q to the Apps a snapshot for namespace carries: the
// active ones that are global or, for a named namespace, in it.
func snapshotApps(q *gorm.DB, namespace string) *gorm.DB {
	q = q.Where("is_active = ?", true)
	if namespace == "" {
		// Global namespace - only global apps
		return q.Where("namespace = ''")
	}
	// Specific namespace - global + matching namespace
	return q.Where("(namespace = '' OR namespace = ?)", namespace)
}

// snapshotAppIDs is the subquery of the IDs of snapshotApps.
func snapshotAppIDs(db *gorm.DB, namespace string) *gorm.DB {
	return snapshotApps(db.Model(&models.App{}).Select("id"), namespace)
}

// getConfigurationSnapshot generates a complete configuration snapshot for an edge namespace
func (s *ControlServer) getConfigurationSnapshot(namespace string) (*pb.ConfigurationSnapshot, error) {
	snapshot, err := s.checksummedSnapshot(namespace)
	if err != nil {
		return nil, err
	}
	s.addKnownFingerprints(models.CanonicalNamespace(namespace), snapshot.ContextLedger)
	return snapshot, nil
}

// checksummedSnapshot is getConfigurationSnapshot without the context ledger's
// known fingerprints, which the checksum leaves out: enough for a caller that
// sends it to no edge.
func (s *ControlServer) checksummedSnapshot(namespace string) (*pb.ConfigurationSnapshot, error) {
	return s.buildSnapshot(namespace, false)
}

// buildSnapshot is checksummedSnapshot or, with forOlderEdge, the snapshot for
// one edge that cannot run log-only filters: without them, and without making
// its checksum the one the namespace's edges are held to.
func (s *ControlServer) buildSnapshot(namespace string, forOlderEdge bool) (*pb.ConfigurationSnapshot, error) {
	// "", "global" and "default" are one namespace: same object set (global
	// objects plus those filed under "default"), same checksum, same sync row.
	namespace = models.CanonicalNamespace(namespace)

	// Taken before any row is read: an edge keeps Apps created after it,
	// which it learnt of from token validation (see EdgeSyncService).
	takenAt := time.Now()
	readAt := s.readClock() // before the reads on purpose: cachedTokenBindings.readAt
	llmPluginOrder, endpointAuthPlugins, err := s.snapshotPluginAttachments()
	if err != nil {
		return nil, fmt.Errorf("failed to read plugin attachments: %w", err)
	}
	snapshot := &pb.ConfigurationSnapshot{
		Version:      fmt.Sprintf("%d", takenAt.Unix()),
		SnapshotTime: timestamppb.New(takenAt),
		ReadAt:       readAtProto(readAt),
		Llms:         []*pb.LLMConfig{},
		Apps:         []*pb.AppConfig{},
		ModelPrices:  []*pb.ModelPriceConfig{},
		Filters:      []*pb.FilterConfig{},
		Plugins:      []*pb.PluginConfig{},
		ModelRouters: []*pb.ModelRouterConfig{},
	}

	// Get LLMs for namespace with preloaded relationships
	var llms []models.LLM
	llmQuery := s.db.Preload("Filters").Where("active = ?", true)
	if namespace == "" {
		// Global namespace - only global LLMs
		llmQuery = llmQuery.Where("namespace = ''")
	} else {
		// Specific namespace - global + matching namespace
		llmQuery = llmQuery.Where("(namespace = '' OR namespace = ?)", namespace)
	}

	if err := llmQuery.Order("id ASC").Find(&llms).Error; err != nil {
		return nil, fmt.Errorf("failed to get LLMs: %w", err)
	}
	// Filters and plugins are attached only to LLMs the snapshot carries. A
	// deleted (or inactive, or other-namespace) LLM keeps its llm_filters
	// and llm_plugins rows on the hub; sent on, they made the edge store
	// attachments to an LLM it never has, which its next sync could not
	// clear and then failed to re-insert.
	snapshotLLMs := make(map[uint]bool, len(llms))
	for _, llm := range llms {
		snapshotLLMs[llm.ID] = true
	}
	// Filters run top to bottom in the arranged order; the edge stores the
	// FilterIds position as llm_filters.order_index.
	if err := models.OrderLLMFilterList(s.db, llms); err != nil {
		return nil, fmt.Errorf("failed to order LLM filters: %w", err)
	}

	governedLLMs := s.loadGovernedMetadata(models.GovernedObjectTypeLLM)

	// Built-in rate limiting (snapshot_rate_limits.go): an LLM must not
	// reach edges without its rules, so a read failure fails the build.
	rateLimitRules, err := snapshotRateLimitRules(s.db, llms)
	if err != nil {
		return nil, fmt.Errorf("failed to read rate-limit rules: %w", err)
	}
	// Token authentication (snapshot_token_auth.go): an endpoint must not
	// reach edges without it, or they would serve it with app keys.
	endpointTokenAuth, err := snapshotEndpointTokenAuth(s.db)
	if err != nil {
		return nil, fmt.Errorf("failed to read endpoint token auth: %w", err)
	}

	// A filter's position in its chain; when it sits in several chains the
	// lowest position is reported on the FilterConfig (the per-LLM order is
	// what FilterIds carries).
	filterOrderIndex := map[uint]int32{}

	budgetModes, err := readEdgeBudgetModes(s.db)
	if err != nil {
		return nil, fmt.Errorf("failed to read the budgets' modes: %w", err)
	}

	// Convert LLMs to protobuf with complete configuration
	for _, llm := range llms {
		// Same slug the proxy routes /llm/.../{slug}/ by; edges look the LLM
		// up by this value (post-auth plugins, model-router rewrites).
		llmSlug := models.LLMRouteSlug(llm.Name)

		// Get filter IDs for this LLM
		filterIDs := make([]uint32, len(llm.Filters))
		for i, filter := range llm.Filters {
			filterIDs[i] = uint32(filter.ID)
			if cur, seen := filterOrderIndex[filter.ID]; !seen || int32(i) < cur {
				filterOrderIndex[filter.ID] = int32(i)
			}
		}

		// Handle optional monthly budget
		var monthlyBudget float64
		if llm.MonthlyBudget != nil {
			monthlyBudget = configured(*llm.MonthlyBudget, budgetModes.of(models.BudgetScopeLLM, llm.ID))
		}

		// Resolve secret references for microgateway
		// Edges never resolve references themselves (and released ones
		// would resolve $ENV/ against their own environment): what the
		// policy refuses goes out as a bare "$ENV/" (secrets.ForEdge).
		resolvedAPIKey := secrets.CredentialRefForEdge(llm.APIKey)
		resolvedEndpoint := secrets.ForEdge(secrets.ResolveRef(llm.APIEndpoint))

		// Encrypt API key using microgateway's encryption format
		encryptedAPIKey, err := s.encryptForMicrogateway(resolvedAPIKey)
		if err != nil {
			// Never send the key in plaintext: leave the LLM out, as for
			// tools, datasources and tokens.
			logger.Log.Error().Err(err).Uint("llm_id", llm.ID).Msg("Failed to encrypt LLM API key - excluding LLM from snapshot")
			continue
		}

		// The native API resource signing keys travel encrypted the same way.
		signing := llm.ResourceSigningKeys()
		if llm.ResourceSigningSecretUnreadable() {
			logger.Log.Error().Uint("llm_id", llm.ID).Msg("LLM resource signing secret does not decrypt with TYK_AI_SECRET_KEY - excluding LLM from snapshot")
			continue
		}
		encryptedSigningSecret, err := s.encryptForMicrogateway(signing.Secret)
		if err != nil {
			logger.Log.Error().Err(err).Uint("llm_id", llm.ID).Msg("Failed to encrypt LLM resource signing secret - excluding LLM from snapshot")
			continue
		}
		encryptedSigningPrev, err := s.encryptForMicrogateway(signing.Previous)
		if err != nil {
			logger.Log.Error().Err(err).Uint("llm_id", llm.ID).Msg("Failed to encrypt LLM resource signing secret - excluding LLM from snapshot")
			continue
		}
		var signingPrevExpiresAt *timestamppb.Timestamp
		if signing.Previous != "" && signing.PreviousExpiresAt != nil {
			signingPrevExpiresAt = timestamppb.New(*signing.PreviousExpiresAt)
		}

		// Resolve secret references in metadata and serialize to JSON
		// string; its credentials travel encrypted, like the API key.
		metadataJSON, metadataSecrets, err := s.llmMetadataForEdge(llm.Metadata)
		if err != nil {
			logger.Log.Error().Err(err).Uint("llm_id", llm.ID).Msg("Failed to encrypt LLM metadata credentials - excluding LLM from snapshot")
			continue
		}

		// Serialize allowed_models to JSON string
		var allowedModelsJSON string
		if len(llm.AllowedModels) > 0 {
			if allowedModelsBytes, err := json.Marshal(llm.AllowedModels); err == nil {
				allowedModelsJSON = string(allowedModelsBytes)
			}
		}

		// Price multiplier overrides: the edge prices its own usage, so it
		// needs them. Empty when none, like the waterfall.
		var priceMultipliersJSON string
		if len(llm.PriceMultipliers) > 0 {
			if b, err := json.Marshal(llm.PriceMultipliers); err == nil {
				priceMultipliersJSON = string(b)
			}
		}

		// Selectable models (TAS-35): the edge's Anthropic bridge resolves the
		// client's model against them. Empty when none, so an LLM without
		// them keeps the snapshot (and its checksum) it had before.
		var selectableModelsJSON string
		if len(llm.SelectableModels) > 0 {
			if b, err := json.Marshal(llm.SelectableModels); err == nil {
				selectableModelsJSON = string(b)
			}
		}

		// Serialize the failover waterfall the same way; empty when none so the
		// edge stores NULL and the checksum only moves when a waterfall exists.
		var failoverJSON string
		if llm.Failover.Enabled() {
			if failoverBytes, err := json.Marshal(llm.Failover); err == nil {
				failoverJSON = string(failoverBytes)
			}
		}

		// The budget anchor, so an edge can compute the LLM's period before
		// the first budget sync.
		var llmBudgetStartDate string
		if llm.BudgetStartDate != nil {
			llmBudgetStartDate = llm.BudgetStartDate.Format(time.RFC3339)
		}

		pbLLM := &pb.LLMConfig{
			Id:               uint32(llm.ID),
			Name:             llm.Name,
			Slug:             llmSlug,
			Vendor:           string(llm.Vendor),
			Endpoint:         resolvedEndpoint,
			ApiKeyEncrypted:  encryptedAPIKey, // Encrypted using microgateway's format
			DefaultModel:     llm.DefaultModel,
			MaxTokens:        4096, // Default value
			TimeoutSeconds:   30,   // Default value
			RetryCount:       3,    // Default value
			IsActive:         llm.Active,
			MonthlyBudget:    monthlyBudget,
			BudgetPeriod:     llm.BudgetPeriod,
			BudgetStartDate:  llmBudgetStartDate,
			RateLimitRpm:     0, // AI Studio doesn't have this field yet
			Metadata:         metadataJSON,
			GovernedMetadata: s.governedMetadataJSON(models.GovernedObjectTypeLLM, governedLLMs[models.BuiltinObjectID(llm.ID)]),
			AllowedModels:    allowedModelsJSON,
			Failover:         failoverJSON,
			Namespace:        llm.Namespace,
			DontLogBodies:    llm.DontLogBodies,
			ResourceSigningSecretEncrypted:     encryptedSigningSecret,
			ResourceSigningSecretPrevEncrypted: encryptedSigningPrev,
			ResourceSigningPrevExpiresAt:       signingPrevExpiresAt,
			VendorWorkspaceId:                  llm.VendorWorkspaceID,
			PriceMultipliers:                   priceMultipliersJSON,
			TracingContentModeMax:              llm.TracingContentModeMax,
			TracingPropagationOptOut:           llm.TracingPropagationOptOut,
			VendorEndUserId:                    llm.VendorEndUserID,
			MetadataSecretsEncrypted:           metadataSecrets,
			AllowInternalHost:                  llm.AllowInternalHost,
			SelectableModels:                   selectableModelsJSON,
			RateLimitRules:                     rateLimitRules[llm.ID],
			TokenAuth:                          endpointTokenAuth[endpointKey{models.EndpointTypeLLM, llm.ID}],
			IdentityRequirements:               identityRequirementsPB(llm.IdentityRequirements),
			FilterIds:        filterIDs,
			PluginIds:        llmPluginOrder[llm.ID],
			CreatedAt:        timestamppb.New(llm.CreatedAt),
			UpdatedAt:        timestamppb.New(llm.UpdatedAt),
		}
		snapshot.Llms = append(snapshot.Llms, pbLLM)
	}

	// Get Apps for namespace with relationships
	var apps, appBatch []models.App
	appQuery := snapshotApps(s.db.Preload("LLMs").Preload("Tools").Preload("Datasources").Preload("ModelRouters").Preload("SemanticRouters"), namespace)

	// In batches, ordered by id: each Preload lists the IDs of its Apps.
	if err := appQuery.FindInBatches(&appBatch, models.IDsPerQuery, func(*gorm.DB, int) error {
		apps = append(apps, appBatch...)
		return nil
	}).Error; err != nil {
		return nil, fmt.Errorf("failed to get Apps: %w", err)
	}

	// Batch-fetch all plugin resource associations for snapshot apps (avoids N+1)
	// and group them by app ID for O(1) lookup
	pluginResourcesByApp := make(map[uint][]models.AppPluginResource)
	for chunk := range slices.Chunk(apps, models.IDsPerQuery) {
		appIDs := make([]uint, len(chunk))
		for i := range chunk {
			appIDs[i] = chunk[i].ID
		}
		var resources []models.AppPluginResource
		if err := s.db.Where("app_id IN ?", appIDs).
			Preload("PluginResourceType").
			Find(&resources).Error; err != nil {
			// Apps would go out without their plugin resources.
			return nil, fmt.Errorf("failed to read the Apps' plugin resources: %w", err)
		}
		for _, apr := range resources {
			pluginResourcesByApp[apr.AppID] = append(pluginResourcesByApp[apr.AppID], apr)
		}
	}

	// Every grant is loaded: from here on each App's guardrail capability is
	// one that is safe to send with them.
	settle := make([]*models.App, len(apps))
	for i := range apps {
		settle[i] = &apps[i]
	}
	models.SettleAppGuardrailCapabilities(s.db, settle...)

	// Convert Apps to protobuf with LLM associations
	for _, app := range apps {
		// Get associated LLM IDs
		llmIDs := make([]uint32, len(app.LLMs))
		for i, llm := range app.LLMs {
			llmIDs[i] = uint32(llm.ID)
		}

		// Serialize metadata to JSON string
		var metadataJSON string
		if app.Metadata != nil {
			if metadataBytes, err := json.Marshal(app.Metadata); err == nil {
				metadataJSON = string(metadataBytes)
			}
		}

		// Format budget start date if available
		budgetStartDate := ""
		if app.BudgetStartDate != nil {
			budgetStartDate = app.BudgetStartDate.Format(time.RFC3339)
		}

		// Calculate current period usage from llm_chat_records for budget sync to edge
		var currentPeriodUsage float64
		if app.MonthlyBudget != nil && *app.MonthlyBudget > 0 { // also of a log-only budget
			// Calculate budget period using app's BudgetStartDate (handles mid-period resets)
			now := time.Now()
			periodStart, periodEnd := calculateBudgetPeriod(budget.PeriodKind(app.BudgetPeriod), app.BudgetStartDate, now)

			// The budget sync's latest figure when it has one: summing the
			// whole period here, for every budgeted App on every snapshot,
			// is a scan of the App's period each time.
			var totalCostCents float64
			if usage, ok := s.budgetSyncService.PeriodUsage(app.ID, periodStart); ok {
				currentPeriodUsage = usage
			} else if err := s.db.Model(&models.LLMChatRecord{}).
				Select("COALESCE(SUM(cost), 0)").
				Where("app_id = ? AND time_stamp >= ? AND time_stamp < ?", app.ID, periodStart, periodEnd.Add(time.Second)).
				Scan(&totalCostCents).Error; err != nil {
				logger.Log.Warn().Err(err).Uint("app_id", app.ID).Msg("Failed to calculate current period usage for app")
			} else {
				// Convert from cents*10000 to dollars
				currentPeriodUsage = totalCostCents / 10000.0
			}
		}

		// Get associated Tool IDs
		toolIDs := make([]uint32, len(app.Tools))
		for i, tool := range app.Tools {
			toolIDs[i] = uint32(tool.ID)
		}

		// Get associated Datasource IDs
		datasourceIDs := make([]uint32, len(app.Datasources))
		for i, ds := range app.Datasources {
			datasourceIDs[i] = uint32(ds.ID)
		}

		monthlyBudget := 0.0
		if app.MonthlyBudget != nil {
			monthlyBudget = configured(*app.MonthlyBudget, budgetModes.ofApp(app.ID))
		}
		pbApp := &pb.AppConfig{
			Id:                  uint32(app.ID),
			Name:                app.Name,
			Description:         app.Description,
			OwnerEmail:          "", // AI Studio doesn't have owner email field yet
			IsActive:            edgeAppActive(&app),
			MonthlyBudget:       monthlyBudget,
			BudgetStartDate:     budgetStartDate,
			BudgetPeriod:        app.BudgetPeriod,
			Metadata:            metadataJSON,
			Namespace:           app.Namespace,
			UserId:              uint32(app.OwnerUserID()), // Owner user ID: none for an App its project owns (models.App.OwnerUserID)
			Kind:                app.Kind,
			LlmIds:              llmIDs,
			ToolIds:             toolIDs,
			DatasourceIds:       datasourceIDs,
			ModelRouterIds:      appModelRouterIDs(&app),
			SemanticRouterIds:   appSemanticRouterIDs(&app),
			CurrentPeriodUsage:  currentPeriodUsage, // Current spending synced to edge for budget enforcement
			Tracing:             app.Tracing.EdgeJSON(),
			GuardrailCapability: app.GuardrailCapability,
			CreatedAt:           timestamppb.New(app.CreatedAt),
			UpdatedAt:           timestamppb.New(app.UpdatedAt),

			CurrentGuardrailCapability: currentGuardrailCapability(&app),
		}

		// Add plugin resource associations (from batch query above)
		if appPluginResources, ok := pluginResourcesByApp[app.ID]; ok && len(appPluginResources) > 0 {
			// Group by (plugin_id, resource_type_slug)
			type prKey struct {
				PluginID uint
				Slug     string
			}
			grouped := make(map[prKey]*pb.PluginResourceAssociation)
			for _, apr := range appPluginResources {
				// Only types an App credential grants access to reach the
				// gateways: informational or plugin-gated resources are never
				// checked at request time, so they have no business in the
				// snapshot. Associations to such types (from before the type
				// was classified) stay on the App but are not shipped.
				if apr.PluginResourceType == nil || !apr.PluginResourceType.AccessGrantedViaApp {
					continue
				}
				k := prKey{apr.PluginResourceType.PluginID, apr.PluginResourceType.Slug}
				if _, exists := grouped[k]; !exists {
					grouped[k] = &pb.PluginResourceAssociation{
						PluginId:         uint32(apr.PluginResourceType.PluginID),
						ResourceTypeSlug: apr.PluginResourceType.Slug,
					}
				}
				grouped[k].InstanceIds = append(grouped[k].InstanceIds, apr.InstanceID)
				grouped[k].Instances = append(grouped[k].Instances, &pb.ResourceInstanceSnapshot{
					Id:           apr.InstanceID,
					Name:         apr.InstanceName,
					PrivacyScore: int32(apr.InstancePrivacyScore),
					Metadata:     apr.InstanceMetadata,
				})
			}
			for _, pra := range grouped {
				pbApp.PluginResources = append(pbApp.PluginResources, pra)
			}
		}

		s.setAppProject(pbApp, &app)
		snapshot.Apps = append(snapshot.Apps, pbApp)
	}
	snapshot.PromptTemplates = snapshotPromptTemplates(s.db, apps, takenAt)
	snapshot.GuardrailExceptions = snapshotGuardrailExceptions(s.db, apps, takenAt)
	snapshot.GuardrailCapabilities = snapshotGuardrailCapabilities(apps)
	if snapshot.AgentApps, err = snapshotAgentApps(s.db, apps); err != nil {
		return nil, fmt.Errorf("failed to read agent Apps: %w", err)
	}
	snapshot.RateLimitSettings = s.snapshotRateLimitSettings(namespace)
	if snapshot.TokenIssuers, err = s.snapshotTokenIssuers(); err != nil {
		return nil, fmt.Errorf("failed to read token issuers: %w", err)
	}
	if snapshot.TokenAuthSettings, err = snapshotTokenAuthSettings(s.db); err != nil {
		return nil, fmt.Errorf("failed to read token auth settings: %w", err)
	}
	if snapshot.SpiffeTrustDomains, err = snapshotSPIFFETrustDomains(s.db); err != nil {
		return nil, fmt.Errorf("failed to read SPIFFE trust domains: %w", err)
	}
	snapshot.ProjectSettings = s.snapshotProjectSettings()
	if snapshot.CustomAgentTypes, err = snapshotCustomAgentTypes(s.db); err != nil {
		return nil, fmt.Errorf("failed to read custom agent types: %w", err)
	}
	if snapshot.ContextLedger, err = s.snapshotContextLedger(llms); err != nil {
		return nil, fmt.Errorf("failed to read the context ledger's settings: %w", err)
	}

	// Get Filters for namespace
	var filters []models.Filter
	filterQuery := s.db
	if namespace == "" {
		filterQuery = filterQuery.Where("namespace = ''")
	} else {
		filterQuery = filterQuery.Where("(namespace = '' OR namespace = ?)", namespace)
	}

	if err := filterQuery.Order("id ASC").Find(&filters).Error; err != nil {
		return nil, fmt.Errorf("failed to get Filters: %w", err)
	}

	// Query llm_filters join table to get LLM associations for each filter
	var llmFilterAssociations []struct {
		FilterID uint
		LLMID    uint
	}
	llmFilterQuery := s.db.Table("llm_filters").
		Select("llm_filters.filter_id, llm_filters.llm_id").
		Joins("JOIN llms ON llms.id = llm_filters.llm_id").
		Where("llms.active = ?", true)

	if namespace == "" {
		llmFilterQuery = llmFilterQuery.Where("llms.namespace = ''")
	} else {
		llmFilterQuery = llmFilterQuery.Where("(llms.namespace = '' OR llms.namespace = ?)", namespace)
	}

	if err := llmFilterQuery.Order("llm_filters.llm_id ASC, llm_filters.filter_id ASC").Find(&llmFilterAssociations).Error; err != nil {
		// The edge attaches filters from these lists too: a snapshot without
		// them is not sent.
		return nil, fmt.Errorf("failed to read LLM filter attachments: %w", err)
	}

	// LLM privacy scores, for a guardrail judge's privacy rule
	// (edgeJudgeConfig).
	llmPrivacy := make(map[uint]int, len(llms))
	for _, l := range llms {
		llmPrivacy[l.ID] = l.PrivacyScore
	}

	// Build map of filter_id -> []llm_id for efficient lookup
	filterLLMMap := make(map[uint][]uint32)
	for _, assoc := range llmFilterAssociations {
		if !snapshotLLMs[assoc.LLMID] {
			continue
		}
		filterLLMMap[assoc.FilterID] = append(filterLLMMap[assoc.FilterID], uint32(assoc.LLMID))
	}

	// Guardrail connection references are resolved once per distinct
	// reference for the whole snapshot, not once per filter field: GetValue
	// reads the secret store on every call.
	resolvedRefs := map[string]string{}
	resolveRef := func(v string) string {
		if !strings.HasPrefix(v, "$") {
			return v
		}
		if r, ok := resolvedRefs[v]; ok {
			return r
		}
		// $ENV/ only resolves names on AI_STUDIO_ENV_REF_ALLOWLIST, never the
		// hub's own settings. guardrails.ConfigJSONForEdge renders a value
		// left unresolved per field: a dud key for secret fields (a provider
		// client would replace an empty key with its own environment's), a
		// bare "$ENV/" otherwise.
		r := guardrails.ResolveConnectionValue(v)
		resolvedRefs[v] = r
		return r
	}

	// Convert Filters to protobuf
	for _, filter := range filters {
		llmIDs := filterLLMMap[filter.ID]
		pbFilter := &pb.FilterConfig{
			Id:             uint32(filter.ID),
			Name:           filter.Name,
			Description:    filter.Description,
			Script:         string(filter.Script),
			ResponseFilter: filter.ResponseFilter,
			IsActive:       true, // AI Studio Filter model doesn't have IsActive field yet
			OrderIndex:     filterOrderIndex[filter.ID], // Position in the LLM chain (lowest across LLMs)
			Namespace:      filter.Namespace,
			LlmIds:         llmIDs, // Populated from llm_filters join table
			CreatedAt:      timestamppb.New(filter.CreatedAt),
			UpdatedAt:      timestamppb.New(filter.UpdatedAt),
			Kind:           filter.Kind,
		}
		if filter.LogOnly() {
			// Sent for log-only filters alone, so the checksum of every other
			// configuration stays as it was.
			pbFilter.Mode = filter.Mode
		}
		if filter.IsGuardrail() {
			// Edges have no secret store: resolve connection references here,
			// as the LLM API keys above are, and send the secret ones
			// encrypted the same way (deterministic, so the checksum is
			// stable). One that cannot be encrypted goes out as the refused
			// key, never in clear.
			filterID := filter.ID
			encrypt := func(v string) string {
				c, err := s.encryptForMicrogateway(v)
				if err != nil {
					logger.Log.Error().Err(err).Uint("filter_id", filterID).Msg("Failed to encrypt guardrail connection secret - edges get a refused key")
					return ""
				}
				return c
			}
			configJSON, err := guardrails.ConfigJSONForEdge(edgeJudgeConfig(filter.ID, filter.Config, llmIDs, llmPrivacy), resolveRef, encrypt)
			if err != nil {
				logger.Log.Warn().Err(err).Uint("filter_id", filter.ID).Msg("Skipping guardrail filter with invalid config in snapshot")
				continue
			}
			pbFilter.Config = configJSON
		}
		snapshot.Filters = append(snapshot.Filters, pbFilter)

		logger.Log.Debug().
			Uint("filter_id", filter.ID).
			Str("filter_name", filter.Name).
			Int("llm_count", len(llmIDs)).
			Msg("Filter synced with LLM associations")
	}

	// Get ModelPrices for namespace
	var modelPrices []models.ModelPrice
	priceQuery := s.db
	// ModelPrice doesn't have namespace field in AI Studio yet, so get all for now
	if err := priceQuery.Order("id ASC").Find(&modelPrices).Error; err != nil {
		return nil, fmt.Errorf("failed to get ModelPrices: %w", err)
	}

	// Convert ModelPrices to protobuf
	for _, price := range modelPrices {
		pbPrice := &pb.ModelPriceConfig{
			Id:           uint32(price.ID),
			Vendor:       price.Vendor,
			ModelName:    price.ModelName,
			Cpt:          price.CPT,
			Cpit:         price.CPIT,
			CacheWritePt: price.CacheWritePT,
			CacheReadPt:  price.CacheReadPT,
			Currency:     price.Currency,
			Namespace:    "", // AI Studio ModelPrice doesn't have namespace yet
			CreatedAt:    timestamppb.New(price.CreatedAt),
			UpdatedAt:    timestamppb.New(price.UpdatedAt),
			// 0 (unset) is left out of the message, so the config checksum
			// moves only for a price that has one.
			CacheWrite_1HPt: price.CacheWrite1hPT,
		}
		snapshot.ModelPrices = append(snapshot.ModelPrices, pbPrice)
	}

	// Get Plugins for namespace with preloaded LLM associations to avoid N+1 queries
	logger.Log.Debug().Str("namespace", namespace).Msg("Starting plugin query for configuration snapshot")

	var plugins []models.Plugin
	var pluginQuery *gorm.DB

	pluginQuery = s.db.Model(&models.Plugin{})
	if namespace == "" {
		logger.Log.Debug().Msg("Querying plugins for global namespace only")
		pluginQuery = pluginQuery.Where("namespace = '' AND is_active = ?", true)
	} else {
		logger.Log.Debug().
			Str("target_namespace", namespace).
			Msg("Querying plugins for specific namespace (global + tenant)")
		pluginQuery = pluginQuery.Where("(namespace = '' OR namespace = ?) AND is_active = ?", namespace, true)
	}

	if err := pluginQuery.Order("id ASC").Find(&plugins).Error; err != nil {
		return nil, fmt.Errorf("failed to get Plugins: %w", err)
	}

	// Preload all LLMPlugin associations in a single query to avoid N+1
	var pluginIDs []uint
	for _, plugin := range plugins {
		pluginIDs = append(pluginIDs, plugin.ID)
	}

	var allLLMPlugins []models.LLMPlugin
	if len(pluginIDs) > 0 {
		if err := s.db.Where("plugin_id IN ? AND is_active = ?", pluginIDs, true).
			Order("plugin_id ASC, order_index ASC").
			Find(&allLLMPlugins).Error; err != nil {
			// The edge attaches plugins to LLMs from these lists: a snapshot
			// without them would run every LLM without its plugins.
			return nil, fmt.Errorf("failed to read LLM plugin attachments: %w", err)
		}
	}

	// Create a map of plugin_id -> []LLMPlugin for fast lookup
	llmPluginMap := make(map[uint][]models.LLMPlugin)
	for _, lp := range allLLMPlugins {
		if !snapshotLLMs[lp.LLMID] {
			continue
		}
		llmPluginMap[lp.PluginID] = append(llmPluginMap[lp.PluginID], lp)
	}

	logger.Log.Debug().
		Str("namespace", namespace).
		Int("found_plugins", len(plugins)).
		Msg("Plugin query completed")

	// One PluginConfig per plugin, listing every LLM it is attached to. This
	// used to send one per attachment, each with the same id, and an edge
	// could not store the second: the whole sync failed for any plugin on two
	// LLMs. The edge keeps a single config per plugin, so per-LLM overrides
	// survive only when the plugin is on one LLM (as before); with several,
	// the base config goes out and differing overrides are logged.
	for _, plugin := range plugins {
		llmPlugins := llmPluginMap[plugin.ID] // ordered by order_index

		cfg := plugin.Config
		llmIDs := make([]uint32, 0, len(llmPlugins))
		overrides := 0
		for _, lp := range llmPlugins {
			llmIDs = append(llmIDs, uint32(lp.LLMID))
			if len(lp.ConfigOverride) > 0 {
				overrides++
			}
		}
		if len(llmPlugins) == 1 && overrides == 1 {
			merged, err := config.MergePluginConfigMaps(plugin.Config, llmPlugins[0].ConfigOverride)
			if err != nil {
				logger.Log.Error().Err(err).
					Uint("plugin_id", plugin.ID).
					Uint("llm_id", llmPlugins[0].LLMID).
					Msg("Failed to merge plugin config, using base config")
			} else {
				cfg = merged
			}
		} else if overrides > 0 {
			logger.Log.Warn().
				Uint("plugin_id", plugin.ID).
				Str("plugin_name", plugin.Name).
				Int("llm_count", len(llmPlugins)).
				Msg("Plugin has per-LLM config overrides on several LLMs; edges run it with its base config")
		}

		var configJSON string
		if cfg != nil {
			if configBytes, err := json.Marshal(cfg); err == nil {
				configJSON = string(configBytes)
			}
		}

		logger.Log.Debug().
			Uint("plugin_id", plugin.ID).
			Str("plugin_name", plugin.Name).
			Str("hook_type", plugin.HookType).
			Strs("hook_types", plugin.HookTypes).
			Int("llm_count", len(llmIDs)).
			Msg("Syncing plugin to edge")

		snapshot.Plugins = append(snapshot.Plugins, &pb.PluginConfig{
			Id:            uint32(plugin.ID),
			Name:          plugin.Name,
			Description:   plugin.Description,
			Command:       plugin.Command,
			Checksum:      plugin.Checksum,
			Config:        configJSON,
			HookType:      plugin.HookType,
			HookTypes:     plugin.HookTypes, // All hook types for hybrid plugins
			IsActive:      plugin.IsActive,
			Namespace:     plugin.Namespace,
			LlmIds:        llmIDs,
			ServiceScopes: plugin.ServiceScopes, // Service API scopes
			AuthPluginIds: endpointAuthPlugins[endpointKey{models.EndpointTypePlugin, plugin.ID}],
			TokenAuth:     endpointTokenAuth[endpointKey{models.EndpointTypePlugin, plugin.ID}],
			CreatedAt:     timestamppb.New(plugin.CreatedAt),
			UpdatedAt:     timestamppb.New(plugin.UpdatedAt),
			// Deterministic ciphertext (encryptForMicrogateway), so the
			// snapshot checksum changes when a referenced secret does and
			// edges show as pending until the change is pushed.
			ConfigSecretsEncrypted: s.pluginConfigSecretsForEdge(&plugin, cfg),
			AllowInternalHost:      plugin.AllowInternalHost,
		})
	}

	// Get Model Routers for namespace (Enterprise feature)
	var modelRouters []models.ModelRouter
	routerQuery := s.db.Preload("Pools.Vendors.LLM").Preload("Pools.Vendors.Mappings").Where("active = ?", true)
	if namespace == "" {
		routerQuery = routerQuery.Where("namespace = ''")
	} else {
		routerQuery = routerQuery.Where("(namespace = '' OR namespace = ?)", namespace)
	}

	if err := routerQuery.Order("id ASC").Find(&modelRouters).Error; err != nil {
		logger.Log.Warn().Err(err).Msg("Failed to get Model Routers (Enterprise feature may not be enabled)")
		// Don't fail - model routers are optional Enterprise feature
	}

	// Convert Model Routers to protobuf
	for _, router := range modelRouters {
		pbRouter := &pb.ModelRouterConfig{
			Id:          uint32(router.ID),
			Name:        router.Name,
			Slug:        router.Slug,
			Description: router.Description,
			ApiCompat:   router.APICompat,
			IsActive:    router.Active,
			Namespace:   router.Namespace,
			CreatedAt:   timestamppb.New(router.CreatedAt),
			UpdatedAt:   timestamppb.New(router.UpdatedAt),
			AuthPluginIds: endpointAuthPlugins[endpointKey{models.EndpointTypeModelRouter, router.ID}],
			TokenAuth:     endpointTokenAuth[endpointKey{models.EndpointTypeModelRouter, router.ID}],
		}

		// Convert pools
		for _, pool := range router.Pools {
			pbPool := &pb.ModelPoolConfig{
				Id:                 uint32(pool.ID),
				Name:               pool.Name,
				ModelPattern:       pool.ModelPattern,
				SelectionAlgorithm: string(pool.SelectionAlgorithm),
				Priority:           int32(pool.Priority),
			}

			// Convert vendors with their mappings
			for _, vendor := range pool.Vendors {
				llmSlug := ""
				if vendor.LLM != nil {
					llmSlug = models.LLMRouteSlug(vendor.LLM.Name)
				}
				pbVendor := &pb.PoolVendorConfig{
					Id:       uint32(vendor.ID),
					LlmId:    uint32(vendor.LLMID),
					LlmSlug:  llmSlug,
					Weight:   int32(vendor.Weight),
					IsActive: vendor.Active,
				}

				// Convert vendor-specific mappings
				for _, mapping := range vendor.Mappings {
					pbMapping := &pb.ModelMappingConfig{
						Id:          uint32(mapping.ID),
						SourceModel: mapping.SourceModel,
						TargetModel: mapping.TargetModel,
					}
					pbVendor.Mappings = append(pbVendor.Mappings, pbMapping)
				}

				pbPool.Vendors = append(pbPool.Vendors, pbVendor)
			}

			pbRouter.Pools = append(pbRouter.Pools, pbPool)
		}

		snapshot.ModelRouters = append(snapshot.ModelRouters, pbRouter)

		logger.Log.Debug().
			Uint("router_id", router.ID).
			Str("router_slug", router.Slug).
			Int("pool_count", len(router.Pools)).
			Msg("Model Router synced to snapshot")
	}

	// Semantic Routers (Enterprise). The configuration travels as JSON; the
	// edge compiles it with the engine. The router's embedder is flattened
	// in: a linked one as an LLM reference, a standalone one inline with its
	// key encrypted (fail-closed: a key that cannot be encrypted keeps the
	// router off the edge).
	var semanticRouters []models.SemanticRouter
	semanticQuery := s.db.Preload("Embedder.LLM").Where("active = ?", true)
	if namespace == "" {
		semanticQuery = semanticQuery.Where("namespace = ''")
	} else {
		semanticQuery = semanticQuery.Where("(namespace = '' OR namespace = ?)", namespace)
	}
	if err := semanticQuery.Order("id ASC").Find(&semanticRouters).Error; err != nil {
		logger.Log.Warn().Err(err).Msg("Failed to get Semantic Routers")
	}
	for _, router := range semanticRouters {
		if router.Embedder != nil {
			if err := router.Embedder.UsableInNamespace(router.Namespace); err != nil {
				logger.Log.Error().Err(err).Uint("router_id", router.ID).Msg("Semantic Router embedder not available in its namespace; not synced")
				continue
			}
		}
		cfg, err := router.EdgeConfigJSON(s.db, s.encryptForMicrogateway)
		if err != nil {
			logger.Log.Error().Err(err).Uint("router_id", router.ID).Msg("Failed to encode Semantic Router; not synced")
			continue
		}
		snapshot.SemanticRouters = append(snapshot.SemanticRouters, &pb.SemanticRouterConfig{
			Id:         uint32(router.ID),
			Name:       router.Name,
			Slug:       router.Slug,
			Namespace:  router.Namespace,
			IsActive:   router.Active,
			ConfigJson: cfg,
			CreatedAt:  timestamppb.New(router.CreatedAt),
			UpdatedAt:  timestamppb.New(router.UpdatedAt),
			AuthPluginIds: endpointAuthPlugins[endpointKey{models.EndpointTypeSemanticRouter, router.ID}],
			TokenAuth:     endpointTokenAuth[endpointKey{models.EndpointTypeSemanticRouter, router.ID}],
		})
	}

	// Get Tools for namespace with relationships
	var tools []models.Tool
	toolQuery := s.db.Preload("Filters").Where("active = ?", true)
	if namespace == "" {
		toolQuery = toolQuery.Where("namespace = ''")
	} else {
		toolQuery = toolQuery.Where("(namespace = '' OR namespace = ?)", namespace)
	}

	if err := toolQuery.Order("id ASC").Find(&tools).Error; err != nil {
		return nil, fmt.Errorf("failed to get Tools: %w", err)
	}

	// Query tool_filters join table for filter IDs
	var toolFilterAssociations []struct {
		ToolID   uint
		FilterID uint
	}
	if len(tools) > 0 {
		var toolIDs []uint
		for _, tool := range tools {
			toolIDs = append(toolIDs, tool.ID)
		}
		// A deleted filter is soft-deleted and keeps its tool_filters rows;
		// it no longer filters anything, so it is not listed (edges leave
		// out a tool whose listed filter they do not get).
		if err := s.db.Table("tool_filters").
			Select("tool_filters.tool_id, tool_filters.filter_id").
			Joins("JOIN filters ON filters.id = tool_filters.filter_id AND filters.deleted_at IS NULL").
			Where("tool_filters.tool_id IN ?", toolIDs).
			Find(&toolFilterAssociations).Error; err != nil {
			// Tools would go out without their filters.
			return nil, fmt.Errorf("failed to read tool filter attachments: %w", err)
		}
	}

	// Build map of tool_id -> []filter_id
	toolFilterMap := make(map[uint][]uint32)
	for _, assoc := range toolFilterAssociations {
		toolFilterMap[assoc.ToolID] = append(toolFilterMap[assoc.ToolID], uint32(assoc.FilterID))
	}

	// Query app_tools join table for app IDs
	var appToolAssociations []struct {
		ToolID uint
		AppID  uint
	}
	if len(tools) > 0 {
		var toolIDs []uint
		for _, tool := range tools {
			toolIDs = append(toolIDs, tool.ID)
		}
		if err := s.db.Table("app_tools").
			Select("tool_id, app_id").
			Where("tool_id IN ?", toolIDs).
			Find(&appToolAssociations).Error; err != nil {
			return nil, fmt.Errorf("failed to read the Apps' tools: %w", err)
		}
	}

	// Build map of tool_id -> []app_id
	toolAppMap := make(map[uint][]uint32)
	for _, assoc := range appToolAssociations {
		toolAppMap[assoc.ToolID] = append(toolAppMap[assoc.ToolID], uint32(assoc.AppID))
	}

	// Convert Tools to protobuf
	governedTools := s.loadGovernedMetadata(models.GovernedObjectTypeTool)
	for _, tool := range tools {
		// Resolve and encrypt auth key for edge transit (fail-closed: skip tool if encryption fails)
		resolvedAuthKey := secrets.CredentialRefForEdge(tool.AuthKey)
		encryptedAuthKey := ""
		if resolvedAuthKey != "" {
			encrypted, err := s.encryptForMicrogateway(resolvedAuthKey)
			if err != nil {
				logger.Log.Error().Err(err).Uint("tool_id", tool.ID).Msg("Failed to encrypt tool auth key - excluding tool from snapshot")
				continue
			}
			encryptedAuthKey = encrypted
		}

		// Serialize metadata to JSON string
		var metadataJSON string
		if tool.Metadata != nil {
			if metadataBytes, err := json.Marshal(tool.Metadata); err == nil {
				metadataJSON = string(metadataBytes)
			}
		}

		pbTool := &pb.ToolConfig{
			Id:                  uint32(tool.ID),
			Name:                tool.Name,
			Slug:                tool.Slug,
			Description:         tool.Description,
			ToolType:            tool.ToolType,
			OasSpec:             tool.OASSpec,
			AvailableOperations: tool.AvailableOperations,
			PrivacyScore:        int32(tool.PrivacyScore),
			AuthKeyEncrypted:    encryptedAuthKey,
			AuthSchemaName:      tool.AuthSchemaName,
			IsActive:            tool.Active,
			RestAccessDisabled:  tool.RESTAccessDisabled,
			McpAccessDisabled:   tool.MCPAccessDisabled,
			Namespace:           tool.Namespace,
			Metadata:            metadataJSON,
			GovernedMetadata:    s.governedMetadataJSON(models.GovernedObjectTypeTool, governedTools[models.BuiltinObjectID(tool.ID)]),
			FilterIds:           toolFilterMap[tool.ID],
			AppIds:              toolAppMap[tool.ID],
			AuthPluginIds:       endpointAuthPlugins[endpointKey{models.EndpointTypeTool, tool.ID}],
			TokenAuth:           endpointTokenAuth[endpointKey{models.EndpointTypeTool, tool.ID}],
			TracingContentModeMax: tool.TracingContentModeMax,
			AllowInternalHost:     tool.AllowInternalHost,
			CreatedAt:           timestamppb.New(tool.CreatedAt),
			UpdatedAt:           timestamppb.New(tool.UpdatedAt),
		}
		snapshot.Tools = append(snapshot.Tools, pbTool)
	}

	// Get Datasources for namespace
	var datasources []models.Datasource
	// Embedders are flattened into each datasource's embed_* fields, so the
	// edge needs no Embedder objects; a linked embedder resolves its LLM's
	// connection here.
	dsQuery := s.db.Preload("Embedder.LLM").Where("active = ?", true)
	if namespace == "" {
		dsQuery = dsQuery.Where("namespace = ''")
	} else {
		dsQuery = dsQuery.Where("(namespace = '' OR namespace = ?)", namespace)
	}

	if err := dsQuery.Order("id ASC").Find(&datasources).Error; err != nil {
		return nil, fmt.Errorf("failed to get Datasources: %w", err)
	}

	// Query app_datasources join table for app IDs
	var appDsAssociations []struct {
		DatasourceID uint
		AppID        uint
	}
	if len(datasources) > 0 {
		var dsIDs []uint
		for _, ds := range datasources {
			dsIDs = append(dsIDs, ds.ID)
		}
		if err := s.db.Table("app_datasources").
			Select("datasource_id, app_id").
			Where("datasource_id IN ?", dsIDs).
			Find(&appDsAssociations).Error; err != nil {
			return nil, fmt.Errorf("failed to read the Apps' datasources: %w", err)
		}
	}

	// Build map of datasource_id -> []app_id
	dsAppMap := make(map[uint][]uint32)
	for _, assoc := range appDsAssociations {
		dsAppMap[assoc.DatasourceID] = append(dsAppMap[assoc.DatasourceID], uint32(assoc.AppID))
	}

	// Convert Datasources to protobuf (fail-closed: skip datasource if any secret encryption fails)
	governedDatasources := s.loadGovernedMetadata(models.GovernedObjectTypeDatasource)
	for _, ds := range datasources {
		// Resolve and encrypt secrets for edge transit
		resolvedConnString := secrets.ForEdge(secrets.ResolveRef(ds.DBConnString))
		encryptedConnString := ""
		if resolvedConnString != "" {
			encrypted, err := s.encryptForMicrogateway(resolvedConnString)
			if err != nil {
				logger.Log.Error().Err(err).Uint("ds_id", ds.ID).Msg("Failed to encrypt datasource connection string - excluding from snapshot")
				continue
			}
			encryptedConnString = encrypted
		}

		resolvedConnAPIKey := secrets.CredentialRefForEdge(ds.DBConnAPIKey)
		encryptedConnAPIKey := ""
		if resolvedConnAPIKey != "" {
			encrypted, err := s.encryptForMicrogateway(resolvedConnAPIKey)
			if err != nil {
				logger.Log.Error().Err(err).Uint("ds_id", ds.ID).Msg("Failed to encrypt datasource API key - excluding from snapshot")
				continue
			}
			encryptedConnAPIKey = encrypted
		}

		// An embedder linked to an LLM scoped to another namespace must not
		// carry that LLM's credentials here (the API refuses such links;
		// this covers rows saved before it did).
		embed := ds.EmbedFields(true)
		// The key as stored (a reference unresolved), so a reference to an
		// empty secret is told apart from no key.
		embedKeyRef := ds.FlattenedEmbed().APIKey
		embedAllowInternalHost := ds.Embedder != nil && ds.Embedder.AllowsInternalHost()
		if ds.Embedder != nil {
			if err := ds.Embedder.UsableInNamespace(ds.Namespace); err != nil {
				logger.Log.Error().Err(err).Uint("ds_id", ds.ID).Msg("Datasource embedder not available in its namespace - syncing it without embedding settings")
				embed = models.LegacyEmbed{}
				embedKeyRef = ""
				embedAllowInternalHost = false
			}
		}
		embed.URL = secrets.ForEdge(embed.URL)
		resolvedEmbedAPIKey := secrets.CredentialRefForEdge(embedKeyRef)
		encryptedEmbedAPIKey := ""
		if resolvedEmbedAPIKey != "" {
			encrypted, err := s.encryptForMicrogateway(resolvedEmbedAPIKey)
			if err != nil {
				logger.Log.Error().Err(err).Uint("ds_id", ds.ID).Msg("Failed to encrypt embedder API key - excluding from snapshot")
				continue
			}
			encryptedEmbedAPIKey = encrypted
		}

		// Serialize metadata to JSON string
		var metadataJSON string
		if ds.Metadata != nil {
			if metadataBytes, err := json.Marshal(ds.Metadata); err == nil {
				metadataJSON = string(metadataBytes)
			}
		}

		pbDS := &pb.DatasourceConfig{
			Id:                    uint32(ds.ID),
			Name:                  ds.Name,
			ShortDescription:      ds.ShortDescription,
			LongDescription:       ds.LongDescription,
			Icon:                  ds.Icon,
			Url:                   ds.Url,
			PrivacyScore:          int32(ds.PrivacyScore),
			DbSourceType:          ds.DBSourceType,
			DbConnStringEncrypted: encryptedConnString,
			DbConnApiKeyEncrypted: encryptedConnAPIKey,
			DbName:                ds.DBName,
			EmbedVendor:           string(embed.Vendor),
			EmbedUrl:              embed.URL,
			EmbedApiKeyEncrypted:  encryptedEmbedAPIKey,
			EmbedModel:            embed.Model,
			IsActive:              ds.Active,
			Namespace:             ds.Namespace,
			Metadata:              metadataJSON,
			GovernedMetadata:      s.governedMetadataJSON(models.GovernedObjectTypeDatasource, governedDatasources[models.BuiltinObjectID(ds.ID)]),
			AppIds:                dsAppMap[ds.ID],
			AuthPluginIds:         endpointAuthPlugins[endpointKey{models.EndpointTypeDatasource, ds.ID}],
			TokenAuth:             endpointTokenAuth[endpointKey{models.EndpointTypeDatasource, ds.ID}],
			IdentityRequirements:  identityRequirementsPB(ds.IdentityRequirements),
			TracingContentModeMax: ds.TracingContentModeMax,
			AllowInternalHost:      ds.AllowInternalHost,
			EmbedAllowInternalHost: embedAllowInternalHost,
			CreatedAt:             timestamppb.New(ds.CreatedAt),
			UpdatedAt:             timestamppb.New(ds.UpdatedAt),
		}
		snapshot.Datasources = append(snapshot.Datasources, pbDS)
	}

	// Get OAuth Clients for MCP authentication on edges
	var oauthClients []models.OAuthClient
	if err := s.db.Order("id ASC").Find(&oauthClients).Error; err != nil {
		logger.Log.Warn().Err(err).Msg("Failed to get OAuth clients for edge sync")
		// Don't fail - OAuth is optional
	}

	for _, client := range oauthClients {
		var userID uint32
		if client.UserID != nil {
			userID = uint32(*client.UserID)
		}
		pbClient := &pb.OAuthClientConfig{
			Id:               uint32(client.ID),
			ClientId:         client.ClientID,
			ClientSecretHash: client.ClientSecret, // Already bcrypt hashed, safe to transmit
			ClientName:       client.ClientName,
			RedirectUris:     client.RedirectURIs,
			UserId:           userID,
			Scope:            client.Scope,
			CreatedAt:        timestamppb.New(client.CreatedAt),
			UpdatedAt:        timestamppb.New(client.UpdatedAt),
		}
		snapshot.OauthClients = append(snapshot.OauthClients, pbClient)
	}

	// Get non-expired Access Tokens for MCP authentication on edges: only
	// those bound to an App this snapshot carries (active, and global or in
	// this namespace), so an edge never holds another namespace's tokens
	// (E-H4). A token with no App grants nothing, here or on the hub.
	var accessTokens []models.AccessToken
	if err := s.db.Where("expires_at > ? AND app_id IN (?)", time.Now(), snapshotAppIDs(s.db, namespace)).
		Order("id ASC").Find(&accessTokens).Error; err != nil {
		logger.Log.Warn().Err(err).Msg("Failed to get access tokens for edge sync")
		// Don't fail - OAuth is optional
	}

	// The snapshot's Apps, by id: what its sign-in tokens are checked
	// against.
	snapshotAppsByID := make(map[uint]*models.App, len(apps))
	for i := range apps {
		snapshotAppsByID[apps[i].ID] = &apps[i]
	}
	bindings := make([]models.SignInBinding, len(accessTokens))
	for i := range accessTokens {
		bindings[i] = accessTokens[i].SignInBinding
	}
	checksums := policyChecksums(s.db, bindings...)
	for _, token := range accessTokens {
		// A sign-in token the edge would refuse for its App (znqr.171) is
		// not sent: the same check as ValidateAccessToken's
		// (accessTokenAppRefusal). One whose App this snapshot does not
		// carry is left out too.
		if token.SignInBinding.IsSet() && token.Grant == "" {
			var app *models.App
			if token.AppID != nil {
				app = snapshotAppsByID[*token.AppID]
			}
			if models.SignInAppRefusal(&token, app) != "" {
				continue
			}
		}

		// The hub stores only "sha256:<hex>" of a token (models.HashOAuthSecret);
		// the edge looks tokens up by the same hex digest, so the snapshot
		// carries the digest and never the token.
		tokenHash := strings.TrimPrefix(token.Token, models.OAuthSecretHashPrefix)
		if tokenHash == token.Token || tokenHash == "" {
			// Not hashed yet (models.HashOAuthSecretsAtRest runs at start):
			// leave it out rather than send it.
			logger.Log.Warn().Uint("token_id", token.ID).Msg("Access token not stored hashed - excluding from snapshot")
			continue
		}

		// The app binding travels with the token: without it the edge cannot run
		// the same tool ACL the hub does, and would have to refuse the token.
		var appID uint32
		if token.AppID != nil {
			appID = uint32(*token.AppID)
		}

		pbToken := &pb.AccessTokenConfig{
			Id:             uint32(token.ID),
			TokenHash:      tokenHash,
			ClientId:       token.ClientID,
			UserId:         uint32(token.UserID),
			AppId:          appID,
			Scope:          token.Scope,
			ExpiresAt:      timestamppb.New(token.ExpiresAt),
			CreatedAt:      timestamppb.New(token.CreatedAt),
			UpdatedAt:      timestamppb.New(token.UpdatedAt),
			Grant:          token.Grant,
			Identity:       token.Identity,
			SignIn:         signInBindingPB(token.SignInBinding, checksums),
		}
		snapshot.AccessTokens = append(snapshot.AccessTokens, pbToken)
	}

	// Agent Call Tracing (Enterprise): edges fingerprint with the hub's
	// derived HMAC key (D4), sent encrypted like LLM API keys; a key that
	// cannot be encrypted is left out, never sent in plaintext.
	if id, key, ok := agenttrace.EdgeKey(); ok {
		enc, err := s.encryptForMicrogateway(base64.StdEncoding.EncodeToString(key))
		if err != nil {
			logger.Log.Error().Err(err).Msg("Failed to encrypt the agent tracing fingerprint key - leaving it out of the snapshot")
		} else {
			snapshot.AgentTracingKeys = &pb.AgentTracingKeys{KeyId: uint32(id), HmacKeyEncrypted: enc}
		}
		if g, ok := agenttrace.EdgeContentGlobals(); ok {
			snapshot.AgentTracingContentPolicy = &pb.AgentTracingContentPolicy{
				Ceiling:            g.Ceiling,
				DefaultMode:        g.DefaultMode,
				MaxRequestOverride: g.MaxRequestOverride,
				StoreCap:           g.StoreCap,
				MaxPartBytes:       uint32(max(g.MaxPartBytes, 0)),
				MaxSpanBytes:       uint32(max(g.MaxSpanBytes, 0)),
				StoreBinary:        g.StoreBinary,
				RedactionDetectors: g.Detectors,
				// While the hub exports assembled spans, edges leave out
				// their live proxy span too (jyx.90).
				AssembledExportActive: agenttrace.ExportActive(),
			}
		}
	}
	snapshot.SpanUserId = s.spanUserIDPolicy()

	logger.Log.Debug().
		Str("namespace", namespace).
		Int("llm_count", len(snapshot.Llms)).
		Int("app_count", len(snapshot.Apps)).
		Int("filter_count", len(snapshot.Filters)).
		Int("price_count", len(snapshot.ModelPrices)).
		Int("plugin_count", len(snapshot.Plugins)).
		Int("model_router_count", len(snapshot.ModelRouters)).
		Int("tool_count", len(snapshot.Tools)).
		Int("datasource_count", len(snapshot.Datasources)).
		Int("oauth_client_count", len(snapshot.OauthClients)).
		Int("access_token_count", len(snapshot.AccessTokens)).
		Msg("Generated configuration snapshot for edge")

	if forOlderEdge {
		removeLogOnlyFilters(snapshot)
	} else if err := s.withholdLogOnlyFilters(namespace, snapshot); err != nil {
		return nil, err
	}

	// Entries an edge cannot store (a key edges keep unique, such as a tool
	// or LLM slug, used twice: rows written before the hub refused that) are
	// left out here, so that edges of any version apply the rest; edges that
	// know omitted_entries report them back. The lowest ID keeps the key.
	if clean, left := snapshotguard.Sanitize(snapshot); len(left) > 0 {
		snapshot = clean
		snapshot.OmittedEntries = snapshotguard.Strings(left)
		for _, line := range snapshot.OmittedEntries {
			if omittedEntryLogDue(namespace + "\x00" + line) {
				logger.Log.Warn().Str("namespace", namespace).Msg("Configuration snapshot for edges: " + line + "; rename it so edges can load it")
			}
		}
	}

	// Compute checksum for the snapshot
	checksum, err := computeSnapshotChecksum(snapshot, func(b []byte) []byte {
		return s.snapshotDigests.normalize(b, time.Now())
	})
	if err != nil {
		logger.Log.Error().Err(err).Str("namespace", namespace).Msg("Failed to compute snapshot checksum")
		// Don't fail the snapshot, just log the error - edge can still sync
	} else {
		snapshot.Checksum = checksum

		logger.Log.Info().
			Str("namespace", namespace).
			Str("checksum", checksum).
			Str("version", snapshot.Version).
			Msg("Computed snapshot checksum")

		if forOlderEdge {
			return snapshot, nil
		}
		// Update namespace sync status in database
		if err := s.updateNamespaceSyncStatus(namespace, checksum, snapshot.Version); err != nil {
			logger.Log.Error().Err(err).Str("namespace", namespace).Msg("Failed to update namespace sync status")
		}
	}

	return snapshot, nil
}

// omittedEntryLogged is when each left-out snapshot entry was last logged.
// Snapshots are rebuilt on every edge fetch; an entry is logged once an hour.
var omittedEntryLogged sync.Map // namespace + line -> time.Time

func omittedEntryLogDue(key string) bool {
	now := time.Now()
	if last, ok := omittedEntryLogged.Load(key); ok && now.Sub(last.(time.Time)) < time.Hour {
		return false
	}
	omittedEntryLogged.Store(key, now)
	return true
}

// updateNamespaceSyncStatus updates the sync status for a namespace in the database.
// When the recomputed checksum equals the stored one the configuration edges must
// hold has not changed, so nothing is written and no edge is marked pending. This
// keeps snapshot regeneration (edge fetches, no-op edits, governed metadata that
// is not gateway-visible) from churning sync status.
//
// A row that exists with an empty checksum was created by a push issued
// before any snapshot (models.MarkNamespacePushed); filling it in is the
// first computation, not a change, so edges are left alone and nothing is
// audited.
func (s *ControlServer) updateNamespaceSyncStatus(namespace, checksum, version string) error {
	namespace = models.CanonicalNamespace(namespace)

	var previous models.NamespaceSyncStatus
	previousErr := previous.GetByNamespace(s.db, namespace)
	if previousErr == nil && previous.ExpectedChecksum == checksum {
		logger.Log.Debug().
			Str("namespace", namespace).
			Str("checksum", checksum).
			Msg("Namespace snapshot unchanged; sync status left as is")
		return nil
	}
	firstFill := previousErr == nil && previous.ExpectedChecksum == ""

	status := &models.NamespaceSyncStatus{
		Namespace:        namespace,
		ExpectedChecksum: checksum,
		ConfigVersion:    version,
		LastConfigChange: time.Now(),
	}

	if err := status.Upsert(s.db); err != nil {
		return fmt.Errorf("failed to upsert namespace sync status: %w", err)
	}

	if firstFill {
		logger.Log.Debug().
			Str("namespace", namespace).
			Str("checksum", checksum).
			Msg("Recorded first namespace checksum on a row created by a push; edges left as is")
		return nil
	}

	// Log audit event for config change
	auditLog := &models.SyncAuditLog{
		EventType:     models.SyncEventConfigChanged,
		Namespace:     namespace,
		Checksum:      checksum,
		ConfigVersion: version,
		Details:       fmt.Sprintf("Configuration snapshot generated with checksum %s", checksum),
	}
	if err := auditLog.Create(s.db); err != nil {
		logger.Log.Warn().Err(err).Str("namespace", namespace).Msg("Failed to create sync audit log")
	}

	// Mark all active edges in this namespace as pending sync
	edgeInstance := &models.EdgeInstance{}
	if err := edgeInstance.MarkEdgesAsPendingInNamespace(s.db, namespace); err != nil {
		logger.Log.Warn().Err(err).Str("namespace", namespace).Msg("Failed to mark edges as pending sync")
	}

	logger.Log.Debug().
		Str("namespace", namespace).
		Str("checksum", checksum).
		Str("version", version).
		Msg("Updated namespace sync status")

	return nil
}

// edgeFIPSStatus is the FIPS 140-3 status an edge reports in its health
// metrics (pkg/fipsinfo), or nil when it reports none.
func edgeFIPSStatus(h *pb.HealthStatus) *fipsinfo.Status {
	if st, ok := fipsinfo.FromMetrics(h.GetMetrics()); ok {
		return &st
	}
	return nil
}

// encryptForMicrogateway encrypts a plaintext string using microgateway's expected AES-GCM format
func (s *ControlServer) encryptForMicrogateway(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}

	// The key is validated in NewControlServer; a server built without it
	// falls back to the environment.
	encryptionKey := s.encryptionKey
	if encryptionKey == "" {
		encryptionKey = os.Getenv("MICROGATEWAY_ENCRYPTION_KEY")
	}
	if encryptionKey == "" {
		return "", fmt.Errorf("MICROGATEWAY_ENCRYPTION_KEY environment variable is required but not set")
	}

	if len(encryptionKey) != 32 {
		return "", fmt.Errorf("MICROGATEWAY_ENCRYPTION_KEY must be exactly 32 characters long, got %d", len(encryptionKey))
	}

	// Create AES cipher
	block, err := aes.NewCipher([]byte(encryptionKey))
	if err != nil {
		return "", fmt.Errorf("failed to create AES cipher: %w", err)
	}

	// AES-GCM with a random nonce (cipher.NewGCMWithRandomNonce, the FIPS
	// 140-3 approved construction), prepended to the ciphertext: the layout
	// edges of every version decrypt. The same secret encrypts differently
	// each time, so the sync checksum is computed over a keyed digest of the
	// plaintext instead (snapshot_secret_digests.go), recorded here.
	gcm, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return "", fmt.Errorf("failed to create GCM: %w", err)
	}

	// Encrypt the plaintext; the output is nonce || ciphertext
	ciphertext := base64.StdEncoding.EncodeToString(gcm.Seal(nil, nil, []byte(plaintext), nil))

	digest, err := digestFor(encryptionKey, plaintext)
	if err != nil {
		return "", fmt.Errorf("failed to digest secret for the snapshot checksum: %w", err)
	}
	s.snapshotDigests.record(ciphertext, digest)

	return ciphertext, nil
}

// PushDelivery is the durable push coordinator (services/pushes.Coordinator),
// told about this replica's edge streams and the edges' reload reports.
type PushDelivery interface {
	StreamOpened(edgeID string)
	StreamClosed(edgeID, session string)
	HandleReloadResponse(*pb.ConfigurationReloadResponse)
}

// SetPushDelivery connects the push coordinator. The coordinator in turn
// uses the server's LocalStreams and SendReload.
func (s *ControlServer) SetPushDelivery(p PushDelivery) {
	s.edgeMutex.Lock()
	s.pushes = p
	s.edgeMutex.Unlock()
}

func (s *ControlServer) pushDelivery() PushDelivery {
	s.edgeMutex.RLock()
	defer s.edgeMutex.RUnlock()
	return s.pushes
}

// defaultPushReadyGrace is how long a stream that has not sent a heartbeat
// waits before it is given pushes anyway.
const defaultPushReadyGrace = 10 * time.Second

// pushReady reports whether pushes may be sent on this stream. An edge
// opens its stream while it is still starting up; up to v2.2 (and until
// this check existed) the microgateway set its reload handler only after
// its services were up, dropped a push that arrived before then, and the
// push waited for control's answer timeout (a minute) before it was sent
// again. So a stream gets pushes after its first heartbeat, which current
// edges send as soon as the stream is open (and they hold a push that
// arrives before the handler is set), or, for older edges whose first
// heartbeat comes a full interval later, once it has been open for the
// grace period. The caller holds s.edgeMutex.
func (s *ControlServer) pushReady(edge *EdgeInstanceConnection) bool {
	edge.mu.RLock()
	defer edge.mu.RUnlock()
	return edge.heartbeatSeen || time.Since(edge.openedAt) >= s.pushReadyGrace
}

// LocalStreams lists the edges with a live stream on this replica that are
// ready for pushes (see pushReady), with the stream's session.
func (s *ControlServer) LocalStreams() map[string]string {
	s.edgeMutex.RLock()
	defer s.edgeMutex.RUnlock()
	out := make(map[string]string, len(s.edgeConnections))
	for edgeID, edge := range s.edgeConnections {
		if edge.Stream != nil && edge.Stream.Context().Err() == nil && s.pushReady(edge) {
			out[edgeID] = edge.SessionID
		}
	}
	return out
}

// SendReload sends a push on the edge's stream, provided it is still the
// stream with the given session: a push must go out on the stream it was
// claimed for, or not at all.
func (s *ControlServer) SendReload(edgeID, session string, req *pb.ConfigurationReloadRequest) error {
	s.edgeMutex.RLock()
	edge, ok := s.edgeConnections[edgeID]
	var stream pb.ConfigurationSyncService_SubscribeToChangesServer
	var current string
	if ok {
		stream, current = edge.Stream, edge.SessionID
	}
	s.edgeMutex.RUnlock()

	switch {
	case !ok || stream == nil:
		return fmt.Errorf("%w: edge %s has no stream here", pushes.ErrNoStream, edgeID)
	case current != session:
		return fmt.Errorf("%w: edge %s reconnected (stream %s replaced %s)", pushes.ErrNoStream, edgeID, current, session)
	case stream.Context().Err() != nil:
		return fmt.Errorf("%w: edge %s stream is closed (%v)", pushes.ErrNoStream, edgeID, stream.Context().Err())
	}
	if err := stream.Send(&pb.ControlMessage{Message: &pb.ControlMessage_ReloadRequest{ReloadRequest: req}}); err != nil {
		return fmt.Errorf("send on edge %s stream: %w", edgeID, err)
	}
	logger.Log.Info().Str("edge_id", edgeID).Str("operation_id", req.OperationId).Str("stream_session", session).Msg("Configuration push sent to edge")
	return nil
}

// serialSendStream lets one goroutine at a time Send on an edge stream,
// which gRPC requires. A torn message could lose a push or its answer.
type serialSendStream struct {
	pb.ConfigurationSyncService_SubscribeToChangesServer
	mu sync.Mutex
}

func (s *serialSendStream) Send(msg *pb.ControlMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ConfigurationSyncService_SubscribeToChangesServer.Send(msg)
}

// isEdgeStreamActive checks if an edge's stream is still active
func (s *ControlServer) isEdgeStreamActive(edge *EdgeInstanceConnection) bool {
	if edge == nil || edge.Stream == nil {
		return false
	}

	// Check if the stream context is still active
	ctx := edge.Stream.Context()
	if ctx.Err() != nil {
		return false
	}

	// Check heartbeat age (consider stale if no heartbeat for 10 minutes)
	edge.mu.RLock()
	heartbeatAge := time.Since(edge.LastHeartbeat)
	edge.mu.RUnlock()

	if heartbeatAge > 10*time.Minute {
		logger.Log.Warn().
			Str("edge_id", edge.EdgeID).
			Dur("heartbeat_age", heartbeatAge).
			Msg("Edge heartbeat is stale")
		return false
	}

	return true
}

// startCleanupRoutine starts the periodic cleanup of stale connections
func (s *ControlServer) startCleanupRoutine() {
	s.cleanupTicker = time.NewTicker(2 * time.Minute) // Run cleanup every 2 minutes
	ticks := s.cleanupTicker.C
	// Ends with Stop: a stopped ticker never closes its channel.
	go safe.Loop("edge connection cleanup", s.stopping, func() {
		for {
			select {
			case <-s.stopping:
				return
			case <-ticks:
				s.cleanupStaleConnections()
				s.recheckWithheldFilters()
			}
		}
	})
	// Namespace slots: idle release and admission of waiting namespaces, as
	// often as the entitlements service asks (never in CE).
	go safe.Loop("namespace licence sweep", s.stopping, func() {
		for {
			interval := s.entitlementsService().SweepInterval()
			wait := interval
			if wait <= 0 {
				wait = time.Hour // nothing to do until the service changes
			}
			select {
			case <-s.stopping:
				return
			case <-s.entChanged:
			case <-time.After(wait):
				if interval > 0 {
					s.sweepNamespaces()
				}
			}
		}
	})
	logger.Log.Debug().Msg("Started edge connection cleanup routine")
}

// cleanupStaleConnections removes disconnected and stale edge connections
func (s *ControlServer) cleanupStaleConnections() {
	type closed struct{ edgeID, session string }
	var ended []closed
	defer func() {
		if p := s.pushDelivery(); p != nil {
			for _, e := range ended {
				p.StreamClosed(e.edgeID, e.session)
			}
		}
	}()

	s.edgeMutex.Lock()
	defer s.edgeMutex.Unlock()

	var toRemove []string
	for edgeID, edge := range s.edgeConnections {
		if !s.isEdgeStreamActive(edge) {
			edge.mu.RLock()
			lastHeartbeat := edge.LastHeartbeat
			edge.mu.RUnlock()

			logger.Log.Info().
				Str("edge_id", edgeID).
				Str("status", edge.Status).
				Time("last_heartbeat", lastHeartbeat).
				Msg("Removing stale edge connection")

			// Only if this stream is still the edge's current one.
			if _, err := models.ReleaseEdgeStream(s.db, edgeID, edge.SessionID); err != nil {
				logger.Log.Warn().Err(err).Str("edge_id", edgeID).Msg("Failed to record the end of a stale edge stream")
			}

			toRemove = append(toRemove, edgeID)
			ended = append(ended, closed{edgeID, edge.SessionID})
		}
	}

	for _, edgeID := range toRemove {
		delete(s.edgeConnections, edgeID)
	}

	if len(toRemove) > 0 {
		logger.Log.Info().Int("removed_count", len(toRemove)).Msg("Cleaned up stale edge connections")
	}
}

// Config change event topics (defined locally to avoid import cycle with services package)
// Note: Only objects included in the microgateway ConfigurationSnapshot trigger sync.
// Users and Groups are AI Studio-only and don't affect edge sync. Tools are in
// the snapshot (edges serve /tools/{slug} and its MCP endpoint), so a tool edit
// such as flipping an access-method switch has to mark edges as pending.
const (
	topicLLMCreated         = "system.llm.created"
	topicLLMUpdated         = "system.llm.updated"
	topicLLMDeleted         = "system.llm.deleted"
	topicAppCreated         = "system.app.created"
	topicAppUpdated         = "system.app.updated"
	topicAppDeleted         = "system.app.deleted"
	topicFilterCreated      = "system.filter.created"
	topicFilterUpdated      = "system.filter.updated"
	topicFilterDeleted      = "system.filter.deleted"
	topicPluginCreated      = "system.plugin.created"
	topicPluginUpdated      = "system.plugin.updated"
	topicPluginDeleted      = "system.plugin.deleted"
	topicModelPriceCreated  = "system.model_price.created"
	topicModelPriceUpdated  = "system.model_price.updated"
	topicModelPriceDeleted  = "system.model_price.deleted"
	topicModelRouterCreated = "system.model_router.created"
	topicModelRouterUpdated = "system.model_router.updated"
	topicModelRouterDeleted = "system.model_router.deleted"
	topicSemanticRouterCreated = "system.semantic_router.created"
	topicSemanticRouterUpdated = "system.semantic_router.updated"
	topicSemanticRouterDeleted = "system.semantic_router.deleted"
	topicToolCreated        = "system.tool.created"
	topicToolUpdated        = "system.tool.updated"
	topicToolDeleted        = "system.tool.deleted"

	// Embedders are flattened into the datasources (and semantic routers)
	// that use them, so an embedder edit changes the snapshot.
	topicEmbedderCreated = "system.embedder.created"
	topicEmbedderUpdated = "system.embedder.updated"
	topicEmbedderDeleted = "system.embedder.deleted"

	// Governed metadata (Enterprise): gateway-visible fields are part of the snapshot.
	topicGovernedMetadataUpdated = "system.governed_metadata.updated"
	topicGovernedMetadataDeleted = "system.governed_metadata.deleted"

	// Secrets: referenced values (LLM keys, plugin config secrets) travel
	// in the snapshot, so a secret change can change it.
	topicSecretCreated = "system.secret.created"
	topicSecretUpdated = "system.secret.updated"
	topicSecretDeleted = "system.secret.deleted"

	// Trusted prompt templates: an App's approved templates are in the
	// snapshot and its checksum.
	topicPromptTemplatesChanged = "system.app.prompt_templates.changed"

	// Guardrail exceptions: an App's approved exceptions are in the
	// snapshot and its checksum.
	topicGuardrailExceptionsChanged = "system.app.guardrail_exceptions.changed"

	// Rate-limit settings: a namespace's counter storage settings are in
	// the snapshot (LLM rate-limit rules change with system.llm.updated).
	topicRateLimitSettingsChanged = "system.rate_limit_settings.changed"

	// Projects settings: require_project and personal_keys_enabled are in
	// the snapshot while one is on (snapshot_projects.go).
	topicProjectSettingsChanged = "system.project_settings.changed"

	// Context ledger settings: the ledger is in the snapshot while it is on
	// (snapshot_context_ledger.go).
	topicLedgerSettingsChanged = services.TopicLedgerSettingsChanged

	// Agent types: how the custom ones are recognised is in the snapshot
	// (snapshot_agent_types.go).
	topicAgentTypesChanged = services.TopicAgentTypesChanged

	// Token authentication: issuers, settings and endpoint token auth are
	// in the snapshot.
	topicTokenAuthChanged = "system.token_auth.changed"

	// The token binding table is not in the snapshot: each replica pushes
	// it to the edges it holds (token_bindings.go).
	topicTokenBindingsChanged = "system.token_bindings.changed"
	// A token subject was linked to a user or unlinked (services.TopicTokenUserLinksChanged).
	topicTokenUserLinksChanged = "system.token_user_links.changed"

	// Users: disabling or deleting an App's owner revokes its bindings.
	topicUserUpdated = "system.user.updated"
	topicUserDeleted = "system.user.deleted"
	// An App's credential was activated (system.app.approved).
	topicAppApproved = "system.app.approved"
)

// tokenBindingTopics are the events after which the token binding tables
// are pushed: a binding changed, or something its liveness depends on (the
// App: activated, deactivated, deleted, moved to another namespace; its
// credential; its owner; the issuer). Each reaches every replica (system.*
// topics and credential.changed are relayed).
var tokenBindingTopics = []string{
	topicTokenBindingsChanged,
	// The token user links (TAS-84 znqr.27) depend on the links and on the
	// users' member Apps: a user joining a project (a member App created)
	// reaches edges within the push.
	topicTokenUserLinksChanged,
	topicAppCreated, topicAppUpdated, topicAppDeleted, topicAppApproved,
	eventbridge.CredentialChangedTopic,
	topicUserUpdated, topicUserDeleted,
	topicTokenAuthChanged,
}

// userLinksTopics are the events after which only the token user links are
// read again and pushed (userLinksChanged): the links carry each user's
// entitlements (TAS-84 znqr.25), so a group, its members or catalogues, or
// a catalogue's contents changing reaches edges within the push. No table
// depends on them. TopicEntitlementsChanged is subscribed to on its own
// (entitlementsRecheck). The entitlements are narrowed to the resources
// each namespace serves (services.NamespaceServedResources), so a resource
// created, moved to another namespace or deleted is one too.
var userLinksTopics = []string{
	services.TopicGroupCreated, services.TopicGroupUpdated, services.TopicGroupDeleted,
	topicLLMCreated, topicLLMUpdated, topicLLMDeleted,
	topicToolCreated, topicToolUpdated, topicToolDeleted,
	services.TopicDatasourceCreated, services.TopicDatasourceUpdated, services.TopicDatasourceDeleted,
	topicModelRouterCreated, topicModelRouterUpdated, topicModelRouterDeleted,
	topicSemanticRouterCreated, topicSemanticRouterUpdated, topicSemanticRouterDeleted,
}

// entitlementsRechecks are when, after the last TopicEntitlementsChanged of
// a burst, the token binding tables are read and pushed again: the event is
// published when the statement runs, which inside a transaction is before
// the commit, so the first push may read the tables as they were. A push
// that finds nothing changed sends nothing. A change that commits later
// than the last recheck reaches the edges within the cache's max age
// (tokenBindingsCacheMaxAge) and the next heartbeat: 55 s at most.
var entitlementsRechecks = []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second}

// entitlementsRecheck is the first recheck.
var entitlementsRecheck = entitlementsRechecks[0]

// subscribeToConfigChanges sets up event subscriptions for configuration changes.
// When any relevant config change occurs, checksums are recomputed for all namespaces.
func (s *ControlServer) subscribeToConfigChanges() {
	if s.eventBus == nil {
		logger.Log.Warn().Msg("Event bus not available, config change subscriptions not set up")
		return
	}

	configTopics := []string{
		topicLLMCreated, topicLLMUpdated, topicLLMDeleted,
		topicAppCreated, topicAppUpdated, topicAppDeleted,
		topicFilterCreated, topicFilterUpdated, topicFilterDeleted,
		topicPluginCreated, topicPluginUpdated, topicPluginDeleted,
		topicModelPriceCreated, topicModelPriceUpdated, topicModelPriceDeleted,
		topicModelRouterCreated, topicModelRouterUpdated, topicModelRouterDeleted,
		topicSemanticRouterCreated, topicSemanticRouterUpdated, topicSemanticRouterDeleted,
		topicToolCreated, topicToolUpdated, topicToolDeleted,
		topicEmbedderCreated, topicEmbedderUpdated, topicEmbedderDeleted,
		topicGovernedMetadataUpdated, topicGovernedMetadataDeleted,
		topicSecretCreated, topicSecretUpdated, topicSecretDeleted,
		topicPromptTemplatesChanged,
		topicGuardrailExceptionsChanged,
		topicRateLimitSettingsChanged,
		topicTokenAuthChanged,
		topicProjectSettingsChanged,
		topicLedgerSettingsChanged,
		topicAgentTypesChanged,
	}

	for _, topic := range configTopics {
		topic := topic // Capture for closure
		s.eventBus.Subscribe(topic, func(event eventbridge.Event) {
			// The replica that made the change recomputes every namespace
			// from the database; relayed copies of its event need not.
			if event.RelayedFrom != "" {
				return
			}
			s.configChanged(topic, event)
		})
	}

	// Every replica, relayed copies included, pushes the binding table to
	// the edges it holds: when a binding changes, and when anything a
	// binding's liveness depends on does (liveTokenBindings), so a revoked
	// client stops within the push debounce, like a revoked App key.
	for _, topic := range tokenBindingTopics {
		s.eventBus.Subscribe(topic, func(eventbridge.Event) { s.tokenBindingsChanged() })
	}
	for _, topic := range userLinksTopics {
		s.eventBus.Subscribe(topic, func(eventbridge.Event) { s.userLinksChanged() })
	}
	s.eventBus.Subscribe(services.TopicEntitlementsChanged, func(eventbridge.Event) { s.entitlementsChanged() })

	logger.Log.Info().Int("topic_count", len(configTopics)).Msg("Subscribed to configuration change events for sync status tracking")
}

// onConfigurationChanged handles configuration change events by recomputing
// checksums for all namespaces and marking affected edges as pending.
func (s *ControlServer) onConfigurationChanged(topic string, event eventbridge.Event) {
	s.configCoalesce.recomputes.Add(1)
	defer s.configCoalesce.finished.Add(1)
	logger.Log.Info().
		Str("topic", topic).
		Str("event_id", event.ID).
		Msg("Configuration changed, recomputing namespace checksums")

	// Every namespace the database knows about, not just those with edges on
	// this replica: other replicas hold streams too, and an edge that is
	// offline now must see the drift when it comes back.
	namespaces := s.namespacesToRecompute()

	for _, namespace := range namespaces {
		// Recompute the snapshot and checksum for this namespace. This updates
		// NamespaceSyncStatus and marks edges pending only when the checksum
		// actually changed (see updateNamespaceSyncStatus), so changes that do not
		// alter the snapshot (a description edit, governed metadata that is not
		// gateway-visible) never churn edges.
		snapshot, err := s.checksummedSnapshot(namespace)
		if err != nil {
			logger.Log.Error().Err(err).Str("namespace", namespace).Msg("Failed to recompute snapshot on config change")
			continue
		}

		logger.Log.Info().
			Str("namespace", namespace).
			Str("checksum", snapshot.Checksum).
			Str("version", snapshot.Version).
			Msg("Recomputed namespace checksum after config change")
	}
}

// namespacesToRecompute returns every licensed namespace an edge is
// registered in or a sync status is kept for, in canonical spelling, plus
// "default". It reads the database, so the answer is the same on every
// replica.
func (s *ControlServer) namespacesToRecompute() []string {
	set := map[string]bool{models.CanonicalNamespace("default"): true}
	var fromEdges, fromStatus []string
	if err := s.db.Model(&models.EdgeInstance{}).Distinct("namespace").Pluck("namespace", &fromEdges).Error; err != nil {
		logger.Log.Warn().Err(err).Msg("Failed to list edge namespaces for checksum recompute")
	}
	if err := s.db.Model(&models.NamespaceSyncStatus{}).Distinct("namespace").Pluck("namespace", &fromStatus).Error; err != nil {
		logger.Log.Warn().Err(err).Msg("Failed to list namespace sync statuses for checksum recompute")
	}
	ent := s.entitlementsService()
	for _, ns := range append(fromEdges, fromStatus...) {
		// Unlicensed namespaces get no snapshot, so none is computed.
		if ns := models.CanonicalNamespace(ns); !set[ns] && ent.IsNamespaceLicensed(s.db, ns) {
			set[ns] = true
		}
	}
	namespaces := make([]string, 0, len(set))
	for ns := range set {
		namespaces = append(namespaces, ns)
	}
	sort.Strings(namespaces)
	return namespaces
}

// shouldIncludeAppInResponse checks if an App should be included in the token validation
// response for pull-on-miss sync. Returns true if:
// - App has global namespace (empty string) - syncs to all edges
// - App's namespace matches the requesting edge's namespace
func (s *ControlServer) shouldIncludeAppInResponse(appNamespace, edgeNamespace string) bool {
	return models.ServedInNamespace(appNamespace, edgeNamespace)
}

// appModelRouterIDs lists the Model Routers an App was granted.
func appModelRouterIDs(app *models.App) []uint32 {
	ids := make([]uint32, len(app.ModelRouters))
	for i, r := range app.ModelRouters {
		ids[i] = uint32(r.ID)
	}
	return ids
}

// appSemanticRouterIDs lists the Semantic Routers an App was granted.
func appSemanticRouterIDs(app *models.App) []uint32 {
	ids := make([]uint32, len(app.SemanticRouters))
	for i, r := range app.SemanticRouters {
		ids[i] = uint32(r.ID)
	}
	return ids
}

// currentGuardrailCapability is AppConfig.current_guardrail_capability: never
// empty, which would say that this control plane does not know it.
func currentGuardrailCapability(app *models.App) string {
	return string(guardrails.Capability(app.GuardrailCapability).Effective())
}

// convertAppToProto converts a models.App to a pb.AppConfig for pull-on-miss sync.
// Note: CurrentPeriodUsage is set to 0 - the edge tracks budget locally via analytics.
// It fails if the App has a budget and the caller has not read its mode
// (models.ReadAppBudgetModes). The App's grants must be loaded: its guardrail
// capability is read again after them here, unless the caller did so
// (models.SettleAppGuardrailCapabilities).
func (s *ControlServer) convertAppToProto(app *models.App) (*pb.AppConfig, error) {
	monthlyBudget, err := configuredApp(app)
	if err != nil {
		return nil, err
	}
	if !app.GuardrailCapabilitySettled {
		models.SettleAppGuardrailCapabilities(s.db, app)
	}

	// Get associated LLM IDs
	llmIDs := make([]uint32, len(app.LLMs))
	for i, llm := range app.LLMs {
		llmIDs[i] = uint32(llm.ID)
	}

	// Get associated Tool IDs
	toolIDs := make([]uint32, len(app.Tools))
	for i, tool := range app.Tools {
		toolIDs[i] = uint32(tool.ID)
	}

	// Get associated Datasource IDs
	datasourceIDs := make([]uint32, len(app.Datasources))
	for i, ds := range app.Datasources {
		datasourceIDs[i] = uint32(ds.ID)
	}


	// Serialize metadata to JSON string
	var metadataJSON string
	if app.Metadata != nil {
		if metadataBytes, err := json.Marshal(app.Metadata); err == nil {
			metadataJSON = string(metadataBytes)
		}
	}

	// Format budget start date if available
	budgetStartDate := ""
	if app.BudgetStartDate != nil {
		budgetStartDate = app.BudgetStartDate.Format(time.RFC3339)
	}

	// Note: CurrentPeriodUsage is intentionally set to 0 for pull-on-miss sync.
	// The edge gateway maintains its own budget tracking via local analytics.
	// Setting it to 0 here avoids an expensive SUM(cost) query on llm_chat_records
	// for every token validation, and prevents overwriting the edge's local budget data.

	out := &pb.AppConfig{
		Id:                 uint32(app.ID),
		Name:               app.Name,
		Description:        app.Description,
		OwnerEmail:         "", // AI Studio doesn't have owner email field yet
		IsActive:           edgeAppActive(app),
		MonthlyBudget:      monthlyBudget,
		BudgetStartDate:    budgetStartDate,
		BudgetPeriod:       app.BudgetPeriod,
		Metadata:           metadataJSON,
		Namespace:          app.Namespace,
		UserId:             uint32(app.OwnerUserID()), // Owner user ID: none for an App its project owns (models.App.OwnerUserID)
		Kind:               app.Kind,
		LlmIds:             llmIDs,
		ToolIds:            toolIDs,
		DatasourceIds:      datasourceIDs,
		ModelRouterIds:     appModelRouterIDs(app),
		SemanticRouterIds:  appSemanticRouterIDs(app),
		CurrentPeriodUsage: 0, // Intentionally 0 - edge tracks budget locally
		Tracing:            app.Tracing.EdgeJSON(),
		CreatedAt:          timestamppb.New(app.CreatedAt),
		UpdatedAt:          timestamppb.New(app.UpdatedAt),
		// Its bindings come with the token binding table.
		Agent: agentAppConfig(app),

		CurrentGuardrailCapability: currentGuardrailCapability(app),
	}
	s.setAppProject(out, app)
	return out, nil
}

// SetGovernedMetadataReader wires the governed metadata service so gateway-visible
// fields are included in configuration snapshots. Safe to leave unset (CE).
func (s *ControlServer) SetGovernedMetadataReader(reader governed_metadata.SnapshotReader) {
	s.governedMetadata = reader
}

// loadGovernedMetadata batch-loads all governed metadata records for an object type.
// Returns nil when no reader is configured or the lookup fails.
func (s *ControlServer) loadGovernedMetadata(objectType string) map[string]*models.ObjectMetadata {
	if s.governedMetadata == nil {
		return nil
	}
	recs, err := s.governedMetadata.ListObjectMetadata(objectType, nil)
	if err != nil {
		logger.Log.Warn().Err(err).Str("object_type", objectType).Msg("Failed to load governed metadata for snapshot")
		return nil
	}
	return recs
}

// governedMetadataJSON serialises the gateway-visible governed metadata for one object.
// Returns "" when there is nothing to send so CE snapshots are byte-identical.
func (s *ControlServer) governedMetadataJSON(objectType string, rec *models.ObjectMetadata) string {
	if s.governedMetadata == nil || rec == nil {
		return ""
	}
	values := s.governedMetadata.VisibleValues(objectType, rec, governed_metadata.VisibilityGateway)
	if len(values) == 0 {
		return ""
	}
	data, err := json.Marshal(values)
	if err != nil {
		return ""
	}
	return string(data)
}

// edgeInteractionType is the interaction type of a chat record ingested from
// an edge: proxy, or the type of one of the edge's own calls (a guardrail's
// judge, the ledger's classifier), which it records with no App. Edge values
// are untrusted, so nothing else is kept.
func edgeInteractionType(t string) models.InteractionType {
	if own := models.InteractionType(t); own.OwnCall() {
		return own
	}
	return models.ProxyInteraction
}
