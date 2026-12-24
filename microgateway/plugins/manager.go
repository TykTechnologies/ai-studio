// plugins/manager.go
package plugins

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/plugins"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/classify"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/interfaces"
	"github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/sdk"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/ociplugins"
	"github.com/TykTechnologies/midsommar/v2/pkg/pluginenv"
	"github.com/TykTechnologies/midsommar/v2/pkg/pluginlimits"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services/plugin_security"
	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin"
	"github.com/rs/zerolog/log"
	"golang.org/x/sync/singleflight"
	"google.golang.org/protobuf/proto"
)

// PluginServiceInterface defines minimal interface needed by plugin manager
// This avoids circular dependency with services package
type PluginServiceInterface interface {
	GetPlugin(id uint) (PluginData, error)
	GetPluginsByLLMID(llmID uint) ([]PluginData, error)
	GetPluginsForLLM(llmID uint) ([]PluginData, error)
	GetAllPlugins() ([]PluginData, error)
	GetAllLLMIDs() ([]uint, error)                     // Get all LLM IDs for pre-warming plugins
	GetAllActiveGatewayPlugins() ([]PluginData, error) // Get all plugins that should run on a gateway (LLM-associated + standalone endpoint)
	// GetAuthPluginsForEndpoint returns the auth plugins attached to a
	// datasource, tool, router or custom-endpoint plugin, in execution order.
	GetAuthPluginsForEndpoint(endpointType string, endpointID uint) ([]PluginData, error)
}

// PluginData represents plugin data from database (minimal interface)
type PluginData struct {
	ID        uint
	Name      string
	HookType  string
	HookTypes []string // All hook types this plugin supports
	Command   string
	Config    []byte // JSON-encoded config (matches database.JSON from database)
	Checksum  string
	IsActive  bool
	// AllowInternalHost is the hub's "Allow internal host" switch for the
	// plugin: its own hosts (OCI registry, grpc:// host) may be internal.
	AllowInternalHost bool
}

// exemption is the plugin's "Allow internal host" exemption.
func (pd *PluginData) exemption() netguard.Exemption {
	return netguard.CommandExemption(pd.AllowInternalHost, pd.Command)
}

// SupportsHookType checks if plugin data supports a specific hook type
func (pd *PluginData) SupportsHookType(hookType string) bool {
	// Check primary hook
	if pd.HookType == hookType {
		return true
	}
	// Check additional hooks
	for _, ht := range pd.HookTypes {
		if ht == hookType {
			return true
		}
	}
	return false
}

// HasAnySupportedGatewayHook returns true if this plugin declares at least one
// hook type that the microgateway supports. Plugins that only declare Studio-only
// hooks (studio_ui, agent, object_hooks) return false.
func (pd *PluginData) HasAnySupportedGatewayHook() bool {
	if interfaces.IsSupportedGatewayHookType(pd.HookType) {
		return true
	}
	for _, ht := range pd.HookTypes {
		if interfaces.IsSupportedGatewayHookType(ht) {
			return true
		}
	}
	return false
}

// LoadedPlugin represents a loaded plugin instance
type LoadedPlugin struct {
	ID         uint
	Name       string
	HookType   interfaces.HookType
	Client     *plugin.Client
	GRPCClient pb.PluginServiceClient
	Config     map[string]interface{}
	RawConfig  []byte
	Checksum   string
	// Command is the command the plugin was loaded from (a file path, a
	// grpc:// address or an OCI reference with its digest). A change reloads
	// it (ReconcilePlugins): the old process must not go on serving after
	// its binary was replaced in AI Studio.
	Command string
	// AllowInternalHost is the switch the plugin was loaded with; a change
	// reloads it (ReconcilePlugins), so turning it off refuses an internal
	// host instead of keeping the connection.
	AllowInternalHost bool
	IsHealthy         bool
	IsGlobal          bool                            // True for global plugins (vs per-LLM plugins)
	BuiltinPlugin     interfaces.DataCollectionPlugin // For built-in plugins
	// SupersededByBuiltin marks a plugin whose function the gateway now
	// has built in (the Rate Limiter, see supersededPluginIDs): it stays
	// loaded, but GetPluginsForLLM never returns it, so its hooks never run.
	SupersededByBuiltin bool
}

// GlobalPlugin represents a global data collection plugin instance
type GlobalPlugin struct {
	Config       DataCollectionPluginConfig
	Client       *plugin.Client
	GRPCClient   pb.PluginServiceClient
	LoadedPlugin *LoadedPlugin
	IsHealthy    bool
}

// PluginStatus represents the current status of a plugin
type PluginStatus string

const (
	PluginStatusReady   PluginStatus = "ready"
	PluginStatusLoading PluginStatus = "loading"
	PluginStatusFailed  PluginStatus = "failed"
	PluginStatusUnknown PluginStatus = "unknown"
)

// PluginHealthStatus tracks the health and readiness of a plugin
type PluginHealthStatus struct {
	ID           uint          `json:"id"`
	Name         string        `json:"name"`
	Command      string        `json:"command"`
	HookType     string        `json:"hook_type"`
	Status       PluginStatus  `json:"status"`
	LastAttempt  time.Time     `json:"last_attempt"`
	ErrorMessage string        `json:"error_message,omitempty"`
	IsOCI        bool          `json:"is_oci"`
	IsCached     bool          `json:"is_cached,omitempty"` // For OCI plugins
	LoadTime     time.Duration `json:"load_time,omitempty"` // Time to load/pre-warm
}

// EndpointRoute stores the mapping from an HTTP route to a specific plugin endpoint
type EndpointRoute struct {
	PluginID       uint
	PluginName     string
	PluginSlug     string   // URL slug used in /plugins/{slug}/ (from config["slug"])
	Path           string   // Registration path pattern (e.g., "/*", "/.well-known/openid-configuration")
	Methods        []string // Allowed HTTP methods
	RequireAuth    bool
	StreamResponse bool
	Description    string
	Metadata       map[string]string
}

// PluginManager manages the lifecycle of plugins
type PluginManager struct {
	// mu guards the maps below. Every read and write of loadedPlugins,
	// llmPluginMap, pluginClients and reattachConfigs holds it, also now that
	// loads and unloads no longer hold it across their slow steps: they take
	// it for each map access and release it before any I/O.
	mu              sync.RWMutex
	loadedPlugins   map[uint]*LoadedPlugin          // Plugin ID -> loaded plugin
	llmPluginMap    map[uint][]uint                 // LLM ID -> Plugin IDs (ordered)
	pluginClients   map[uint]*plugin.Client         // Plugin ID -> go-plugin client
	reattachConfigs map[uint]*plugin.ReattachConfig // For reconnection
	service         PluginServiceInterface          // Database service
	handshakeConfig plugin.HandshakeConfig
	pluginMap       map[string]plugin.Plugin

	// Global data collection plugins
	globalDataPlugins       map[string]*GlobalPlugin // Plugin name -> global plugin
	dataCollectionHookTypes map[string][]string      // Plugin name -> hook types it handles

	// OCI plugin support
	ociClient *ociplugins.OCIPluginClient // OCI plugin client for fetching

	// sourcePolicy limits the plugin deployment types this gateway runs
	// (PLUGINS_ALLOWED_SOURCES), whoever configured the plugin. The zero
	// value allows all. Its own lock: createPluginClient runs under mu.
	sourcePolicyMu sync.RWMutex
	sourcePolicy   plugin_security.SourcePolicy
	// grpcHostValidator applies this gateway's internal-network rule to
	// grpc:// plugin hosts at load time (guarded by sourcePolicyMu).
	grpcHostValidator GRPCHostValidator

	// Plugin health tracking
	pluginHealth         map[uint]*PluginHealthStatus // Plugin ID -> health status
	preWarmingInProgress map[uint]bool                // Plugin ID -> pre-warming status

	// Built-in plugin support
	edgeClient interface{} // Edge client for built-in plugins (interface to avoid import cycle)

	// Service broker for bidirectional plugin communication
	managementServer interface{} // MicrogatewayManagementServiceServer (interface to avoid import cycle)
	eventServer      interface{} // PluginEventServiceServer for plugin pub/sub (interface to avoid import cycle)

	// Session management for long-lived broker connections
	pluginSessions map[uint]*pluginSession // Plugin ID -> its running session loop

	// agentTraceCapture is set when the Enterprise edge enabled agent tracing
	// capture; an analytics pulse plugin loaded later is enabled with it too.
	agentTraceCapture *plugins.CaptureSettings

	// Custom endpoint routing
	endpointRoutes  map[string]*EndpointRoute // "METHOD:pluginName/subpath" -> route
	pluginEndpoints map[uint][]*EndpointRoute // Plugin ID -> registered routes (for cleanup)

	// Serializes concurrent ReconcilePlugins calls
	reconcileMu sync.Mutex

	// loadFailures remembers each plugin's last failed load for
	// loadRetryInterval (PluginLoadRetryInterval when zero), so requests that
	// need the plugin are refused without a new attempt each (see
	// load_failures.go). Its own lock: failures are recorded and read while
	// mu is held and while it is not.
	loadFailuresMu    sync.RWMutex
	loadFailures      map[uint]*loadFailure
	loadRetryInterval time.Duration
	// requestLoads shares one load attempt between the concurrent requests
	// that need the same plugin.
	requestLoads singleflight.Group
	// loadWaitTimeout bounds how long a request waits for a load it needs
	// (pluginLoadWaitTimeout when zero).
	loadWaitTimeout time.Duration

	// pluginLoadLocks serializes the loads and unloads of one plugin. mu is
	// not held across a load's slow steps (OCI fetch, process start, connect
	// to a grpc:// host, Initialize) or an unload's RPCs, so those only make
	// the callers that need that plugin wait. Lock order: a plugin's load
	// lock, then mu; never take a load lock while holding mu.
	pluginLoadLocks keyedMutex

	// shutDown is set by Shutdown (guarded by mu). Loads no longer hold mu
	// while they start a plugin, so one may finish after Shutdown stopped the
	// others; it stops its own process instead of storing it.
	shutDown bool

	// grpcClientAddrs holds, per grpc:// plugin client, the address that
	// createPluginClient resolved and checked, for connectWithRetry to probe
	// (*plugin.Client -> net.Addr).
	grpcClientAddrs sync.Map
}

// keyedMutex is one mutex per plugin ID.
type keyedMutex struct {
	mu    sync.Mutex
	locks map[uint]*sync.Mutex
}

// lock locks the ID's mutex and returns its unlock.
func (k *keyedMutex) lock(id uint) (unlock func()) {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = make(map[uint]*sync.Mutex)
	}
	m, ok := k.locks[id]
	if !ok {
		m = &sync.Mutex{}
		k.locks[id] = m
	}
	k.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// HandshakeConfig is used to do a basic handshake between
// a plugin and host. If the handshake fails, a user friendly error is shown.
// Updated to use unified AI_STUDIO_PLUGIN handshake for polyglot plugin support
var HandshakeConfig = plugin.HandshakeConfig{
	ProtocolVersion:  1,
	MagicCookieKey:   "AI_STUDIO_PLUGIN",
	MagicCookieValue: "v1",
}

// pluginLogger creates an hclog logger for go-plugin
// Using Debug level to see plugin output including OnSessionReady and event subscription logs
func pluginLogger() hclog.Logger {
	return hclog.New(&hclog.LoggerOptions{
		Name:   "plugin",
		Level:  hclog.Debug, // Show Debug level to see plugin logs
		Output: os.Stderr,   // Output to stderr so we can see plugin logs
	})
}

// NewPluginManager creates a new plugin manager instance
func NewPluginManager(pluginService PluginServiceInterface) *PluginManager {
	return &PluginManager{
		loadedPlugins:   make(map[uint]*LoadedPlugin),
		llmPluginMap:    make(map[uint][]uint),
		pluginClients:   make(map[uint]*plugin.Client),
		reattachConfigs: make(map[uint]*plugin.ReattachConfig),
		service:         pluginService,
		handshakeConfig: HandshakeConfig,
		pluginMap: map[string]plugin.Plugin{
			"plugin": &PluginGRPC{},
		},
		globalDataPlugins:       make(map[string]*GlobalPlugin),
		dataCollectionHookTypes: make(map[string][]string),
		ociClient:               nil, // Will be initialized when needed
		pluginHealth:            make(map[uint]*PluginHealthStatus),
		preWarmingInProgress:    make(map[uint]bool),
		pluginSessions:          make(map[uint]*pluginSession),
		endpointRoutes:          make(map[string]*EndpointRoute),
		pluginEndpoints:         make(map[uint][]*EndpointRoute),
	}
}

// NewPluginManagerWithOCI creates a new plugin manager with OCI support. The
// security service verifies OCI plugin signatures and is required: an OCI
// client without one refuses every plugin when signatures are required.
func NewPluginManagerWithOCI(pluginService PluginServiceInterface, ociConfig *ociplugins.OCIConfig, securityService ociplugins.SecurityService) (*PluginManager, error) {
	pm := NewPluginManager(pluginService)

	if ociConfig != nil {
		if securityService == nil {
			return nil, fmt.Errorf("an OCI plugin manager needs a plugin security service")
		}
		// Initialize OCI client
		ociClient, err := ociplugins.NewOCIPluginClient(ociConfig)
		if err != nil {
			return nil, fmt.Errorf("failed to create OCI plugin client: %w", err)
		}
		ociClient.SetSecurityService(securityService)
		pm.ociClient = ociClient
	}

	return pm, nil
}

// SetSourcePolicy sets the plugin source policy (PLUGINS_ALLOWED_SOURCES)
// this gateway enforces at load time and for OCI pre-fetches.
func (pm *PluginManager) SetSourcePolicy(policy plugin_security.SourcePolicy) {
	pm.sourcePolicyMu.Lock()
	defer pm.sourcePolicyMu.Unlock()
	pm.sourcePolicy = policy
}

// SourcePolicy returns the plugin source policy this gateway enforces.
func (pm *PluginManager) SourcePolicy() plugin_security.SourcePolicy {
	pm.sourcePolicyMu.RLock()
	defer pm.sourcePolicyMu.RUnlock()
	return pm.sourcePolicy
}

// SetSecurityService sets the enterprise security service for OCI signature
// verification, and for gRPC host checks when it provides them.
func (pm *PluginManager) SetSecurityService(securityService ociplugins.SecurityService) {
	if validator, ok := securityService.(GRPCHostValidator); ok {
		pm.SetGRPCHostValidator(validator)
	}

	pm.mu.Lock()
	defer pm.mu.Unlock()

	if pm.ociClient != nil {
		pm.ociClient.SetSecurityService(securityService)
	}
}

// GRPCHostValidator decides whether a grpc:// plugin host may be dialled
// (plugin_security.Service implements it).
type GRPCHostValidator interface {
	ValidateGRPCHost(host string) error
}

// SetGRPCHostValidator sets the internal-network rule for grpc:// plugin
// hosts at load time.
func (pm *PluginManager) SetGRPCHostValidator(validator GRPCHostValidator) {
	pm.sourcePolicyMu.Lock()
	defer pm.sourcePolicyMu.Unlock()
	pm.grpcHostValidator = validator
}

// grpcHostValidatorOrDefault returns the configured validator, else the
// Community Edition's internal-network rule, so a manager built without one
// still refuses internal hosts.
func (pm *PluginManager) grpcHostValidatorOrDefault() GRPCHostValidator {
	pm.sourcePolicyMu.RLock()
	validator := pm.grpcHostValidator
	pm.sourcePolicyMu.RUnlock()
	if validator != nil {
		return validator
	}
	return defaultGRPCHostValidator{}
}

// defaultGRPCHostValidator applies the plugin host rule
// (netguard.CheckPluginHost). It does not go through
// plugin_security.NewService, which needs the enterprise factory registered
// in an enterprise build.
type defaultGRPCHostValidator struct{}

func (defaultGRPCHostValidator) ValidateGRPCHost(host string) error {
	return netguard.CheckPluginHost(host)
}

// checkGRPCHost applies the internal-network rule to a grpc:// plugin's host
// and to the address it resolved to, from this gateway's network position:
// the hub checked the host from its own, and a name can resolve differently
// here (split-horizon DNS) or have reached the gateway without the hub's API.
func (pm *PluginManager) checkGRPCHost(command string, addr net.Addr, exempt netguard.Exemption) error {
	validator := pm.grpcHostValidatorOrDefault()
	host, _, err := net.SplitHostPort(strings.TrimPrefix(command, "grpc://"))
	if err != nil {
		return fmt.Errorf("invalid gRPC address in %q: %w", command, err)
	}
	// A host named in LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS may resolve
	// internally: the operator said so for this name.
	// The plugin's own "Allow internal host" switch exempts its host too.
	if netguard.PluginHostExempt(host) || exempt.Has(host) {
		return nil
	}
	if err := validator.ValidateGRPCHost(host); err != nil {
		return fmt.Errorf("gRPC plugin host %q refused (an administrator can switch on Allow internal host for this plugin in AI Studio, add the host to %s, or set %s=true to allow every internal host): %w", host, netguard.EnvAllowedInternalHosts, netguard.EnvAllowInternal, err)
	}
	if tcpAddr, ok := addr.(*net.TCPAddr); ok && tcpAddr.IP.String() != host {
		if err := validator.ValidateGRPCHost(tcpAddr.IP.String()); err != nil {
			return fmt.Errorf("gRPC plugin host %q resolves to a refused address (add it to %s, or set %s=true to allow every internal host): %w", host, netguard.EnvAllowedInternalHosts, netguard.EnvAllowInternal, err)
		}
	}
	return nil
}

// LoadPlugin loads a plugin by ID. It always tries, whatever an earlier
// attempt did, and its outcome is what requests see for the next
// PluginLoadRetryInterval (loadPluginForRequest).
func (pm *PluginManager) LoadPlugin(pluginID uint) (*LoadedPlugin, error) {
	return pm.loadPluginNamed(pluginID, "")
}

// loadPluginNamed is LoadPlugin for a caller that knows the plugin's name,
// for the log line of a load that fails before the plugin could be read.
func (pm *PluginManager) loadPluginNamed(pluginID uint, name string) (*LoadedPlugin, error) {
	loaded, err := pm.loadPlugin(pluginID)
	if err != nil {
		pm.mu.RLock()
		if health, ok := pm.pluginHealth[pluginID]; ok && health.Name != "" {
			name = health.Name
		}
		pm.mu.RUnlock()
		pm.rememberLoadFailure(pluginID, name, err)
		return nil, err
	}
	pm.forgetLoadFailure(pluginID)
	return loaded, nil
}

func (pm *PluginManager) loadPlugin(pluginID uint) (*LoadedPlugin, error) {
	startTime := time.Now()

	// One load (or unload) of this plugin at a time. The manager's lock is
	// taken only to read and to store: holding it across the connect made
	// one unreachable grpc:// plugin stall every request on the gateway,
	// since each needs mu to find its own plugins.
	unlock := pm.pluginLoadLocks.lock(pluginID)
	defer unlock()

	pm.mu.RLock()
	existingPlugin, exists := pm.loadedPlugins[pluginID]
	pm.mu.RUnlock()

	// Check if plugin is already loaded (by this call's predecessor on the
	// plugin's load lock, for one)
	if exists {
		// Update health status for already loaded plugin (after releasing lock)
		pm.updatePluginHealthSafe(pluginID, PluginData{
			ID: pluginID, Name: existingPlugin.Name,
			HookType: string(existingPlugin.HookType),
		}, PluginStatusReady, nil, time.Since(startTime))
		return existingPlugin, nil
	}

	// Get plugin from database (without holding lock)
	pluginData, err := pm.service.GetPlugin(pluginID)
	if err != nil {
		pm.updatePluginHealthSafe(pluginID, PluginData{ID: pluginID}, PluginStatusFailed, err, time.Since(startTime))
		return nil, fmt.Errorf("failed to get plugin from database: %w", err)
	}

	if !pluginData.IsActive {
		err := fmt.Errorf("plugin %d is not active", pluginID)
		pm.updatePluginHealthSafe(pluginID, pluginData, PluginStatusFailed, err, time.Since(startTime))
		return nil, err
	}

	// No plugin process before its service broker can answer license checks.
	if err := pm.checkLicensingConfigured(); err != nil {
		pm.updatePluginHealthSafe(pluginID, pluginData, PluginStatusFailed, err, time.Since(startTime))
		return nil, err
	}

	// Mark as loading
	pm.updatePluginHealthSafe(pluginID, pluginData, PluginStatusLoading, nil, 0)

	// Create plugin client based on command scheme
	client, err := pm.createPluginClient(pluginData.Command, pluginData.exemption())
	if err != nil {
		var notAllowed *plugin_security.ErrPluginSourceNotAllowed
		if errors.As(err, &notAllowed) {
			log.Warn().
				Uint("plugin_id", pluginID).
				Str("plugin_name", pluginData.Name).
				Str("source", string(notAllowed.Source)).
				Msg("Plugin not loaded: its source is not allowed by PLUGINS_ALLOWED_SOURCES")
		}
		pm.updatePluginHealthSafe(pluginID, pluginData, PluginStatusFailed, err, time.Since(startTime))
		return nil, fmt.Errorf("failed to create plugin client: %w", err)
	}

	// Connect via gRPC with timeout and retry for external services
	rpcClient, err := pm.connectWithRetry(client, pluginData.Command)
	if err != nil {
		client.Kill()
		pm.updatePluginHealthSafe(pluginID, pluginData, PluginStatusFailed, err, time.Since(startTime))
		return nil, fmt.Errorf("failed to connect to plugin: %w", err)
	}

	// Request the plugin interface
	raw, err := rpcClient.Dispense("plugin")
	if err != nil {
		client.Kill()
		pm.updatePluginHealthSafe(pluginID, pluginData, PluginStatusFailed, err, time.Since(startTime))
		return nil, fmt.Errorf("failed to dispense plugin: %w", err)
	}

	// Cast to gRPC client - handle both wrapper and direct client
	var grpcClient pb.PluginServiceClient
	if wrapper, ok := raw.(*MicrogatewayPluginClient); ok {
		// New wrapper type that supports service broker
		grpcClient = wrapper
	} else if directClient, ok := raw.(pb.PluginServiceClient); ok {
		// Direct client (backward compatibility)
		grpcClient = directClient
	} else {
		client.Kill()
		err := fmt.Errorf("plugin does not implement PluginServiceClient interface")
		pm.updatePluginHealthSafe(pluginID, pluginData, PluginStatusFailed, err, time.Since(startTime))
		return nil, err
	}

	// Parse plugin config
	var config map[string]interface{}
	if pluginData.Config != nil {
		// Convert database.JSON to map[string]interface{}
		if err := json.Unmarshal(pluginData.Config, &config); err != nil {
			client.Kill()
			return nil, fmt.Errorf("failed to parse plugin config: %w", err)
		}
	}

	// Convert config values to strings for gRPC transport
	// For complex types (arrays, objects), JSON-encode them so plugins can parse them
	configStrings := make(map[string]string)
	for k, v := range config {
		switch val := v.(type) {
		case string:
			configStrings[k] = val
		case int, int64, uint, uint64, float64, bool:
			configStrings[k] = fmt.Sprintf("%v", val)
		default:
			// Complex types (arrays, maps) - JSON encode
			jsonBytes, err := json.Marshal(val)
			if err != nil {
				log.Warn().
					Str("key", k).
					Err(err).
					Msg("Failed to JSON encode config value, using string representation")
				configStrings[k] = fmt.Sprintf("%v", val)
			} else {
				configStrings[k] = string(jsonBytes)
			}
		}
	}

	// Add plugin ID to config
	configStrings["_plugin_id"] = fmt.Sprintf("%d", pluginID)

	// Setup service broker BEFORE Initialize (like AI Studio does)
	// This way the broker ID is available in the first and only Initialize call
	pm.mu.RLock()
	managementServer, eventServer := pm.managementServer, pm.eventServer
	pm.mu.RUnlock()
	if managementServer != nil {
		if clientWrapper, ok := raw.(*MicrogatewayPluginClient); ok {
			// Use SetupServiceBrokerWithEvents if event server is available
			var setupBrokerID uint32
			var err error
			log.Debug().
				Uint("plugin_id", pluginID).
				Bool("has_event_server", eventServer != nil).
				Msg("Setting up service broker for plugin")
			if eventServer != nil {
				setupBrokerID, err = clientWrapper.SetupServiceBrokerWithEvents(pluginID, managementServer, eventServer)
			} else {
				log.Warn().
					Uint("plugin_id", pluginID).
					Msg("eventServer is nil - plugin will NOT be able to subscribe to events")
				setupBrokerID, err = clientWrapper.SetupServiceBroker(pluginID, managementServer)
			}
			if err != nil {
				log.Warn().
					Uint("plugin_id", pluginID).
					Err(err).
					Msg("Failed to setup service broker for plugin - service API will not be available")
			} else {
				log.Debug().
					Uint("plugin_id", pluginID).
					Uint32("broker_id", setupBrokerID).
					Bool("has_event_server", eventServer != nil).
					Msg("Service broker setup complete")

				// Add broker ID to config so plugin receives it in Initialize
				configStrings["_service_broker_id"] = fmt.Sprintf("%d", setupBrokerID)
			}
		}
	} else {
		log.Warn().
			Uint("plugin_id", pluginID).
			Msg("managementServer is nil - skipping service broker setup")
	}

	// Initialize plugin with config (including broker ID if available)
	initResp, err := grpcClient.Initialize(context.Background(), &pb.InitRequest{
		Config: configStrings,
	})
	if err != nil {
		client.Kill()
		pm.updatePluginHealthSafe(pluginID, pluginData, PluginStatusFailed, err, time.Since(startTime))
		return nil, fmt.Errorf("failed to initialize plugin: %w", err)
	}

	if !initResp.Success {
		client.Kill()
		err := fmt.Errorf("plugin initialization failed: %s", initResp.ErrorMessage)
		pm.updatePluginHealthSafe(pluginID, pluginData, PluginStatusFailed, err, time.Since(startTime))
		return nil, err
	}

	// Create loaded plugin instance
	loadedPlugin := &LoadedPlugin{
		SupersededByBuiltin: supersededByBuiltin(grpcClient, pluginData.ID, pluginData.Name),

		ID:         pluginData.ID,
		Name:       pluginData.Name,
		HookType:   interfaces.HookType(pluginData.HookType),
		Client:     client,
		GRPCClient: grpcClient,
		Config:     config,
		RawConfig:  pluginData.Config,
		Checksum:   pluginData.Checksum,
		Command:    pluginData.Command,
		IsHealthy:  true,

		AllowInternalHost: pluginData.AllowInternalHost,
	}

	// Store references. A load that was still running when the manager shut
	// down must not leave its process behind: Shutdown has already stopped
	// the plugins it found in the maps.
	pm.mu.Lock()
	if pm.shutDown {
		pm.mu.Unlock()
		client.Kill()
		err := errors.New("the plugin manager has shut down")
		pm.updatePluginHealthSafe(pluginID, pluginData, PluginStatusFailed, err, time.Since(startTime))
		return nil, err
	}
	pm.loadedPlugins[pluginID] = loadedPlugin
	pm.pluginClients[pluginID] = client
	clientWrapper, hasSessions := raw.(*MicrogatewayPluginClient)
	var session *pluginSession
	if hasSessions {
		session = pm.addPluginSession(pluginID)
	}
	pm.mu.Unlock()

	// Start health monitoring
	go pm.monitorPluginHealth(pluginID)

	// Start session loop for long-lived broker access
	if hasSessions {
		brokerIDUint, _ := strconv.ParseUint(configStrings["_service_broker_id"], 10, 32)
		log.Debug().
			Uint("plugin_id", pluginID).
			Uint64("broker_id", brokerIDUint).
			Msg("Starting session loop for plugin")
		go pm.runPluginSessionLoop(session, pluginID, clientWrapper, uint32(brokerIDUint))
	} else {
		log.Warn().
			Uint("plugin_id", pluginID).
			Str("raw_type", fmt.Sprintf("%T", raw)).
			Msg("⚠️ Plugin does NOT support session loop (not a MicrogatewayPluginClient)")
	}

	// Fetch custom endpoint registrations outside the write lock (blocking gRPC call).
	endpointRoutes := pm.fetchPluginEndpoints(pluginID, loadedPlugin)
	pm.updatePluginHealthSafe(pluginID, pluginData, PluginStatusReady, nil, time.Since(startTime))

	// Store routes under write lock (fast, no I/O)
	if len(endpointRoutes) > 0 {
		pm.mu.Lock()
		pm.storePluginEndpoints(pluginID, endpointRoutes)
		pm.mu.Unlock()
	}

	log.Debug().
		Uint("plugin_id", pluginID).
		Str("plugin_name", pluginData.Name).
		Str("hook_type", pluginData.HookType).
		Dur("load_time", time.Since(startTime)).
		Msg("Plugin loaded successfully")

	return loadedPlugin, nil
}

// UnloadPlugin unloads a plugin by ID
func (pm *PluginManager) UnloadPlugin(pluginID uint) error {
	session, err := pm.stopPlugin(pluginID)
	if err != nil {
		return err
	}

	// Not under the plugin's load lock: a request that needs the plugin back
	// waits for that lock.
	if !session.wait(sessionStopTimeout) {
		log.Warn().
			Uint("plugin_id", pluginID).
			Dur("waited", sessionStopTimeout).
			Msg("The plugin's session loop has not ended yet; the plugin is unloaded")
	}
	return nil
}

// stopPlugin takes a plugin out of the manager and stops it. It returns the
// plugin's session, already cancelled (nil if it had none), whose loop may
// still be ending.
func (pm *PluginManager) stopPlugin(pluginID uint) (*pluginSession, error) {
	// Not while the plugin is loading (see pluginLoadLocks).
	unlock := pm.pluginLoadLocks.lock(pluginID)
	defer unlock()

	// Take the plugin out of the manager first, then stop it without the
	// manager's lock: the RPCs below wait up to their timeouts on a plugin
	// that is gone, and every request needs the lock to find its plugins.
	pm.mu.Lock()
	loadedPlugin, exists := pm.loadedPlugins[pluginID]
	if !exists {
		pm.mu.Unlock()
		return nil, fmt.Errorf("plugin %d is not loaded", pluginID)
	}

	// Unregister custom endpoints for this plugin
	pm.unregisterPluginEndpoints(pluginID)

	// Remove from maps
	delete(pm.loadedPlugins, pluginID)
	delete(pm.pluginClients, pluginID)
	delete(pm.reattachConfigs, pluginID)
	session := pm.pluginSessions[pluginID]
	delete(pm.pluginSessions, pluginID)

	// Remove from LLM mappings
	for llmID, pluginIDs := range pm.llmPluginMap {
		var newPluginIDs []uint
		for _, pID := range pluginIDs {
			if pID != pluginID {
				newPluginIDs = append(newPluginIDs, pID)
			}
		}
		pm.llmPluginMap[llmID] = newPluginIDs
	}
	pm.mu.Unlock()

	// End the session loop, then close the session (before Shutdown) to
	// allow cleanup
	session.stop()
	// Try to get client wrapper for session close
	if loadedPlugin.GRPCClient != nil {
		if clientWrapper, ok := loadedPlugin.GRPCClient.(*MicrogatewayPluginClient); ok {
			pm.closePluginSession(pluginID, clientWrapper)
		}
	}

	// Shutdown plugin gracefully
	if loadedPlugin.GRPCClient != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		_, err := loadedPlugin.GRPCClient.Shutdown(ctx, &pb.ShutdownRequest{
			TimeoutSeconds: 5,
		})
		if err != nil {
			log.Warn().
				Uint("plugin_id", pluginID).
				Err(err).
				Msg("Failed to shutdown plugin gracefully")
		}
	}

	// Kill plugin process
	if loadedPlugin.Client != nil {
		loadedPlugin.Client.Kill()
	}

	log.Debug().
		Uint("plugin_id", pluginID).
		Str("plugin_name", loadedPlugin.Name).
		Msg("Plugin unloaded successfully")

	return session, nil
}

// ReloadPlugin reloads a plugin by unloading and loading it again
func (pm *PluginManager) ReloadPlugin(pluginID uint) error {
	// Unload first
	if err := pm.UnloadPlugin(pluginID); err != nil {
		// Log the error but continue with loading
		log.Warn().
			Uint("plugin_id", pluginID).
			Err(err).
			Msg("Error during plugin unload, continuing with load")
	}

	// Load again
	_, err := pm.LoadPlugin(pluginID)
	return err
}

// GetPluginsForLLM returns loaded plugins for a specific LLM and hook type.
// When one of them cannot be loaded the error wraps a *PluginLoadError.
func (pm *PluginManager) GetPluginsForLLM(llmID uint, hookType interfaces.HookType) ([]*LoadedPlugin, error) {
	// Get plugins from database (this ensures we have the latest associations)
	pluginsData, err := pm.service.GetPluginsForLLM(llmID)
	if err != nil {
		return nil, fmt.Errorf("failed to get plugins for LLM: %w", err)
	}

	var result []*LoadedPlugin

	// Filter by hook type and ensure plugins are loaded
	for _, pluginData := range pluginsData {
		// Check if plugin supports this hook type
		if !pluginData.SupportsHookType(string(hookType)) {
			log.Debug().
				Uint("plugin_id", pluginData.ID).
				Str("plugin_name", pluginData.Name).
				Str("plugin_hook", pluginData.HookType).
				Strs("plugin_hooks", pluginData.HookTypes).
				Str("required_hook", string(hookType)).
				Msg("Plugin does not support required hook type (expected)")
			continue
		}

		pm.mu.RLock()
		loadedPlugin, exists := pm.loadedPlugins[pluginData.ID]
		pm.mu.RUnlock()

		if !exists {
			// Try to load the plugin (this will acquire its own lock). A
			// failure is an error for the whole list, never a shorter list:
			// the caller must refuse the request, not run it past the
			// plugins that did load. The failure is logged where it is
			// remembered, once per state change.
			loadedPlugin, err = pm.loadPluginForRequest(pluginData.ID, pluginData.Name)
			if err != nil {
				return nil, fmt.Errorf("failed to load plugin %d: %w", pluginData.ID, err)
			}
		}

		// Check if plugin is healthy
		pm.mu.RLock()
		isHealthy := loadedPlugin.IsHealthy
		superseded := loadedPlugin.SupersededByBuiltin
		pm.mu.RUnlock()

		if superseded {
			// The gateway does this itself; running the plugin as well
			// would count every request twice (logged at load).
			continue
		}

		if !isHealthy {
			log.Warn().
				Uint("plugin_id", pluginData.ID).
				Msg("Skipping unhealthy plugin")
			continue
		}

		result = append(result, loadedPlugin)
	}

	return result, nil
}

// pluginChainCallTimeout bounds each plugin call in ExecutePluginChain.
const pluginChainCallTimeout = 30 * time.Second

// ExecutePluginChain executes a chain of plugins for a specific LLM and hook type
func (pm *PluginManager) ExecutePluginChain(llmID uint, hookType interfaces.HookType, input interface{}, pluginCtx *interfaces.PluginContext) (interface{}, error) {
	plugins, err := pm.GetPluginsForLLM(llmID, hookType)
	if err != nil {
		return nil, err
	}

	if len(plugins) == 0 {
		// No plugins for this hook type, return input unchanged
		return input, nil
	}

	result := input

	for _, plugin := range plugins {
		switch hookType {
		case interfaces.HookTypePreAuth:
			pluginReq, ok := result.(*interfaces.PluginRequest)
			if !ok {
				return nil, fmt.Errorf("invalid input type for pre-auth hook")
			}

			pbCtx := convertPluginContext(pluginCtx)
			pbReq := convertPluginRequest(pluginReq, pbCtx)

			if err := pluginlimits.CheckSize(plugin.Name, string(hookType), proto.Size(pbReq)); err != nil {
				return nil, fmt.Errorf("plugin %s execution failed: %w", plugin.Name, err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), pluginChainCallTimeout)
			resp, err := plugin.GRPCClient.ProcessPreAuth(ctx, pbReq)
			cancel()
			if err != nil {
				err = pluginlimits.AsTooLarge(err, plugin.Name, string(hookType), proto.Size(pbReq))
				return nil, fmt.Errorf("plugin %s execution failed: %w", plugin.Name, err)
			}

			if resp.Block {
				// Plugin wants to block the request
				return convertPluginResponse(resp), nil
			}

			if resp.Modified {
				// Return the plugin response directly so modifications are preserved
				result = convertPluginResponse(resp)
			}

		case interfaces.HookTypeAuth:
			// Auth plugins are tried one by one until one authenticates
			// (GetAuthPlugins and CallAuth), not chained: a chain fed the
			// first plugin's response to the second as its request.
			return nil, fmt.Errorf("auth plugins are not run as a chain; use GetAuthPlugins")

		case interfaces.HookTypePostAuth:
			enrichedReq, ok := result.(*interfaces.EnrichedRequest)
			if !ok {
				return nil, fmt.Errorf("invalid input type for post-auth hook: got %T, expected *interfaces.EnrichedRequest", result)
			}

			log.Debug().
				Str("plugin_name", plugin.Name).
				Int("input_body_len", len(enrichedReq.PluginRequest.Body)).
				Msg("🔗 Executing post-auth plugin in chain")

			pbCtx := convertPluginContext(pluginCtx)
			pbReq := convertEnrichedRequest(enrichedReq, pbCtx)

			if err := pluginlimits.CheckSize(plugin.Name, string(hookType), proto.Size(pbReq)); err != nil {
				return nil, fmt.Errorf("plugin %s execution failed: %w", plugin.Name, err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), pluginChainCallTimeout)
			resp, err := plugin.GRPCClient.ProcessPostAuth(ctx, pbReq)
			cancel()
			if err != nil {
				// A plugin on an older SDK refuses bodies over 4 MiB. The
				// chain stops either way: a post_auth plugin may enforce
				// policy, so the request is not forwarded without it.
				err = pluginlimits.AsTooLarge(err, plugin.Name, string(hookType), proto.Size(pbReq))
				return nil, fmt.Errorf("plugin %s execution failed: %w", plugin.Name, err)
			}

			log.Debug().Bool("resp_modified", resp.Modified).Bool("resp_block", resp.Block).Int("body_len", len(resp.Body)).Msg("Post-auth plugin response received")

			if resp.Block {
				// Plugin wants to block the request
				return convertPluginResponse(resp), nil
			}

			if resp.Modified {
				// For post-auth hooks, update the enriched request with modifications
				// Don't convert to PluginResponse - keep it as EnrichedRequest for the next plugin in the chain
				log.Debug().
					Str("plugin_name", plugin.Name).
					Bool("resp_modified", resp.Modified).
					Int("original_body_len", len(enrichedReq.PluginRequest.Body)).
					Int("modified_body_len", len(resp.Body)).
					Msg("🔄 Post-auth plugin modified request, updating for next plugin")

				// Update the request fields with modifications. A plugin
				// may return only the headers it sets, so lay them over
				// the ones the next plugin would otherwise not see.
				if len(resp.Headers) > 0 {
					headers := maps.Clone(enrichedReq.PluginRequest.Headers)
					if headers == nil {
						headers = make(map[string]string, len(resp.Headers))
					}
					maps.Copy(headers, resp.Headers)
					enrichedReq.PluginRequest.Headers = headers
				}
				if len(resp.Body) > 0 {
					enrichedReq.PluginRequest.Body = resp.Body
				}
				// result stays as enrichedReq for the next plugin
			}

			// Apply context updates from plugin (e.g., upstream_override for DLB)
			if len(resp.ContextUpdates) > 0 {
				if pluginCtx.Metadata == nil {
					pluginCtx.Metadata = make(map[string]interface{})
				}
				for key, value := range resp.ContextUpdates {
					pluginCtx.Metadata[key] = value
					log.Debug().
						Str("plugin_name", plugin.Name).
						Str("key", key).
						Str("value", value).
						Msg("📝 Plugin set context update")
				}
			}

		case interfaces.HookTypeOnResponse:
			// NOTE: Response plugins are handled by the AI Gateway through the adapter
			// The plugin manager loads response plugins, but the AI Gateway handles execution
			// This case should not be reached since response plugins are routed through the adapter
			log.Debug().Msg("Response plugin execution requested - this should be handled by AI Gateway adapter")
			return result, nil

		default:
			return nil, fmt.Errorf("unsupported hook type: %s", hookType)
		}

		log.Debug().
			Uint("plugin_id", plugin.ID).
			Str("plugin_name", plugin.Name).
			Str("hook_type", string(hookType)).
			Msg("Plugin executed successfully")
	}

	return result, nil
}

// monitorPluginHealth monitors the health of a loaded plugin
func (pm *PluginManager) monitorPluginHealth(pluginID uint) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for range ticker.C {
		pm.mu.RLock()
		loadedPlugin, exists := pm.loadedPlugins[pluginID]
		pm.mu.RUnlock()

		if !exists {
			// Plugin was unloaded, stop monitoring
			return
		}

		// Ping the plugin
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		resp, err := loadedPlugin.GRPCClient.Ping(ctx, &pb.PingRequest{
			Timestamp: time.Now().Unix(),
		})
		cancel()

		if err != nil || !resp.Healthy {
			log.Warn().
				Uint("plugin_id", pluginID).
				Str("plugin_name", loadedPlugin.Name).
				Err(err).
				Msg("Plugin health check failed")

			pm.mu.Lock()
			loadedPlugin.IsHealthy = false
			pm.mu.Unlock()

			// Attempt to restart the plugin after health check failure
			log.Debug().
				Uint("plugin_id", pluginID).
				Str("plugin_name", loadedPlugin.Name).
				Msg("Attempting automatic plugin restart")

			if restartErr := pm.ReloadPlugin(pluginID); restartErr != nil {
				log.Error().
					Uint("plugin_id", pluginID).
					Str("plugin_name", loadedPlugin.Name).
					Err(restartErr).
					Msg("Failed to restart plugin automatically")
			} else {
				log.Debug().
					Uint("plugin_id", pluginID).
					Str("plugin_name", loadedPlugin.Name).
					Msg("Plugin restarted successfully after health check failure")
			}
		} else {
			pm.mu.Lock()
			loadedPlugin.IsHealthy = true
			pm.mu.Unlock()
		}
	}
}

// Shutdown gracefully shuts down all loaded plugins
func (pm *PluginManager) Shutdown(ctx context.Context) error {
	// Global data collection plugins first: the analytics pulse sends its
	// buffer to the control server on the way out, so the edge's connection
	// to control must still be up (see the shutdown order in main.go).
	pm.stopGlobalDataPlugins()

	pm.mu.Lock()
	defer pm.mu.Unlock()
	pm.shutDown = true

	var errors []error

	for pluginID, loadedPlugin := range pm.loadedPlugins {
		shutdownCtx, cancel := context.WithTimeout(ctx, 10*time.Second)

		// Attempt graceful shutdown
		if loadedPlugin.GRPCClient != nil {
			_, err := loadedPlugin.GRPCClient.Shutdown(shutdownCtx, &pb.ShutdownRequest{
				TimeoutSeconds: 5,
			})
			if err != nil {
				errors = append(errors, fmt.Errorf("failed to shutdown plugin %d: %w", pluginID, err))
			}
		}

		cancel()

		// Force kill if still running
		if loadedPlugin.Client != nil {
			loadedPlugin.Client.Kill()
		}
	}

	// Clear all maps
	pm.loadedPlugins = make(map[uint]*LoadedPlugin)
	pm.pluginClients = make(map[uint]*plugin.Client)
	pm.reattachConfigs = make(map[uint]*plugin.ReattachConfig)
	pm.llmPluginMap = make(map[uint][]uint)
	pm.pluginHealth = make(map[uint]*PluginHealthStatus)
	pm.preWarmingInProgress = make(map[uint]bool)
	pm.endpointRoutes = make(map[string]*EndpointRoute)
	pm.pluginEndpoints = make(map[uint][]*EndpointRoute)

	// Shutdown OCI client if available
	if pm.ociClient != nil {
		log.Debug().Msg("Shutting down OCI plugin client...")
		if err := pm.ociClient.Close(); err != nil {
			log.Error().Err(err).Msg("Failed to shutdown OCI plugin client")
			errors = append(errors, fmt.Errorf("failed to shutdown OCI client: %w", err))
		} else {
			log.Debug().Msg("OCI plugin client shutdown completed")
		}
	}

	if len(errors) > 0 {
		return fmt.Errorf("errors during shutdown: %v", errors)
	}

	return nil
}

// SaveReattachConfig saves the reattach configuration for a plugin
func (pm *PluginManager) SaveReattachConfig(pluginID uint) error {
	pm.mu.Lock()
	defer pm.mu.Unlock()

	client, exists := pm.pluginClients[pluginID]
	if !exists {
		return fmt.Errorf("plugin %d is not loaded", pluginID)
	}

	reattachConfig := client.ReattachConfig()
	if reattachConfig == nil {
		return fmt.Errorf("plugin %d does not support reattach", pluginID)
	}

	pm.reattachConfigs[pluginID] = reattachConfig

	log.Debug().
		Uint("plugin_id", pluginID).
		Msg("Reattach config saved for plugin")

	return nil
}

// Security validation functions for plugin paths
var (
	// Pattern to detect shell metacharacters that could be used for command injection
	shellMetacharPattern = regexp.MustCompile(`[;&|$(){}[\]<>?*!~\x60\\]`)

	// Default allowed plugin directories (can be configured)
	defaultAllowedDirs = []string{
		"/opt/microgateway/plugins",
		"./plugins",
		"plugins/",
	}
)

// validatePluginPath performs security validation on plugin executable paths
func validatePluginPath(cmdPath string) error {
	// Security: Check for shell metacharacters that could indicate command injection
	if shellMetacharPattern.MatchString(cmdPath) {
		return fmt.Errorf("🔒 SECURITY: Plugin command contains shell metacharacters: %s", cmdPath)
	}

	// Security: Resolve to absolute path and check for directory traversal
	absPath, err := filepath.Abs(cmdPath)
	if err != nil {
		return fmt.Errorf("🔒 SECURITY: Cannot resolve plugin path: %w", err)
	}

	// Security: Check if resolved path is within allowed directories
	if !isPathInAllowedDirectories(absPath) {
		return fmt.Errorf("🔒 SECURITY: Plugin path '%s' is not in allowed directories. Use oci:// or grpc:// schemes for external plugins", absPath)
	}

	// Security: Check that the file exists and is a regular file (not a symlink to dangerous locations)
	fileInfo, err := os.Lstat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("🔒 SECURITY: Plugin executable not found: %s", absPath)
		}
		return fmt.Errorf("🔒 SECURITY: Cannot stat plugin file: %w", err)
	}

	// Security: Reject symbolic links (could point to dangerous locations)
	if fileInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("🔒 SECURITY: Plugin cannot be a symbolic link for security reasons: %s", absPath)
	}

	// Security: Verify file is executable
	if fileInfo.Mode()&0111 == 0 {
		return fmt.Errorf("🔒 SECURITY: Plugin file is not executable: %s", absPath)
	}

	log.Debug().
		Str("plugin_path", absPath).
		Msg("✅ Plugin path security validation passed")

	return nil
}

// isPathInAllowedDirectories checks if the given path is within allowed plugin directories
func isPathInAllowedDirectories(absPath string) bool {
	if os.Getenv("MICROGATEWAY_ALLOW_ALL_PLUGIN_PATHS") == "1" {
		log.Warn().Msg("⚠️ WARNING: MICROGATEWAY_ALLOW_ALL_PLUGIN_PATHS is set - all plugin paths are allowed, disabling security checks")
		return true
	}

	for _, allowedDir := range defaultAllowedDirs {
		allowedAbsDir, err := filepath.Abs(allowedDir)
		if err != nil {
			continue
		}

		// Check if the plugin path is within the allowed directory
		relPath, err := filepath.Rel(allowedAbsDir, absPath)
		if err != nil {
			continue
		}

		// If relative path doesn't start with "..", it's within the allowed directory
		if !strings.HasPrefix(relPath, "..") {
			return true
		}
	}
	return false
}

// createPluginClient creates a plugin client based on command scheme
func (pm *PluginManager) createPluginClient(command string, exempt netguard.Exemption) (*plugin.Client, error) {
	// This gateway's source policy, before any OCI fetch, reattach or exec.
	// It is the only gate for commands the hub pushes.
	if err := pm.SourcePolicy().Check(command); err != nil {
		return nil, err
	}

	// Dispatch on plugin_security.SourceOf, so the source policy classifies
	// a command exactly as it is run.
	source := plugin_security.SourceOf(command)
	if source == plugin_security.SourceOCI {
		// OCI plugin - fetch from registry first
		return pm.createOCIPluginClient(command, exempt)
	} else if source == plugin_security.SourceGRPC {
		// External gRPC service - use ReattachConfig
		reattachConfig, err := pm.parseGRPCReattachConfig(command)
		if err != nil {
			return nil, fmt.Errorf("failed to parse gRPC address: %w", err)
		}
		// The same internal-network rule as the management API, for every
		// load path (hub-pushed, global data-collection, local config).
		if err := pm.checkGRPCHost(command, reattachConfig.Addr, exempt); err != nil {
			return nil, err
		}

		log.Debug().
			Str("command", command).
			Str("address", reattachConfig.Addr.String()).
			Msg("Creating client for external gRPC plugin")

		client := plugin.NewClient(&plugin.ClientConfig{
			HandshakeConfig:  pm.handshakeConfig,
			Plugins:          pm.pluginMap,
			Reattach:         reattachConfig,
			AllowedProtocols: []plugin.Protocol{plugin.ProtocolGRPC},
			Logger:           pluginLogger(),
		})
		pm.grpcClientAddrs.Store(client, reattachConfig.Addr)
		return client, nil
	} else {
		// Local executable - use exec.Command with security validation
		cmdPath := command
		if strings.HasPrefix(command, "file://") {
			cmdPath = strings.TrimPrefix(command, "file://")
		}

		// Security: Validate plugin path to prevent command injection
		if err := validatePluginPath(cmdPath); err != nil {
			return nil, fmt.Errorf("plugin security validation failed: %w", err)
		}

		log.Debug().
			Str("command", command).
			Str("path", cmdPath).
			Msg("✅ Creating client for validated local plugin executable")

		return plugin.NewClient(&plugin.ClientConfig{
			HandshakeConfig:  pm.handshakeConfig,
			Plugins:          pm.pluginMap,
			Cmd:              pluginenv.Command(cmdPath),
			SkipHostEnv:      true,
			AllowedProtocols: []plugin.Protocol{plugin.ProtocolGRPC},
			Logger:           pluginLogger(),
			SyncStdout:       os.Stdout, // Forward plugin stdout to microgateway
			SyncStderr:       os.Stderr, // Forward plugin stderr to microgateway
		}), nil
	}
}

// createOCIPluginClient fetches an OCI plugin and creates a client
func (pm *PluginManager) createOCIPluginClient(command string, exempt netguard.Exemption) (*plugin.Client, error) {
	if pm.ociClient == nil {
		return nil, fmt.Errorf("OCI client not initialized - microgateway must be configured with OCI support")
	}

	// Parse OCI reference
	ref, params, err := ociplugins.ParseOCICommand(command)
	if err != nil {
		return nil, fmt.Errorf("failed to parse OCI command: %w", err)
	}
	ref.Exemption = exempt

	var localPlugin *ociplugins.LocalPlugin

	// Check if plugin is already cached (hot path optimization)
	if pm.ociClient.HasPlugin(ref.Digest, params.Architecture) {
		log.Debug().
			Str("command", command).
			Str("digest", ref.Digest).
			Str("architecture", params.Architecture).
			Msg("Using cached OCI plugin")

		// Get cached plugin without refetching
		localPlugin, err = pm.ociClient.GetPlugin(ref, params)
		if err != nil {
			log.Warn().
				Str("command", command).
				Err(err).
				Msg("Failed to get cached OCI plugin, will re-fetch")
			// Fall through to fetch logic
		}
	}

	// If not cached or cache retrieval failed, fetch from registry
	if localPlugin == nil {
		log.Debug().
			Str("command", command).
			Str("registry", ref.Registry).
			Str("repository", ref.Repository).
			Str("digest", ref.Digest).
			Str("architecture", params.Architecture).
			Msg("Fetching OCI plugin from registry")

		localPlugin, err = pm.ociClient.FetchPlugin(context.Background(), ref, params)
		if err != nil {
			return nil, fmt.Errorf("failed to fetch OCI plugin: %w", err)
		}

		log.Debug().
			Str("command", command).
			Str("local_path", localPlugin.ExecutablePath).
			Bool("verified", localPlugin.Verified).
			Msg("OCI plugin fetched successfully from registry")
	} else {
		log.Debug().
			Str("command", command).
			Str("local_path", localPlugin.ExecutablePath).
			Bool("verified", localPlugin.Verified).
			Msg("Using cached OCI plugin")
	}

	// Create go-plugin client with the local executable
	return plugin.NewClient(&plugin.ClientConfig{
		HandshakeConfig:  pm.handshakeConfig,
		Plugins:          pm.pluginMap,
		Cmd:              pluginenv.Command(localPlugin.ExecutablePath),
		SkipHostEnv:      true,
		AllowedProtocols: []plugin.Protocol{plugin.ProtocolGRPC},
		Logger:           pluginLogger(),
		SyncStdout:       os.Stdout, // Forward plugin stdout to microgateway
		SyncStderr:       os.Stderr, // Forward plugin stderr to microgateway
	}), nil
}

// parseGRPCReattachConfig parses a gRPC URL and creates a ReattachConfig
func (pm *PluginManager) parseGRPCReattachConfig(grpcURL string) (*plugin.ReattachConfig, error) {
	// Remove grpc:// prefix
	address := strings.TrimPrefix(grpcURL, "grpc://")

	// Parse host:port
	host, portStr, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("invalid gRPC address format '%s': %w", address, err)
	}

	port, err := strconv.Atoi(portStr)
	if err != nil {
		return nil, fmt.Errorf("invalid port in gRPC address '%s': %w", address, err)
	}

	// Create TCP address
	tcpAddr := &net.TCPAddr{
		IP:   net.ParseIP(host),
		Port: port,
	}

	// If host is not an IP, resolve it
	if tcpAddr.IP == nil {
		tcpAddr, err = resolveTCPAddr("tcp", address)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve gRPC address '%s': %w", address, err)
		}
	}

	return &plugin.ReattachConfig{
		Protocol: plugin.ProtocolGRPC,
		Addr:     tcpAddr,
		Pid:      0, // Not applicable for network connections
	}, nil
}

// resolveTCPAddr resolves gRPC plugin addresses; a variable so tests can stub DNS.
var resolveTCPAddr = net.ResolveTCPAddr

// Bounds on connecting to a grpc:// plugin. One load makes
// grpcConnectAttempts attempts, each at most grpcConnectTimeout to reach the
// host plus grpcPingTimeout for the plugin to answer, grpcConnectRetryDelay
// apart: 19 seconds when the host drops packets, 34 at most. Variables so
// tests can shorten them.
var (
	grpcConnectAttempts   = 3
	grpcConnectTimeout    = 5 * time.Second
	grpcPingTimeout       = 5 * time.Second
	grpcConnectRetryDelay = 2 * time.Second
)

// dialGRPCPlugin opens the probe connection to a grpc:// plugin's address; a
// variable so tests can stand in for an unreachable host.
var dialGRPCPlugin = func(ctx context.Context, addr net.Addr) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, addr.Network(), addr.String())
}

// probeGRPCPlugin checks that a grpc:// plugin's address accepts a
// connection within grpcConnectTimeout. go-plugin's own check when it attaches
// is a net.Dial without a timeout: to a host that drops packets it returns
// when the kernel gives up, a minute or more later.
func probeGRPCPlugin(addr net.Addr) error {
	ctx, cancel := context.WithTimeout(context.Background(), grpcConnectTimeout)
	defer cancel()
	conn, err := dialGRPCPlugin(ctx, addr)
	if err != nil {
		return fmt.Errorf("no connection to %s within %s: %w", addr, grpcConnectTimeout, err)
	}
	_ = conn.Close()
	return nil
}

// connectWithRetry connects to a plugin with retry logic for external
// services. It must not be called with pm.mu held: for a grpc:// plugin it
// waits on the network (see the bounds above).
func (pm *PluginManager) connectWithRetry(client *plugin.Client, command string) (plugin.ClientProtocol, error) {
	isExternal := plugin_security.SourceOf(command) == plugin_security.SourceGRPC

	if !isExternal {
		// For local plugins, use standard connection
		return client.Client()
	}

	// The address createPluginClient resolved and checked.
	var addr net.Addr
	if v, ok := pm.grpcClientAddrs.LoadAndDelete(client); ok {
		addr, _ = v.(net.Addr)
	}

	var lastErr error
	for attempt := 0; attempt < grpcConnectAttempts; attempt++ {
		if attempt > 0 {
			log.Debug().
				Str("command", command).
				Int("attempt", attempt+1).
				Int("max_retries", grpcConnectAttempts).
				Dur("delay", grpcConnectRetryDelay).
				Msg("Retrying connection to external gRPC plugin")
			time.Sleep(grpcConnectRetryDelay)
		}

		rpcClient, err := pm.connectGRPCPluginOnce(client, addr)
		if err != nil {
			lastErr = err
			log.Warn().
				Str("command", command).
				Int("attempt", attempt+1).
				Err(err).
				Msg("Failed to connect to external gRPC plugin")
			continue
		}

		log.Debug().
			Str("command", command).
			Int("attempt", attempt+1).
			Msg("Successfully connected to external gRPC plugin")

		return rpcClient, nil
	}

	return nil, fmt.Errorf("failed to connect to external gRPC plugin after %d attempts: %w", grpcConnectAttempts, lastErr)
}

// connectGRPCPluginOnce makes one bounded attempt to connect to a grpc://
// plugin and have it answer a ping.
func (pm *PluginManager) connectGRPCPluginOnce(client *plugin.Client, addr net.Addr) (plugin.ClientProtocol, error) {
	if addr != nil {
		if err := probeGRPCPlugin(addr); err != nil {
			return nil, err
		}
	}

	rpcClient, err := client.Client()
	if err != nil {
		return nil, err
	}

	raw, err := rpcClient.Dispense("plugin")
	if err != nil {
		return nil, fmt.Errorf("failed to dispense plugin interface: %w", err)
	}

	pluginClient, ok := raw.(pb.PluginServiceClient)
	if !ok {
		return nil, fmt.Errorf("plugin does not implement PluginServiceClient interface")
	}

	// Test with a ping request
	ctx, cancel := context.WithTimeout(context.Background(), grpcPingTimeout)
	defer cancel()
	if _, err := pluginClient.Ping(ctx, &pb.PingRequest{Timestamp: time.Now().Unix()}); err != nil {
		return nil, fmt.Errorf("plugin ping failed during connection test: %w", err)
	}
	return rpcClient, nil
}

// GetLoadedPlugins returns a list of all loaded plugins
func (pm *PluginManager) GetLoadedPlugins() []*LoadedPlugin {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	var plugins []*LoadedPlugin
	for _, plugin := range pm.loadedPlugins {
		plugins = append(plugins, plugin)
	}

	return plugins
}

// IsPluginLoaded checks if a plugin is currently loaded
func (pm *PluginManager) IsPluginLoaded(pluginID uint) bool {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	_, exists := pm.loadedPlugins[pluginID]
	return exists
}

// RefreshLLMPluginMapping refreshes the LLM to plugin mapping from the database
func (pm *PluginManager) RefreshLLMPluginMapping(llmID uint) error {
	pluginsData, err := pm.service.GetPluginsForLLM(llmID)
	if err != nil {
		return fmt.Errorf("failed to get plugins for LLM: %w", err)
	}

	pm.mu.Lock()
	defer pm.mu.Unlock()

	// Clear existing mapping for this LLM
	delete(pm.llmPluginMap, llmID)

	// Build new mapping
	var pluginIDs []uint
	for _, plugin := range pluginsData {
		pluginIDs = append(pluginIDs, plugin.ID)
	}

	if len(pluginIDs) > 0 {
		pm.llmPluginMap[llmID] = pluginIDs
	}

	return nil
}

// LoadGlobalDataCollectionPlugins loads global data collection plugins from configuration
func (pm *PluginManager) LoadGlobalDataCollectionPlugins(configs []DataCollectionPluginConfig) error {
	for _, cfg := range configs {
		if !cfg.Enabled {
			log.Debug().Str("plugin", cfg.Name).Msg("Skipping disabled plugin")
			continue
		}

		// Check if this is the built-in analytics pulse plugin
		var globalPlugin *GlobalPlugin
		var err error

		if cfg.Name == "analytics_pulse" {
			// Skip built-in analytics pulse plugin during initial load
			// It will be loaded later when edge client is available
			log.Debug().Str("plugin", cfg.Name).Msg("Deferring built-in analytics pulse plugin load until edge client is available")
			continue
		} else {
			// Load external plugin from path
			globalPlugin, err = pm.loadGlobalPluginFromConfig(cfg)
		}

		if err != nil {
			log.Error().
				Str("plugin", cfg.Name).
				Str("path", cfg.Path).
				Err(err).
				Msg("Failed to load global data collection plugin")
			continue
		}

		// Store global plugin. The lock is taken only here, not across the
		// load above, which may wait on a grpc:// host.
		pm.mu.Lock()
		pm.globalDataPlugins[cfg.Name] = globalPlugin
		pm.dataCollectionHookTypes[cfg.Name] = cfg.HookTypes
		pm.mu.Unlock()

		log.Debug().
			Str("plugin", cfg.Name).
			Strs("hook_types", cfg.HookTypes).
			Bool("replace_database", cfg.ReplaceDatabase).
			Msg("Loaded global data collection plugin")
	}

	return nil
}

// loadGlobalPluginFromConfig loads a global plugin from configuration
func (pm *PluginManager) loadGlobalPluginFromConfig(cfg DataCollectionPluginConfig) (*GlobalPlugin, error) {
	// Create plugin client based on path scheme
	// Local configuration: the environment settings alone decide.
	client, err := pm.createPluginClient(cfg.Path, netguard.Exemption{})
	if err != nil {
		var notAllowed *plugin_security.ErrPluginSourceNotAllowed
		if errors.As(err, &notAllowed) {
			log.Warn().
				Str("plugin_name", cfg.Name).
				Str("source", string(notAllowed.Source)).
				Msg("Global data collection plugin not loaded: its source is not allowed by PLUGINS_ALLOWED_SOURCES")
		}
		return nil, fmt.Errorf("failed to create plugin client for global plugin: %w", err)
	}

	// Connect via gRPC with timeout and retry for external services
	rpcClient, err := pm.connectWithRetry(client, cfg.Path)
	if err != nil {
		client.Kill()
		return nil, fmt.Errorf("failed to connect to plugin: %w", err)
	}

	// Get the plugin client
	raw, err := rpcClient.Dispense("plugin")
	if err != nil {
		client.Kill()
		return nil, fmt.Errorf("failed to dispense plugin: %w", err)
	}

	pluginClient := raw.(pb.PluginServiceClient)

	// Initialize the plugin
	initReq := &pb.InitRequest{
		Config: make(map[string]string),
	}

	// Convert config map to string map for protobuf
	for key, value := range cfg.Config {
		if str, ok := value.(string); ok {
			initReq.Config[key] = str
		} else {
			// Try to JSON encode non-string values
			if jsonBytes, err := json.Marshal(value); err == nil {
				initReq.Config[key] = string(jsonBytes)
			}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	initResp, err := pluginClient.Initialize(ctx, initReq)
	if err != nil {
		client.Kill()
		return nil, fmt.Errorf("failed to initialize plugin: %w", err)
	}

	if !initResp.Success {
		client.Kill()
		return nil, fmt.Errorf("plugin initialization failed: %s", initResp.ErrorMessage)
	}

	// Create global plugin instance
	globalPlugin := &GlobalPlugin{
		Config:     cfg,
		Client:     client,
		GRPCClient: pluginClient,
		IsHealthy:  true,
		LoadedPlugin: &LoadedPlugin{
			Name:       cfg.Name,
			HookType:   interfaces.HookTypeDataCollection,
			Client:     client,
			GRPCClient: pluginClient,
			Config:     cfg.Config,
			IsHealthy:  true,
			IsGlobal:   true,
		},
	}

	return globalPlugin, nil
}

// SetEdgeClient sets the edge client for built-in plugins that need gRPC access
func (pm *PluginManager) SetEdgeClient(edgeClient interface{}) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	pm.edgeClient = edgeClient
	log.Debug().Msg("Edge client set for plugin manager built-in plugins")
}

// SetManagementServer sets the management server for service broker setup
func (pm *PluginManager) SetManagementServer(server interface{}) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	pm.managementServer = server
	log.Debug().Msg("Management server set for plugin manager service broker")
}

// GetManagementServer returns the management server for external wiring
// This is used to wire the control payload queue from main.go
func (pm *PluginManager) GetManagementServer() interface{} {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	return pm.managementServer
}

// SetEventServer sets the plugin event server for pub/sub support
func (pm *PluginManager) SetEventServer(server interface{}) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	pm.eventServer = server
	log.Debug().Msg("Event server set for plugin manager service broker")
}

// GetEventServer returns the plugin event server
func (pm *PluginManager) GetEventServer() interface{} {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	return pm.eventServer
}

// SetEventBus creates a PluginEventServer from the given event bus and node ID.
// This is a convenience method that creates the server internally.
// The bus should implement eventbridge.Bus interface.
func (pm *PluginManager) SetEventBus(bus interface{}, nodeID string) {
	pm.mu.Lock()
	defer pm.mu.Unlock()

	if bus == nil {
		log.Warn().Msg("SetEventBus: bus is nil")
		return
	}

	// Cast to eventbridge.Bus
	eventBus, ok := bus.(eventbridge.Bus)
	if !ok {
		log.Warn().Msg("SetEventBus: provided bus does not implement eventbridge.Bus interface")
		return
	}

	pm.eventServer = sdk.NewPluginEventServer(eventBus, nodeID)
	log.Debug().
		Str("node_id", nodeID).
		Msg("Plugin event server created from event bus")
}

// LoadDeferredBuiltinPlugins loads any built-in plugins that were deferred during initial load
func (pm *PluginManager) LoadDeferredBuiltinPlugins(configs []DataCollectionPluginConfig) error {
	pm.mu.Lock()
	defer pm.mu.Unlock()

	for _, cfg := range configs {
		if !cfg.Enabled {
			continue
		}

		// Only load analytics_pulse plugin that was deferred
		if cfg.Name == "analytics_pulse" {
			log.Debug().Str("plugin", cfg.Name).Msg("Loading deferred built-in analytics pulse plugin")

			globalPlugin, err := pm.loadBuiltinAnalyticsPulsePlugin(cfg)
			if err != nil {
				log.Error().
					Str("plugin", cfg.Name).
					Err(err).
					Msg("Failed to load deferred built-in analytics pulse plugin")
				return err
			}

			// Store global plugin
			pm.globalDataPlugins[cfg.Name] = globalPlugin
			pm.dataCollectionHookTypes[cfg.Name] = cfg.HookTypes

			log.Debug().
				Str("plugin", cfg.Name).
				Strs("hook_types", cfg.HookTypes).
				Msg("Deferred built-in analytics pulse plugin loaded successfully")
		}
	}

	return nil
}

// loadBuiltinAnalyticsPulsePlugin loads the built-in analytics pulse plugin
func (pm *PluginManager) loadBuiltinAnalyticsPulsePlugin(cfg DataCollectionPluginConfig) (*GlobalPlugin, error) {
	if pm.edgeClient == nil {
		return nil, fmt.Errorf("edge client not available for built-in analytics pulse plugin")
	}

	// The pulse asks the edge client for its gRPC client on every send: a
	// reconnect replaces the connection, and a client taken now would belong
	// to the first one.
	clients, ok := pm.edgeClient.(plugins.PulseClientSource)
	if !ok {
		return nil, fmt.Errorf("edge client does not provide gRPC client interface")
	}

	// Extract edge ID and namespace from edge client
	edgeID := "unknown"
	edgeNamespace := ""

	if edgeInfo, ok := pm.edgeClient.(interface {
		GetEdgeID() string
		GetEdgeNamespace() string
	}); ok {
		edgeID = edgeInfo.GetEdgeID()
		edgeNamespace = edgeInfo.GetEdgeNamespace()
	}

	// Create the built-in analytics pulse plugin
	pulsePlugin, err := plugins.NewAnalyticsPulsePlugin(edgeID, edgeNamespace, clients, cfg.Config)
	if err != nil {
		return nil, fmt.Errorf("failed to create analytics pulse plugin: %w", err)
	}

	// Initialize the plugin
	if err := pulsePlugin.Initialize(cfg.Config); err != nil {
		return nil, fmt.Errorf("failed to initialize analytics pulse plugin: %w", err)
	}
	if pm.agentTraceCapture != nil {
		pulsePlugin.EnableCapture(*pm.agentTraceCapture)
	}

	// Create global plugin wrapper
	globalPlugin := &GlobalPlugin{
		Config:     cfg,
		Client:     nil, // Built-in plugin doesn't use go-plugin client
		GRPCClient: nil, // Built-in plugin doesn't use external gRPC
		IsHealthy:  true,
		LoadedPlugin: &LoadedPlugin{
			Name:       cfg.Name,
			HookType:   interfaces.HookTypeDataCollection,
			Client:     nil,
			GRPCClient: nil,
			Config:     cfg.Config,
			IsHealthy:  true,
			IsGlobal:   true,
		},
	}

	// Store reference to built-in plugin for execution
	globalPlugin.LoadedPlugin.BuiltinPlugin = pulsePlugin

	log.Debug().
		Str("plugin", cfg.Name).
		Str("edge_id", edgeID).
		Str("edge_namespace", edgeNamespace).
		Msg("Built-in analytics pulse plugin loaded successfully")

	return globalPlugin, nil
}

// ExecuteDataCollectionPlugins executes global data collection plugins for the specified hook type
func (pm *PluginManager) ExecuteDataCollectionPlugins(hookType string, data interface{}) error {
	// Pick the plugins under the read lock, then run them without it. The
	// calls can take up to 30 s; holding the lock through them stalls every
	// other hook call as soon as a writer queues for the lock, and the
	// failure path's own Lock below used to deadlock against this RLock.
	type target struct {
		name   string
		plugin *GlobalPlugin
	}
	var targets []target
	pm.mu.RLock()
	totalPlugins := len(pm.globalDataPlugins)
	for pluginName, hookTypes := range pm.dataCollectionHookTypes {
		if !pm.pluginHandlesHookType(hookTypes, hookType) {
			log.Debug().
				Str("plugin", pluginName).
				Str("hook_type", hookType).
				Strs("plugin_hook_types", hookTypes).
				Msg("Plugin does not handle this hook type - skipping")
			continue
		}

		globalPlugin, exists := pm.globalDataPlugins[pluginName]
		if !exists {
			log.Warn().Str("plugin", pluginName).Msg("Plugin not found in global plugins map")
			continue
		}
		if !globalPlugin.IsHealthy {
			log.Warn().Str("plugin", pluginName).Msg("Plugin is unhealthy - skipping")
			continue
		}
		targets = append(targets, target{name: pluginName, plugin: globalPlugin})
	}
	pm.mu.RUnlock()

	executedCount := 0

	for _, t := range targets {
		pluginName, globalPlugin := t.name, t.plugin

		log.Debug().
			Str("plugin", pluginName).
			Str("hook_type", hookType).
			Msg("Executing data collection plugin")

		// Execute plugin based on hook type
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		err := pm.executeDataCollectionPlugin(ctx, globalPlugin, hookType, data)
		cancel()

		if err != nil {
			log.Error().
				Str("plugin", pluginName).
				Str("hook_type", hookType).
				Err(err).
				Msg("Data collection plugin execution failed")

			// Mark plugin as unhealthy and attempt restart after failures
			pm.mu.Lock()
			globalPlugin.IsHealthy = false
			pm.mu.Unlock()

			log.Warn().
				Str("plugin", pluginName).
				Msg("Marking global data collection plugin as unhealthy due to execution failure")

			// Note: Global plugin restart would require reloading from configuration
			// This is more complex than regular plugin restart and would need
			// access to the original plugin configuration
		} else {
			log.Debug().
				Str("plugin", pluginName).
				Str("hook_type", hookType).
				Msg("Data collection plugin executed successfully")
			executedCount++
		}
	}

	log.Debug().
		Str("hook_type", hookType).
		Int("executed_count", executedCount).
		Int("total_plugins", totalPlugins).
		Msg("Data collection plugin execution summary")

	return nil
}

// BufferComplianceEvents forwards compliance events to the built-in analytics pulse plugin
// for batch transmission to the control plane during the next pulse.
func (pm *PluginManager) BufferComplianceEvents(events []plugins.ComplianceEventBuffer) {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	for _, globalPlugin := range pm.globalDataPlugins {
		if globalPlugin.LoadedPlugin.BuiltinPlugin == nil {
			continue
		}
		if pulsePlugin, ok := globalPlugin.LoadedPlugin.BuiltinPlugin.(*plugins.AnalyticsPulsePlugin); ok {
			pulsePlugin.BufferComplianceEvents(events)
			return
		}
	}

	log.Debug().Int("count", len(events)).Msg("No analytics pulse plugin found for compliance events - events dropped")
}

// HasAnalyticsPulse reports whether the built-in analytics pulse plugin is
// loaded, that is whether this gateway sends its analytics to the control
// plane.
func (pm *PluginManager) HasAnalyticsPulse() bool {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	for _, globalPlugin := range pm.globalDataPlugins {
		if globalPlugin.LoadedPlugin == nil || globalPlugin.LoadedPlugin.BuiltinPlugin == nil {
			continue
		}
		if _, ok := globalPlugin.LoadedPlugin.BuiltinPlugin.(*plugins.AnalyticsPulsePlugin); ok {
			return true
		}
	}
	return false
}

// BufferToolCalls forwards tool operation calls to the built-in analytics pulse
// plugin for batch transmission to the control plane during the next pulse.
func (pm *PluginManager) BufferToolCalls(calls []plugins.ToolCallBuffer) {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	for _, globalPlugin := range pm.globalDataPlugins {
		if globalPlugin.LoadedPlugin.BuiltinPlugin == nil {
			continue
		}
		if pulsePlugin, ok := globalPlugin.LoadedPlugin.BuiltinPlugin.(*plugins.AnalyticsPulsePlugin); ok {
			pulsePlugin.BufferToolCalls(calls)
			return
		}
	}

	log.Debug().Int("count", len(calls)).Msg("No analytics pulse plugin found for tool calls - calls dropped")
}

// analyticsPulseLocked returns the built-in analytics pulse plugin, or nil.
// Caller holds pm.mu.
func (pm *PluginManager) analyticsPulseLocked() *plugins.AnalyticsPulsePlugin {
	for _, globalPlugin := range pm.globalDataPlugins {
		if globalPlugin.LoadedPlugin == nil || globalPlugin.LoadedPlugin.BuiltinPlugin == nil {
			continue
		}
		if pulsePlugin, ok := globalPlugin.LoadedPlugin.BuiltinPlugin.(*plugins.AnalyticsPulsePlugin); ok {
			return pulsePlugin
		}
	}
	return nil
}

// EnableAgentTracingCapture turns agent tracing capture on for the analytics
// pulse (Enterprise edge only, after its start gate). It reports whether a
// pulse plugin exists to carry the events; one loaded later is enabled too.
func (pm *PluginManager) EnableAgentTracingCapture(s plugins.CaptureSettings) bool {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	pm.agentTraceCapture = &s
	if p := pm.analyticsPulseLocked(); p != nil {
		p.EnableCapture(s)
		return true
	}
	return false
}

// EnableContextLedger lets the analytics pulse carry the context ledger's rows
// while on reports true. It returns whether a pulse plugin exists to do so.
func (pm *PluginManager) EnableContextLedger(on func() bool) bool {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	p := pm.analyticsPulseLocked()
	if p != nil {
		p.EnableLedger(on)
	}
	return p != nil
}

// BufferLedgerEntry hands a call's ledger rows to the analytics pulse plugin.
// It returns false when they were not taken.
func (pm *PluginManager) BufferLedgerEntry(e *capture.Entry) bool {
	pm.mu.RLock()
	p := pm.analyticsPulseLocked()
	pm.mu.RUnlock()
	return p != nil && p.BufferLedgerEntry(e)
}

// HoldLedgerEntry is BufferLedgerEntry for a call whose blocks' categories are
// still being found: its rows go out once release is called.
func (pm *PluginManager) HoldLedgerEntry(e *capture.Entry) (release func([]classify.Placement), ok bool) {
	pm.mu.RLock()
	p := pm.analyticsPulseLocked()
	pm.mu.RUnlock()
	if p == nil {
		return nil, false
	}
	return p.HoldLedgerEntry(e)
}

// BufferCaptureEvents forwards agent tracing capture events to the analytics
// pulse plugin. Without one (or with capture not enabled) they are dropped.
func (pm *PluginManager) BufferCaptureEvents(events []*agenttrace.Event) {
	pm.mu.RLock()
	p := pm.analyticsPulseLocked()
	pm.mu.RUnlock()
	if p != nil {
		p.BufferCaptureEvents(events)
	}
}

// executeDataCollectionPlugin executes a specific plugin for the given data type
func (pm *PluginManager) executeDataCollectionPlugin(ctx context.Context, plugin *GlobalPlugin, hookType string, data interface{}) error {
	// Check if this is a built-in plugin
	if plugin.LoadedPlugin.BuiltinPlugin != nil {
		return pm.executeBuiltinDataCollectionPlugin(ctx, plugin, hookType, data)
	}

	// Handle external plugins via gRPC
	switch hookType {
	case "proxy_log":
		if proxyData, ok := data.(*interfaces.ProxyLogData); ok {
			return pm.executeProxyLogPlugin(ctx, plugin, proxyData)
		}
	case "analytics":
		if analyticsData, ok := data.(*interfaces.AnalyticsData); ok {
			return pm.executeAnalyticsPlugin(ctx, plugin, analyticsData)
		}
	case "budget":
		if budgetData, ok := data.(*interfaces.BudgetUsageData); ok {
			return pm.executeBudgetUsagePlugin(ctx, plugin, budgetData)
		}
	}

	return fmt.Errorf("unsupported hook type: %s", hookType)
}

// executeBuiltinDataCollectionPlugin executes a built-in data collection plugin
func (pm *PluginManager) executeBuiltinDataCollectionPlugin(ctx context.Context, plugin *GlobalPlugin, hookType string, data interface{}) error {
	builtinPlugin := plugin.LoadedPlugin.BuiltinPlugin

	// Create plugin context
	pluginCtx := &interfaces.PluginContext{
		RequestID: "builtin-execution",
	}

	switch hookType {
	case "proxy_log":
		if proxyData, ok := data.(*interfaces.ProxyLogData); ok {
			_, err := builtinPlugin.HandleProxyLog(ctx, proxyData, pluginCtx)
			return err
		}
	case "analytics":
		if analyticsData, ok := data.(*interfaces.AnalyticsData); ok {
			_, err := builtinPlugin.HandleAnalytics(ctx, analyticsData, pluginCtx)
			return err
		}
	case "budget":
		if budgetData, ok := data.(*interfaces.BudgetUsageData); ok {
			_, err := builtinPlugin.HandleBudgetUsage(ctx, budgetData, pluginCtx)
			return err
		}
	}

	return fmt.Errorf("unsupported hook type for built-in plugin: %s", hookType)
}

// executeProxyLogPlugin executes proxy log data collection
func (pm *PluginManager) executeProxyLogPlugin(ctx context.Context, plugin *GlobalPlugin, data *interfaces.ProxyLogData) error {
	// Convert to protobuf request
	req := &pb.ProxyLogRequest{
		AppId:        uint32(data.AppID),
		UserId:       uint32(data.UserID),
		Vendor:       data.Vendor,
		RequestBody:  data.RequestBody,
		ResponseBody: data.ResponseBody,
		ResponseCode: int32(data.ResponseCode),
		Timestamp:    data.Timestamp.Unix(),
		RequestId:    data.RequestID,
		Context: &pb.PluginContext{
			RequestId: data.RequestID,
			AppId:     uint32(data.AppID),
			UserId:    uint32(data.UserID),
		},
	}

	resp, err := plugin.GRPCClient.HandleProxyLog(ctx, req)
	if err != nil {
		return err
	}

	if !resp.Success {
		return fmt.Errorf("plugin execution failed: %s", resp.ErrorMessage)
	}

	return nil
}

// executeAnalyticsPlugin executes analytics data collection
func (pm *PluginManager) executeAnalyticsPlugin(ctx context.Context, plugin *GlobalPlugin, data *interfaces.AnalyticsData) error {
	log.Debug().
		Str("plugin", plugin.Config.Name).
		Int("total_tokens", data.TotalTokens).
		Float64("cost", data.Cost).
		Str("model", data.ModelName).
		Msg("Executing analytics plugin with data")

	// Convert to protobuf request
	req := &pb.AnalyticsRequest{
		LlmId:                  uint32(data.LLMID),
		ModelName:              data.ModelName,
		Vendor:                 data.Vendor,
		PromptTokens:           int32(data.PromptTokens),
		ResponseTokens:         int32(data.ResponseTokens),
		CacheWritePromptTokens: int32(data.CacheWritePromptTokens),
		CacheReadPromptTokens:  int32(data.CacheReadPromptTokens),
		TotalTokens:            int32(data.TotalTokens),
		Cost:                   data.Cost,
		Currency:               data.Currency,
		AppId:                  uint32(data.AppID),
		UserId:                 uint32(data.UserID),
		Timestamp:              data.Timestamp.Unix(),
		ToolCalls:              int32(data.ToolCalls),
		Choices:                int32(data.Choices),
		RequestId:              data.RequestID,
		RequestKind:            data.RequestKind,
		DecisionQuestions:      int32(data.DecisionQuestions),
		DecisionRefusals:       int32(data.DecisionRefusals),
		ServiceTier:            data.ServiceTier,
		Context: &pb.PluginContext{
			RequestId:   data.RequestID,
			LlmId:       uint32(data.LLMID),
			AppId:       uint32(data.AppID),
			UserId:      uint32(data.UserID),
			Vendor:      data.Vendor,
			RequestKind: data.RequestKind,
		},
	}

	resp, err := plugin.GRPCClient.HandleAnalytics(ctx, req)
	if err != nil {
		return err
	}

	if !resp.Success {
		return fmt.Errorf("plugin execution failed: %s", resp.ErrorMessage)
	}

	return nil
}

// executeBudgetUsagePlugin executes budget usage data collection
func (pm *PluginManager) executeBudgetUsagePlugin(ctx context.Context, plugin *GlobalPlugin, data *interfaces.BudgetUsageData) error {
	log.Debug().
		Str("plugin", plugin.Config.Name).
		Int64("tokens_used", data.TokensUsed).
		Float64("cost", data.Cost).
		Uint("app_id", data.AppID).
		Msg("Executing budget usage plugin with data")

	// Convert to protobuf request
	req := &pb.BudgetUsageRequest{
		AppId:            uint32(data.AppID),
		LlmId:            uint32(data.LLMID),
		TokensUsed:       data.TokensUsed,
		Cost:             data.Cost,
		RequestsCount:    int32(data.RequestsCount),
		PromptTokens:     data.PromptTokens,
		CompletionTokens: data.CompletionTokens,
		PeriodStart:      data.PeriodStart.Unix(),
		PeriodEnd:        data.PeriodEnd.Unix(),
		Timestamp:        data.Timestamp.Unix(),
		RequestId:        data.RequestID,
		Context: &pb.PluginContext{
			RequestId: data.RequestID,
			AppId:     uint32(data.AppID),
		},
	}

	resp, err := plugin.GRPCClient.HandleBudgetUsage(ctx, req)
	if err != nil {
		return err
	}

	if !resp.Success {
		return fmt.Errorf("plugin execution failed: %s", resp.ErrorMessage)
	}

	return nil
}

// pluginHandlesHookType checks if a plugin handles the specified hook type
func (pm *PluginManager) pluginHandlesHookType(hookTypes []string, hookType string) bool {
	for _, ht := range hookTypes {
		if ht == hookType {
			return true
		}
	}
	return false
}

// UnloadGlobalPlugins unloads all global data collection plugins
func (pm *PluginManager) UnloadGlobalPlugins() {
	pm.stopGlobalDataPlugins()
}

// stopGlobalDataPlugins unloads the global data collection plugins and stops
// them: built-in ones through Shutdown (the analytics pulse sends what it
// still buffers to the control server), external ones by killing the process.
// The plugins are stopped outside the lock, since the pulse's final send is a
// network call.
func (pm *PluginManager) stopGlobalDataPlugins() {
	pm.mu.Lock()
	globals := pm.globalDataPlugins
	pm.globalDataPlugins = make(map[string]*GlobalPlugin)
	pm.dataCollectionHookTypes = make(map[string][]string)
	pm.mu.Unlock()

	for name, plugin := range globals {
		if plugin.LoadedPlugin != nil && plugin.LoadedPlugin.BuiltinPlugin != nil {
			if err := plugin.LoadedPlugin.BuiltinPlugin.Shutdown(); err != nil {
				log.Error().Err(err).Str("plugin", name).Msg("Failed to stop built-in data collection plugin")
			}
		}
		if plugin.Client != nil {
			plugin.Client.Kill()
		}
		log.Debug().Str("plugin", name).Msg("Unloaded global data collection plugin")
	}
}

// ShouldReplaceDatabaseStorage checks if any plugin is configured to replace database storage for the given hook type
func (pm *PluginManager) ShouldReplaceDatabaseStorage(hookType string) bool {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	for pluginName, hookTypes := range pm.dataCollectionHookTypes {
		if !pm.pluginHandlesHookType(hookTypes, hookType) {
			continue
		}

		globalPlugin, exists := pm.globalDataPlugins[pluginName]
		if !exists || !globalPlugin.IsHealthy {
			continue
		}

		// Check if this plugin is configured to replace database storage
		if globalPlugin.Config.ReplaceDatabase {
			return true
		}
	}

	return false
}

// GetGlobalPluginsForHookType returns all global plugins that handle the specified hook type
func (pm *PluginManager) GetGlobalPluginsForHookType(hookType string) []*GlobalPlugin {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	var plugins []*GlobalPlugin
	for pluginName, hookTypes := range pm.dataCollectionHookTypes {
		if !pm.pluginHandlesHookType(hookTypes, hookType) {
			continue
		}

		globalPlugin, exists := pm.globalDataPlugins[pluginName]
		if exists && globalPlugin.IsHealthy {
			plugins = append(plugins, globalPlugin)
		}
	}

	return plugins
}

// GetOCIClient returns the OCI client if available
func (pm *PluginManager) GetOCIClient() *ociplugins.OCIPluginClient {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	return pm.ociClient
}

// GetOCIStats returns OCI plugin statistics
func (pm *PluginManager) GetOCIStats() map[string]interface{} {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	stats := make(map[string]interface{})

	if pm.ociClient == nil {
		stats["enabled"] = false
		return stats
	}

	stats["enabled"] = true

	// Get cache size
	if cacheSize, err := pm.ociClient.GetCacheSize(); err == nil {
		stats["cache_size_bytes"] = cacheSize
	}

	// Get cached plugin count
	if cachedPlugins, err := pm.ociClient.ListCached(); err == nil {
		stats["cached_plugins_count"] = len(cachedPlugins)

		// Group by registry
		registryStats := make(map[string]int)
		archStats := make(map[string]int)

		for _, plugin := range cachedPlugins {
			registryStats[plugin.Reference.Registry]++
			archStats[plugin.Params.Architecture]++
		}

		stats["plugins_by_registry"] = registryStats
		stats["plugins_by_architecture"] = archStats
	}

	return stats
}

// ListCachedOCIPlugins returns all cached OCI plugins
func (pm *PluginManager) ListCachedOCIPlugins() ([]*ociplugins.LocalPlugin, error) {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	if pm.ociClient == nil {
		return nil, fmt.Errorf("OCI client not available")
	}

	return pm.ociClient.ListCached()
}

// PreFetchOCIPlugin pre-fetches an OCI plugin without loading it
func (pm *PluginManager) PreFetchOCIPlugin(command string) error {
	// No registry request for a source this gateway does not allow.
	if err := pm.SourcePolicy().Check(command); err != nil {
		return err
	}

	// Parse OCI reference
	ref, params, err := ociplugins.ParseOCICommand(command)
	if err != nil {
		return fmt.Errorf("failed to parse OCI command: %w", err)
	}
	// Nor for a registry the plugin host rule refuses.
	if err := ociplugins.CheckRegistryHost(ref); err != nil {
		return err
	}

	pm.mu.RLock()
	ociClient := pm.ociClient
	pm.mu.RUnlock()

	if ociClient == nil {
		return fmt.Errorf("OCI client not available")
	}

	// Fetch plugin (this will cache it)
	_, err = ociClient.FetchPlugin(context.Background(), ref, params)
	if err != nil {
		return fmt.Errorf("failed to pre-fetch OCI plugin: %w", err)
	}

	log.Debug().
		Str("reference", ref.FullReference()).
		Msg("OCI plugin pre-fetched successfully")

	return nil
}

// PrewarmAllPlugins loads plugins assigned to LLMs at startup to establish event subscriptions.
// This is called after SetEventBus to ensure plugins can subscribe to events.
// Only plugins that are actually assigned to LLMs on this edge are loaded.
func (pm *PluginManager) PrewarmAllPlugins(ctx context.Context) error {
	log.Debug().Msg("Starting plugin pre-warming for event subscriptions")

	desiredState, err := pm.getDesiredPluginState()
	if err != nil {
		log.Error().Err(err).Msg("Failed to get desired plugin state for pre-warming")
		return fmt.Errorf("failed to get desired plugin state for pre-warming: %w", err)
	}

	pluginsToLoad := make([]PluginData, 0, len(desiredState))
	for _, p := range desiredState {
		pluginsToLoad = append(pluginsToLoad, p)
	}

	log.Debug().Int("unique_plugins", len(pluginsToLoad)).Msg("Found unique plugins to pre-warm")

	var loadedCount int
	var preWarmErrors []error

	for _, plugin := range pluginsToLoad {
		// Skip plugins that are already loaded
		pm.mu.RLock()
		_, exists := pm.loadedPlugins[plugin.ID]
		pm.mu.RUnlock()

		if exists {
			log.Debug().
				Uint("plugin_id", plugin.ID).
				Str("plugin_name", plugin.Name).
				Msg("Plugin already loaded, skipping pre-warm")
			continue
		}

		log.Debug().
			Uint("plugin_id", plugin.ID).
			Str("plugin_name", plugin.Name).
			Str("command", plugin.Command).
			Msg("Pre-warming plugin for event subscriptions")

		// Load the plugin - this will start the session loop and trigger OnSessionReady
		startTime := time.Now()
		_, err := pm.loadPluginNamed(plugin.ID, plugin.Name)
		if err != nil {
			log.Error().
				Uint("plugin_id", plugin.ID).
				Str("plugin_name", plugin.Name).
				Err(err).
				Msg("Failed to pre-warm plugin")
			preWarmErrors = append(preWarmErrors, fmt.Errorf("plugin %d (%s): %w", plugin.ID, plugin.Name, err))
		} else {
			loadedCount++
			log.Debug().
				Uint("plugin_id", plugin.ID).
				Str("plugin_name", plugin.Name).
				Dur("load_time", time.Since(startTime)).
				Msg("Plugin pre-warmed successfully")
		}
	}

	if len(preWarmErrors) > 0 {
		log.Warn().
			Int("total_plugins", len(pluginsToLoad)).
			Int("loaded_plugins", loadedCount).
			Int("failed_plugins", len(preWarmErrors)).
			Msg("Plugin pre-warming completed with some errors")
	} else {
		log.Info().
			Int("plugins_prewarmed", loadedCount).
			Int("desired_plugins", len(pluginsToLoad)).
			Msg("Plugin pre-warming completed successfully - event subscriptions should be active")
	}

	return nil
}

// PreWarmOCIPlugins pre-warms all OCI plugins found in the database
func (pm *PluginManager) PreWarmOCIPlugins(ctx context.Context) error {
	log.Debug().Msg("Starting OCI plugin pre-warming")

	if pm.ociClient == nil {
		log.Debug().Msg("OCI client not available, skipping OCI plugin pre-warming")
		return nil
	}
	if pm.SourcePolicy().Check("oci://") != nil {
		log.Info().Msg("OCI plugins are not allowed by PLUGINS_ALLOWED_SOURCES, skipping OCI plugin pre-warming")
		return nil
	}

	// Get all plugins from database
	allPlugins, err := pm.service.GetAllPlugins()
	if err != nil {
		log.Error().Err(err).Msg("Failed to get plugins for pre-warming")
		return fmt.Errorf("failed to get plugins for pre-warming: %w", err)
	}

	var ociPluginCount int
	var preWarmErrors []error

	// Pre-warm OCI plugins that have gateway-supported hook types
	for _, plugin := range allPlugins {
		if plugin_security.SourceOf(plugin.Command) != plugin_security.SourceOCI {
			continue
		}

		// Skip plugins that only declare Studio-only hooks (studio_ui, agent, object_hooks)
		if !plugin.HasAnySupportedGatewayHook() {
			log.Debug().
				Uint("plugin_id", plugin.ID).
				Str("plugin_name", plugin.Name).
				Str("hook_type", plugin.HookType).
				Msg("Skipping OCI pre-warm for non-gateway plugin")
			continue
		}

		ociPluginCount++

		log.Debug().
			Uint("plugin_id", plugin.ID).
			Str("plugin_name", plugin.Name).
			Str("command", plugin.Command).
			Msg("Pre-warming OCI plugin")

		// Mark as loading during pre-warming
		pm.updatePluginHealthSafe(plugin.ID, plugin, PluginStatusLoading, nil, 0)

		// Pre-fetch the plugin
		startTime := time.Now()
		if err := pm.PreFetchOCIPlugin(plugin.Command); err != nil {
			log.Error().
				Uint("plugin_id", plugin.ID).
				Str("plugin_name", plugin.Name).
				Err(err).
				Msg("Failed to pre-warm OCI plugin")

			pm.updatePluginHealthSafe(plugin.ID, plugin, PluginStatusFailed, err, time.Since(startTime))
			preWarmErrors = append(preWarmErrors, fmt.Errorf("plugin %d (%s): %w", plugin.ID, plugin.Name, err))
		} else {
			log.Debug().
				Uint("plugin_id", plugin.ID).
				Str("plugin_name", plugin.Name).
				Dur("pre_warm_time", time.Since(startTime)).
				Msg("OCI plugin pre-warmed successfully")

			pm.updatePluginHealthSafe(plugin.ID, plugin, PluginStatusReady, nil, time.Since(startTime))
		}
	}

	if len(preWarmErrors) > 0 {
		log.Error().
			Int("total_oci_plugins", ociPluginCount).
			Int("failed_plugins", len(preWarmErrors)).
			Msg("OCI plugin pre-warming completed with errors")
		return fmt.Errorf("failed to pre-warm %d out of %d OCI plugins", len(preWarmErrors), ociPluginCount)
	}

	log.Debug().
		Int("oci_plugins_prewarmed", ociPluginCount).
		Msg("OCI plugin pre-warming completed successfully")

	return nil
}

// updatePluginHealthSafe updates the health status for a plugin with internal locking
func (pm *PluginManager) updatePluginHealthSafe(pluginID uint, pluginData PluginData, status PluginStatus, err error, loadTime time.Duration) {
	pm.mu.Lock()
	defer pm.mu.Unlock()

	pm.updatePluginHealthUnsafe(pluginID, pluginData, status, err, loadTime)
}

// updatePluginHealth updates the health status for a plugin (assumes lock is held)
func (pm *PluginManager) updatePluginHealth(pluginID uint, pluginData PluginData, status PluginStatus, err error, loadTime time.Duration) {
	pm.updatePluginHealthUnsafe(pluginID, pluginData, status, err, loadTime)
}

// updatePluginHealthUnsafe updates the health status for a plugin (no locking - assumes lock is held)
func (pm *PluginManager) updatePluginHealthUnsafe(pluginID uint, pluginData PluginData, status PluginStatus, err error, loadTime time.Duration) {

	health := &PluginHealthStatus{
		ID:          pluginID,
		Name:        pluginData.Name,
		Command:     pluginData.Command,
		HookType:    pluginData.HookType,
		Status:      status,
		LastAttempt: time.Now(),
		IsOCI:       plugin_security.SourceOf(pluginData.Command) == plugin_security.SourceOCI,
		LoadTime:    loadTime,
	}

	if err != nil {
		health.ErrorMessage = err.Error()
	}

	// For OCI plugins, check if cached
	if health.IsOCI && pm.ociClient != nil {
		if ref, params, parseErr := ociplugins.ParseOCICommand(pluginData.Command); parseErr == nil {
			health.IsCached = pm.ociClient.HasPlugin(ref.Digest, params.Architecture)
		}
	}

	pm.pluginHealth[pluginID] = health

	log.Debug().
		Uint("plugin_id", pluginID).
		Str("plugin_name", pluginData.Name).
		Str("status", string(status)).
		Bool("is_oci", health.IsOCI).
		Bool("is_cached", health.IsCached).
		Msg("Plugin health status updated")
}

// GetPluginHealth returns health status for all tracked plugins
func (pm *PluginManager) GetPluginHealth() map[uint]*PluginHealthStatus {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	// Return a copy to avoid concurrent access issues
	health := make(map[uint]*PluginHealthStatus)
	for id, status := range pm.pluginHealth {
		statusCopy := *status
		health[id] = &statusCopy
	}

	return health
}

// IsAllPluginsReady checks if all tracked plugins are ready
func (pm *PluginManager) IsAllPluginsReady() bool {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	for _, health := range pm.pluginHealth {
		if health.Status == PluginStatusFailed || health.Status == PluginStatusLoading {
			return false
		}
	}

	return true
}

// PluginNotReady names a plugin that has failed to load or is still loading.
// It carries no command or error text: it is shown on the unauthenticated
// /ready, and those can hold paths, registry hosts and signature details.
type PluginNotReady struct {
	ID     uint         `json:"id"`
	Name   string       `json:"name"`
	Status PluginStatus `json:"status"`
}

// PluginsNotReady returns the plugins that have failed to load or are still
// loading, by ID. It is never nil, so it encodes as an empty JSON list when
// every plugin is ready.
func (pm *PluginManager) PluginsNotReady() []PluginNotReady {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	notReady := []PluginNotReady{}
	for id, health := range pm.pluginHealth {
		if health.Status == PluginStatusFailed || health.Status == PluginStatusLoading {
			notReady = append(notReady, PluginNotReady{ID: id, Name: health.Name, Status: health.Status})
		}
	}
	slices.SortFunc(notReady, func(a, b PluginNotReady) int { return cmp.Compare(a.ID, b.ID) })
	return notReady
}

// GetPluginHealthSummary returns a summary of plugin health
func (pm *PluginManager) GetPluginHealthSummary() map[string]interface{} {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	summary := map[string]interface{}{
		"total_plugins":      len(pm.pluginHealth),
		"ready_plugins":      0,
		"loading_plugins":    0,
		"failed_plugins":     0,
		"unknown_plugins":    0,
		"oci_plugins":        0,
		"cached_oci_plugins": 0,
	}

	for _, health := range pm.pluginHealth {
		switch health.Status {
		case PluginStatusReady:
			summary["ready_plugins"] = summary["ready_plugins"].(int) + 1
		case PluginStatusLoading:
			summary["loading_plugins"] = summary["loading_plugins"].(int) + 1
		case PluginStatusFailed:
			summary["failed_plugins"] = summary["failed_plugins"].(int) + 1
		case PluginStatusUnknown:
			summary["unknown_plugins"] = summary["unknown_plugins"].(int) + 1
		}

		if health.IsOCI {
			summary["oci_plugins"] = summary["oci_plugins"].(int) + 1
			if health.IsCached {
				summary["cached_oci_plugins"] = summary["cached_oci_plugins"].(int) + 1
			}
		}
	}

	summary["all_ready"] = summary["failed_plugins"].(int) == 0 && summary["loading_plugins"].(int) == 0

	return summary
}

// Session lengths. While the plugin has not connected to its service
// broker, sessions are short so that a fresh broker ID is offered often: a
// plugin built before 2.3 dials lazily, retrying for about 25 s and reading
// the current broker ID on each attempt, and can only connect within five
// seconds of the host accepting on an ID, so it connects on the first host
// call that overlaps a renewal. After fastUnconnectedRenewals short sessions
// (about five minutes) a plugin that still makes no host calls gets normal
// sessions, each still on a fresh ID so that a late first call can connect.
const (
	sessionTimeoutMs            = int32(30000)
	unconnectedSessionTimeoutMs = int32(10000)
	fastUnconnectedRenewals     = 30
)

// sessionTimeout is the length of a renewal's session: short while the
// plugin has not connected to brokerID, for the first
// fastUnconnectedRenewals renewals.
func sessionTimeout(client *MicrogatewayPluginClient, brokerID uint32, renewal int) int32 {
	if brokerID != 0 && !client.BrokerConnected(brokerID) && renewal < fastUnconnectedRenewals {
		return unconnectedSessionTimeoutMs
	}
	return sessionTimeoutMs
}

// renewSessionBroker returns the broker ID for the plugin's next session.
// go-plugin hands a plugin a broker ID's connection info once, when the host
// accepts on it, and keeps it only five seconds, so a plugin whose SDK
// dials lazily (every plugin built before AI Studio 2.3) and whose first
// host call came later could never reach host services. When the plugin
// has not connected to the current brokered server, this sets up a fresh
// one on a new ID, stops the unused one, and the next OpenSession hands the
// plugin the new ID (the SDK drops its client when the ID changes and dials
// the new one).
func (pm *PluginManager) renewSessionBroker(pluginID uint, client *MicrogatewayPluginClient, current uint32, renewal int) uint32 {
	if current == 0 || client.BrokerConnected(current) {
		return current
	}
	pm.mu.RLock()
	mgmt, events := pm.managementServer, pm.eventServer
	pm.mu.RUnlock()
	if mgmt == nil {
		return current
	}
	var (
		next uint32
		err  error
	)
	if events != nil {
		next, err = client.SetupServiceBrokerWithEvents(pluginID, mgmt, events)
	} else {
		next, err = client.SetupServiceBroker(pluginID, mgmt)
	}
	if err != nil {
		log.Warn().Err(err).Uint("plugin_id", pluginID).Msg("Could not set up a fresh service broker for the plugin")
		return current
	}
	client.StopBroker(current)
	ev := log.Debug()
	if renewal <= 3 || renewal == fastUnconnectedRenewals {
		ev = log.Info()
	}
	ev.Uint("plugin_id", pluginID).
		Uint32("old_broker_id", current).
		Uint32("broker_id", next).
		Msg("Plugin has not connected to its service broker; serving it on a fresh broker ID")
	return next
}

// sessionStopTimeout bounds how long UnloadPlugin waits for the plugin's
// session loop to end. Everything the loop waits for ends with its context, so
// it normally takes no time.
var sessionStopTimeout = 5 * time.Second

// pluginSession is one run of runPluginSessionLoop. It is registered when the
// plugin is stored, before the loop's goroutine starts, so that an unload
// always finds it.
type pluginSession struct {
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{} // closed when the loop has ended
}

// addPluginSession registers a session for the plugin; call it with pm.mu
// held and then start runPluginSessionLoop with it.
func (pm *PluginManager) addPluginSession(pluginID uint) *pluginSession {
	ctx, cancel := context.WithCancel(context.Background())
	session := &pluginSession{ctx: ctx, cancel: cancel, done: make(chan struct{})}
	pm.pluginSessions[pluginID] = session
	return session
}

// stop tells the loop to end; a nil session has none.
func (s *pluginSession) stop() {
	if s != nil {
		s.cancel()
	}
}

// wait reports whether the loop ended within timeout.
func (s *pluginSession) wait(timeout time.Duration) bool {
	if s == nil {
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-s.done:
		return true
	case <-timer.C:
		return false
	}
}

// runPluginSessionLoop runs the session loop for a plugin.
// This keeps calling OpenSession in a loop to maintain broker connectivity.
// The loop exits when the session is explicitly closed or the plugin is unloaded.
func (pm *PluginManager) runPluginSessionLoop(session *pluginSession, pluginID uint, client *MicrogatewayPluginClient, brokerID uint32) {
	defer close(session.done)
	defer session.cancel()
	ctx := session.ctx

	defer func() {
		pm.mu.Lock()
		// After a reload the entry is the new loop's.
		if pm.pluginSessions[pluginID] == session {
			delete(pm.pluginSessions, pluginID)
		}
		pm.mu.Unlock()
	}()

	log.Debug().
		Uint("plugin_id", pluginID).
		Uint32("broker_id", brokerID).
		Msg("Starting plugin session loop")

	for renewal := 0; ; renewal++ {
		select {
		case <-ctx.Done():
			log.Debug().
				Uint("plugin_id", pluginID).
				Msg("Plugin session loop cancelled")
			return
		default:
		}

		if renewal > 0 {
			brokerID = pm.renewSessionBroker(pluginID, client, brokerID, renewal)
		}

		log.Debug().
			Uint("plugin_id", pluginID).
			Uint32("broker_id", brokerID).
			Msg("Calling OpenSession RPC on plugin")

		// Call OpenSession - this blocks until timeout or explicit close.
		// Sessions are short while the plugin has not connected.
		timeoutMs := sessionTimeout(client, brokerID, renewal)
		resp, err := client.OpenSession(ctx, &pb.OpenSessionRequest{
			ServiceBrokerId: brokerID,
			PluginId:        uint32(pluginID),
			TimeoutMs:       timeoutMs,
		})

		log.Debug().
			Uint("plugin_id", pluginID).
			Bool("resp_nil", resp == nil).
			Bool("err_nil", err == nil).
			Msg("OpenSession RPC returned")

		if err != nil {
			// Check if context was cancelled
			select {
			case <-ctx.Done():
				log.Debug().
					Uint("plugin_id", pluginID).
					Msg("Plugin session loop cancelled during OpenSession")
				return
			default:
			}

			log.Error().
				Uint("plugin_id", pluginID).
				Err(err).
				Msg("❌ OpenSession failed, retrying after delay")

			// Wait before retrying on error
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			continue
		}

		// Check close reason
		switch resp.CloseReason {
		case pb.OpenSessionResponse_TIMEOUT:
			// Normal timeout - immediately re-open session
			log.Debug().
				Uint("plugin_id", pluginID).
				Str("session_id", resp.SessionId).
				Msg("Plugin session timed out, renewing")
			continue

		case pb.OpenSessionResponse_EXPLICIT_CLOSE:
			// Session was explicitly closed - exit loop
			log.Debug().
				Uint("plugin_id", pluginID).
				Str("session_id", resp.SessionId).
				Msg("Plugin session explicitly closed, exiting session loop")
			return

		case pb.OpenSessionResponse_PLUGIN_ERROR:
			// Plugin error - log and retry
			log.Warn().
				Uint("plugin_id", pluginID).
				Str("session_id", resp.SessionId).
				Str("error", resp.ErrorMessage).
				Msg("Plugin session error, retrying after delay")

			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			continue

		default:
			// Unknown reason - log and continue
			log.Debug().
				Uint("plugin_id", pluginID).
				Str("session_id", resp.SessionId).
				Int32("close_reason", int32(resp.CloseReason)).
				Msg("Plugin session closed with unknown reason, renewing")
			continue
		}
	}
}

// closePluginSession tells a plugin during unload that its session is over
func (pm *PluginManager) closePluginSession(pluginID uint, client *MicrogatewayPluginClient) {
	// Call CloseSession to notify the plugin
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := client.CloseSession(ctx, &pb.CloseSessionRequest{
		Reason: "unload",
	})
	if err != nil {
		log.Debug().
			Uint("plugin_id", pluginID).
			Err(err).
			Msg("Failed to close plugin session (may have already ended)")
	} else {
		log.Debug().
			Uint("plugin_id", pluginID).
			Msg("Plugin session closed")
	}
}

// --- Custom Endpoint Registration & Dispatch ---

// validHTTPMethods is the set of HTTP methods that plugin endpoints may declare.
var validHTTPMethods = map[string]bool{
	"GET": true, "POST": true, "PUT": true, "DELETE": true,
	"PATCH": true, "OPTIONS": true, "HEAD": true,
}

// fetchPluginEndpoints queries a plugin for its custom endpoint registrations via gRPC.
// This performs a blocking network call and must NOT be called while holding pm.mu.
// Returns nil if the plugin does not implement custom endpoints or has no registrations.
func (pm *PluginManager) fetchPluginEndpoints(pluginID uint, lp *LoadedPlugin) []*EndpointRoute {
	if lp.GRPCClient == nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	resp, err := lp.GRPCClient.GetEndpointRegistrations(ctx, &pb.GetEndpointRegistrationsRequest{})
	if err != nil {
		log.Debug().
			Uint("plugin_id", pluginID).
			Str("plugin_name", lp.Name).
			Err(err).
			Msg("Plugin does not provide custom endpoint registrations (OK)")
		return nil
	}

	if len(resp.Registrations) == 0 {
		return nil
	}

	// Resolve slug from plugin config
	slug := ""
	if lp.Config != nil {
		if s, ok := lp.Config["slug"].(string); ok && s != "" {
			slug = s
		}
	}
	if slug == "" {
		log.Warn().
			Uint("plugin_id", pluginID).
			Str("plugin_name", lp.Name).
			Msg("Plugin has endpoint registrations but no 'slug' in config — endpoints will not be reachable. Set config.slug to the desired URL path component.")
		return nil
	}

	log.Debug().
		Uint("plugin_id", pluginID).
		Str("plugin_name", lp.Name).
		Str("slug", slug).
		Int("registrations", len(resp.Registrations)).
		Msg("Fetched custom plugin endpoint registrations")

	var routes []*EndpointRoute
	for _, reg := range resp.Registrations {
		if !isValidEndpointPath(reg.Path) {
			log.Warn().
				Uint("plugin_id", pluginID).
				Str("path", reg.Path).
				Msg("Skipping invalid endpoint path from plugin")
			continue
		}

		methods := validateHTTPMethods(reg.Methods)
		if len(methods) == 0 {
			log.Warn().
				Uint("plugin_id", pluginID).
				Str("path", reg.Path).
				Msg("Skipping endpoint registration with no valid HTTP methods — plugin must explicitly declare methods")
			continue
		}

		routes = append(routes, &EndpointRoute{
			PluginID:       pluginID,
			PluginName:     lp.Name,
			PluginSlug:     slug,
			Path:           reg.Path,
			Methods:        methods,
			RequireAuth:    reg.RequireAuth,
			StreamResponse: reg.StreamResponse,
			Description:    reg.Description,
			Metadata:       reg.Metadata,
		})
	}
	return routes
}

// storePluginEndpoints writes pre-fetched routes into the routing tables.
// Assumes pm.mu write lock is held by the caller.
func (pm *PluginManager) storePluginEndpoints(pluginID uint, routes []*EndpointRoute) {
	for _, route := range routes {
		for _, method := range route.Methods {
			key := endpointRouteKey(method, route.PluginSlug, route.Path)
			pm.endpointRoutes[key] = route
		}
		pm.pluginEndpoints[pluginID] = append(pm.pluginEndpoints[pluginID], route)

		log.Debug().
			Uint("plugin_id", pluginID).
			Str("slug", route.PluginSlug).
			Str("path", route.Path).
			Strs("methods", route.Methods).
			Msg("Registered custom plugin endpoint")
	}
}

// unregisterPluginEndpoints removes all endpoint routes for a given plugin.
// Assumes pm.mu is held by the caller.
func (pm *PluginManager) unregisterPluginEndpoints(pluginID uint) {
	routes, exists := pm.pluginEndpoints[pluginID]
	if !exists {
		return
	}

	pluginName := ""
	if lp, ok := pm.loadedPlugins[pluginID]; ok {
		pluginName = lp.Name
	}

	for _, route := range routes {
		for _, method := range route.Methods {
			key := endpointRouteKey(method, route.PluginSlug, route.Path)
			delete(pm.endpointRoutes, key)
		}
	}
	delete(pm.pluginEndpoints, pluginID)

	log.Debug().
		Uint("plugin_id", pluginID).
		Str("plugin_name", pluginName).
		Int("routes_removed", len(routes)).
		Msg("Unregistered custom plugin endpoints")
}

// RefreshAllEndpoints re-queries every loaded plugin for endpoint registrations.
// This is useful after a bulk config reload.
// gRPC calls are performed outside the lock to avoid blocking request routing.
func (pm *PluginManager) RefreshAllEndpoints() {
	// Phase 1: snapshot loaded plugins under read lock (no I/O)
	pm.mu.RLock()
	type pluginSnapshot struct {
		id     uint
		plugin *LoadedPlugin
	}
	snapshots := make([]pluginSnapshot, 0, len(pm.loadedPlugins))
	for id, lp := range pm.loadedPlugins {
		snapshots = append(snapshots, pluginSnapshot{id: id, plugin: lp})
	}
	pm.mu.RUnlock()

	// Phase 2: fetch registrations outside lock (blocking gRPC, potentially slow)
	type fetchResult struct {
		pluginID uint
		routes   []*EndpointRoute
	}
	var results []fetchResult
	for _, snap := range snapshots {
		routes := pm.fetchPluginEndpoints(snap.id, snap.plugin)
		if len(routes) > 0 {
			results = append(results, fetchResult{pluginID: snap.id, routes: routes})
		}
	}

	// Phase 3: swap route tables under write lock (fast, no I/O)
	pm.mu.Lock()
	pm.endpointRoutes = make(map[string]*EndpointRoute)
	pm.pluginEndpoints = make(map[uint][]*EndpointRoute)
	for _, res := range results {
		pm.storePluginEndpoints(res.pluginID, res.routes)
	}
	pm.mu.Unlock()

	log.Debug().
		Int("total_routes", len(pm.endpointRoutes)).
		Int("plugins_with_endpoints", len(pm.pluginEndpoints)).
		Msg("Refreshed all plugin endpoint registrations")
}

// getDesiredPluginState queries the database for all plugins that should be active
// on this gateway (LLM-associated + standalone endpoint plugins) and returns a map
// of pluginID -> PluginData. Returns an error if any database query fails, to avoid
// operating on partial state.
func (pm *PluginManager) getDesiredPluginState() (map[uint]PluginData, error) {
	plugins, err := pm.service.GetAllActiveGatewayPlugins()
	if err != nil {
		return nil, fmt.Errorf("failed to get desired plugin state: %w", err)
	}

	result := make(map[uint]PluginData, len(plugins))
	for _, p := range plugins {
		result[p.ID] = p
	}
	return result, nil
}

// loadedPluginState is what a loaded plugin was loaded with, for
// ReconcilePlugins to compare with what the gateway's database now says.
type loadedPluginState struct {
	Command           string
	Checksum          string
	RawConfig         []byte
	AllowInternalHost bool
}

// pluginReload is a loaded plugin the reconcile reloads, and which of its
// loaded properties changed.
type pluginReload struct {
	ID      uint
	Changed []string
}

// diffPluginStates compares the loaded plugins with the desired ones: those
// no longer desired are unloaded, those whose command, checksum, config or
// allow-internal-host switch changed are reloaded, in ID order. Plugins that
// are desired and not loaded are left to the pre-warm.
//
// The command is compared as the exact string the plugin was loaded from. A
// new file path, grpc:// address, OCI digest or OCI query parameter is a
// change. An OCI reference by tag alone whose tag was moved to another image
// is not: nothing in the command says so (use digests, as the marketplace
// does).
func diffPluginStates(loaded map[uint]loadedPluginState, desired map[uint]PluginData) (toUnload []uint, toReload []pluginReload) {
	for id, state := range loaded {
		want, exists := desired[id]
		if !exists {
			toUnload = append(toUnload, id)
			continue
		}
		var changed []string
		if state.Command != want.Command {
			changed = append(changed, "command")
		}
		if state.Checksum != want.Checksum {
			changed = append(changed, "checksum")
		}
		if !bytes.Equal(state.RawConfig, want.Config) {
			changed = append(changed, "config")
		}
		if state.AllowInternalHost != want.AllowInternalHost {
			changed = append(changed, "allow_internal_host")
		}
		if len(changed) > 0 {
			toReload = append(toReload, pluginReload{ID: id, Changed: changed})
		}
	}
	slices.Sort(toUnload)
	slices.SortFunc(toReload, func(a, b pluginReload) int { return cmp.Compare(a.ID, b.ID) })
	return toUnload, toReload
}

// ReconcilePlugins compares currently loaded plugins with the database state and
// reconciles differences: unloads removed plugins, reloads changed plugins, loads
// new plugins, and refreshes endpoint registrations. Call this after a configuration
// sync to ensure running plugin processes match the latest snapshot.
func (pm *PluginManager) ReconcilePlugins(ctx context.Context) error {
	pm.reconcileMu.Lock()
	defer pm.reconcileMu.Unlock()

	log.Info().Msg("Starting plugin reconciliation after configuration sync")

	// Phase 1: Snapshot currently loaded (non-global, non-builtin) plugins
	pm.mu.RLock()
	loadedStates := make(map[uint]loadedPluginState, len(pm.loadedPlugins))
	for id, lp := range pm.loadedPlugins {
		if lp.IsGlobal || lp.BuiltinPlugin != nil {
			continue
		}
		loadedStates[id] = loadedPluginState{
			Command:           lp.Command,
			Checksum:          lp.Checksum,
			RawConfig:         lp.RawConfig,
			AllowInternalHost: lp.AllowInternalHost,
		}
	}
	pm.mu.RUnlock()

	// Phase 2: Build desired state from database (abort on any DB error)
	desiredPlugins, err := pm.getDesiredPluginState()
	if err != nil {
		return fmt.Errorf("reconcile aborted: %w", err)
	}

	pm.pruneLoadFailures(desiredPlugins)

	// Phase 3: Compute diff
	toUnload, toReload := diffPluginStates(loadedStates, desiredPlugins)

	log.Info().
		Int("to_unload", len(toUnload)).
		Int("to_reload", len(toReload)).
		Int("loaded_count", len(loadedStates)).
		Int("desired_count", len(desiredPlugins)).
		Msg("Plugin reconciliation diff computed")

	// Phase 4: Apply changes

	for _, id := range toUnload {
		log.Info().Uint("plugin_id", id).Msg("Unloading removed plugin")
		if err := pm.UnloadPlugin(id); err != nil {
			log.Error().Uint("plugin_id", id).Err(err).Msg("Failed to unload removed plugin")
		}
	}

	for _, change := range toReload {
		// What changed, never the values: a command or a config may hold
		// credentials.
		log.Info().Uint("plugin_id", change.ID).Str("plugin_name", desiredPlugins[change.ID].Name).
			Strs("changed", change.Changed).Msg("Reloading changed plugin")
		// The old process is stopped first, then the plugin is loaded as on
		// a first load, with every check of one (allowed sources, path,
		// internal hosts, OCI fetch and signature). When that fails the old
		// process stays stopped: nothing serves from a binary AI Studio no
		// longer names.
		if err := pm.ReloadPlugin(change.ID); err != nil {
			log.Error().Uint("plugin_id", change.ID).Str("plugin_name", desiredPlugins[change.ID].Name).
				Strs("changed", change.Changed).Err(err).
				Msg("Failed to reload changed plugin; its previous process is stopped and it is not loaded")
		}
	}

	// Load new plugins (PrewarmAllPlugins skips already-loaded)
	if err := pm.PrewarmAllPlugins(ctx); err != nil {
		log.Warn().Err(err).Msg("Some new plugins failed to load during reconciliation")
	}

	// Refresh endpoint routing table
	pm.RefreshAllEndpoints()

	log.Info().Msg("Plugin reconciliation completed")
	return nil
}

// GetEndpointRoute looks up a route for the given HTTP method, plugin name, and sub-path.
// Returns nil when no matching route is found.
func (pm *PluginManager) GetEndpointRoute(method, pluginName, subPath string) *EndpointRoute {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	// Try exact match first
	key := endpointRouteKey(method, pluginName, subPath)
	if route, ok := pm.endpointRoutes[key]; ok {
		return route
	}

	// Try wildcard match: the plugin registered "/*"
	wildcardKey := endpointRouteKey(method, pluginName, "/*")
	if route, ok := pm.endpointRoutes[wildcardKey]; ok {
		return route
	}

	return nil
}

// HandleEndpointRequest dispatches a unary endpoint request to the appropriate plugin.
func (pm *PluginManager) HandleEndpointRequest(ctx context.Context, pluginID uint, req *pb.EndpointRequest) (*pb.EndpointResponse, error) {
	pm.mu.RLock()
	lp, exists := pm.loadedPlugins[pluginID]
	pm.mu.RUnlock()

	if !exists {
		return nil, fmt.Errorf("plugin %d is not loaded", pluginID)
	}

	if lp.GRPCClient == nil {
		return nil, fmt.Errorf("plugin %d has no gRPC client", pluginID)
	}

	return lp.GRPCClient.HandleEndpointRequest(ctx, req)
}

// HandleEndpointRequestStream dispatches a streaming endpoint request to the appropriate plugin.
func (pm *PluginManager) HandleEndpointRequestStream(ctx context.Context, pluginID uint, req *pb.EndpointRequest) (interface {
	Recv() (*pb.EndpointResponseChunk, error)
}, error) {
	pm.mu.RLock()
	lp, exists := pm.loadedPlugins[pluginID]
	pm.mu.RUnlock()

	if !exists {
		return nil, fmt.Errorf("plugin %d is not loaded", pluginID)
	}

	if lp.GRPCClient == nil {
		return nil, fmt.Errorf("plugin %d has no gRPC client", pluginID)
	}

	return lp.GRPCClient.HandleEndpointRequestStream(ctx, req)
}

// --- Endpoint helper functions ---

// endpointRouteKey builds the map key used for endpoint route lookups.
func endpointRouteKey(method, pluginName, path string) string {
	return strings.ToUpper(method) + ":" + pluginName + path
}

// ParsePluginEndpointPath splits a request path of the form /plugins/{pluginName}/...
// into the plugin name (slug) and the remaining sub-path.
// Returns ("", "", false) when the path does not match the expected prefix.
func ParsePluginEndpointPath(fullPath string) (pluginName string, subPath string, ok bool) {
	trimmed := strings.TrimPrefix(fullPath, "/plugins/")
	if trimmed == fullPath {
		return "", "", false
	}

	slashIdx := strings.Index(trimmed, "/")
	if slashIdx < 0 {
		if trimmed == "" {
			return "", "", false
		}
		return trimmed, "/", true
	}

	pluginName = trimmed[:slashIdx]
	subPath = trimmed[slashIdx:]

	if pluginName == "" {
		return "", "", false
	}

	return pluginName, subPath, true
}

// isValidEndpointPath checks that a registration path is safe and well-formed.
func isValidEndpointPath(path string) bool {
	if path == "" {
		return false
	}
	// Must start with /
	if path[0] != '/' {
		return false
	}
	// Reject directory traversal
	if strings.Contains(path, "..") {
		return false
	}
	return true
}

// validateHTTPMethods filters a list of methods to only those that are valid HTTP methods.
func validateHTTPMethods(methods []string) []string {
	var valid []string
	for _, m := range methods {
		upper := strings.ToUpper(m)
		if validHTTPMethods[upper] {
			valid = append(valid, upper)
		}
	}
	return valid
}

// SplitPathSegments splits a path like "/users/123/profile" into ["users", "123", "profile"].
func SplitPathSegments(path string) []string {
	trimmed := strings.Trim(path, "/")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "/")
}
