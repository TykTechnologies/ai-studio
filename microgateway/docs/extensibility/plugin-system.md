# How Plugins Work

The microgateway features an extensible plugin system based on HashiCorp's go-plugin framework, allowing custom functionality through secure, isolated plugin processes.

## Overview

Plugin system features:
- **Process Isolation**: Plugins run as separate processes for security and stability
- **gRPC Communication**: High-performance inter-process communication
- **Multiple Hook Types**: Various integration points throughout request lifecycle
- **Hot Loading**: Dynamic plugin loading without service restart
- **OCI Distribution**: Industry-standard plugin distribution via container registries
- **Command Validation**: Plugin commands are checked for path traversal and internal addresses

## Plugin Architecture

### Plugin Process Model
```
┌─────────────────┐    gRPC    ┌─────────────────┐
│   Microgateway  │ ◄────────► │   Plugin Process │
│   (Host)        │            │   (Binary)       │
└─────────────────┘            └─────────────────┘
```

The microgateway (host) communicates with plugins (separate processes) via gRPC:
- **Host Process**: Main microgateway service
- **Plugin Process**: Independent binary implementing plugin interface
- **gRPC Protocol**: Versioned communication protocol
- **Process Lifecycle**: Host manages plugin process startup and shutdown

### Plugin Types

#### Request/Response Plugins
Process HTTP requests and responses:
- **pre_auth**: Execute before authentication
- **auth**: Custom authentication logic
- **post_auth**: Execute after authentication
- **on_response**: Process responses before returning to client

#### Data Collection Plugins
Handle data storage and analytics:
- **data_collection**: Custom storage backends for analytics, budgets, proxy logs

## Plugin Lifecycle

### Plugin Loading
1. **Discovery**: Host discovers plugins via configuration
2. **Download**: Download plugin binary (if using OCI distribution)
3. **Security Validation**: Validate plugin command for security risks
4. **Verification**: Verify the signature of OCI plugins (Enterprise Edition)
5. **Launch**: Start plugin process with handshake protocol
6. **Registration**: Register plugin hooks with the host
7. **Ready**: Plugin ready to process requests

### Plugin Execution
1. **Hook Trigger**: Request triggers registered hook
2. **Data Marshaling**: Convert request data to plugin format
3. **gRPC Call**: Send data to plugin process
4. **Plugin Processing**: Plugin executes custom logic
5. **Response Handling**: Process plugin response
6. **Continue/Abort**: Continue request or abort based on plugin response

### Plugin Shutdown
1. **Graceful Shutdown**: Host signals plugin to shut down
2. **Cleanup**: Plugin completes in-flight operations
3. **Process Termination**: Plugin process exits cleanly

## Plugin Interface

### Base Plugin Interface
All plugins must implement the base interface:

```go
type BasePlugin interface {
    // Initialize plugin with configuration
    Initialize(config map[string]interface{}) error
    
    // Get the hook type this plugin implements
    GetHookType() HookType
    
    // Health check for plugin
    Health() error
    
    // Plugin metadata
    GetInfo() PluginInfo
}
```

### Hook Types
Available hook types for plugin integration:

```go
type HookType string

const (
    HookTypePreAuth        HookType = "pre_auth"
    HookTypeAuth           HookType = "auth"
    HookTypePostAuth       HookType = "post_auth"
    HookTypeOnResponse     HookType = "on_response"
    HookTypeDataCollection HookType = "data_collection"
)
```

### Plugin Context
Plugins receive context information:

```go
type PluginContext struct {
    RequestID    string
    AppID        uint
    LLMID        uint
    CredentialID uint
    UserAgent    string
    ClientIP     string
    Headers      map[string]string
    Metadata     map[string]interface{}
}
```

## Configuration

### Plugin Configuration File
```yaml
# config/plugins.yaml
version: "1.0"
plugins:
  - name: "auth-plugin"
    path: "./plugins/auth_plugin"
    enabled: true
    priority: 100
    hook_types: 
      - "pre_auth"
      - "auth"
    config:
      auth_endpoint: "${AUTH_SERVICE_URL}"
      timeout: "30s"
      
  - name: "analytics-collector"
    path: "./plugins/elasticsearch_collector"
    enabled: true
    priority: 200
    hook_types:
      - "data_collection"
    config:
      elasticsearch_url: "${ELASTICSEARCH_URL}"
      index_prefix: "microgateway"
```

### Environment Configuration
```bash
# Plugin system settings
PLUGINS_CONFIG_PATH=./config/plugins.yaml

# Registry credentials. After OCI_PLUGINS_REGISTRY_ comes the registry host, in
# upper case and with "_" for "."
OCI_PLUGINS_REGISTRY_REGISTRY_COMPANY_COM_USERNAME=plugin-reader
OCI_PLUGINS_REGISTRY_REGISTRY_COMPANY_COM_PASSWORDENV=REGISTRY_PASSWORD   # Variable that holds the password

# OCI plugin security
OCI_PLUGINS_REQUIRE_SIGNATURE=true   # Checked in Enterprise Edition only
OCI_PLUGINS_PUBKEY_FILE_CI=/etc/microgateway/trusted/ci-cosign.pub
```

## Plugin Development

### Basic Plugin Structure
```go
package main

import (
    "context"
    "github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/sdk"
)

type MyPlugin struct {
    config *MyConfig
}

func (p *MyPlugin) Initialize(config map[string]interface{}) error {
    // Parse configuration
    return nil
}

func (p *MyPlugin) GetHookType() sdk.HookType {
    return sdk.HookTypePreAuth
}

func (p *MyPlugin) Health() error {
    // Health check logic
    return nil
}

func (p *MyPlugin) GetInfo() sdk.PluginInfo {
    return sdk.PluginInfo{
        Name:    "my-plugin",
        Version: "1.0.0",
        Author:  "Developer Name",
    }
}

func (p *MyPlugin) ProcessRequest(ctx context.Context, req *sdk.RequestData, pluginCtx *sdk.PluginContext) (*sdk.PluginResponse, error) {
    // Custom logic here
    return &sdk.PluginResponse{
        Continue: true,
        Modified: false,
    }, nil
}

func main() {
    plugin := &MyPlugin{}
    sdk.ServePlugin(plugin)
}
```

### Building Plugins
```bash
# Build plugin binary
go build -o my_plugin main.go

# Test plugin locally
./my_plugin  # Should wait for gRPC connection

# Build for distribution
GOOS=linux GOARCH=amd64 go build -o my_plugin-linux-amd64 main.go
```

## Plugin Execution

### Request Flow with Plugins
```
HTTP Request → Pre-Auth Plugins → Authentication → Post-Auth Plugins → LLM Request → Response Plugins → HTTP Response
```

### Plugin Response Handling
Plugins can:
- **Continue**: Allow request to proceed normally
- **Modify**: Modify request/response data
- **Abort**: Stop request processing and return error
- **Redirect**: Redirect request to different endpoint

### Error Handling
- Plugin failures don't crash the main service
- Plugin failures are logged
- If a call to a `pre_auth` or `post_auth` plugin fails, the request is refused. There is no setting to let it through
- If a `pre_auth` or `post_auth` plugin fails its health check, the gateway restarts it. Requests to its LLMs wait for it to load or are refused with status 503 until it does
- Plugin health monitoring with automatic restart

## Plugin Security

### Process Isolation
- Plugins run in separate processes
- No shared memory between host and plugins
- Plugin crashes don't affect main service

### Communication Security
- The gateway talks to plugins over gRPC without TLS and without a token. Run a plugin that it reaches through `grpc://` only on a network you trust
- Timeout controls for plugin execution

## Plugin Management

### Plugin Status
```bash
# List loaded plugins (future CLI command)
mgw plugin list

# Check plugin health
mgw plugin health my-plugin

# Reload plugin configuration
mgw plugin reload

# Stop plugin
mgw plugin stop my-plugin
```

### Plugin Monitoring
```bash
# Monitor plugin performance
mgw system metrics | grep plugin

# Plugin execution statistics
# - plugin_executions_total
# - plugin_execution_duration_seconds
# - plugin_errors_total
# - plugin_health_status
```

## Plugin Examples

### Authentication Plugin
```bash
# Custom authentication against external service
# Validates tokens against company SSO system
# Returns user information for request context
```

### Rate Limiting Plugin
```bash
# Advanced rate limiting with custom logic
# Per-user rate limits
# Burst capacity handling
# Geographic rate limiting
```

### Analytics Plugin
```bash
# Send analytics to external systems
# Real-time streaming to data lakes
# Custom metrics calculation
# Business intelligence integration
```

### Audit Plugin
```bash
# Compliance logging
# Detailed audit trails
# Regulatory reporting
# Data retention management
```

## Plugin SDK

### SDK Components
The plugin SDK provides:
- **Base interfaces**: Common plugin functionality
- **Helper functions**: Request/response processing utilities
- **Configuration helpers**: Environment variable parsing
- **Logging utilities**: Structured logging for plugins
- **Testing framework**: Unit testing support for plugins

### SDK Installation
```bash
# Import SDK in plugin code
import "github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/sdk"

# SDK provides all necessary interfaces and utilities
```

## Best Practices

### Plugin Development
- Keep plugins lightweight and focused
- Implement proper error handling and timeouts
- Use configuration for all environment-specific settings
- Include comprehensive logging for debugging
- Write unit tests for plugin logic

### Plugin Deployment
- Use OCI distribution for consistent deployment
- Sign plugins for security verification
- Test plugins in development environments first
- Monitor plugin performance in production
- Implement plugin health checks

### Plugin Security
- **Command Validation**: Plugin commands are automatically validated for security risks
  - Path traversal attacks (`../`) are blocked
  - Internal network access generates warnings or can be blocked
  - Commands outside allowlists generate security warnings
- **Environment Configuration**: Configure security via environment variables
  - `PLUGIN_COMMAND_ALLOWLIST`: Log a warning for commands that match none of the patterns; they are not blocked
  - `PLUGIN_BLOCK_INTERNAL_URLS=true`: Block commands that name an internal address
  - Both apply only to plugins created through this Microgateway's management API, and have no effect on an edge
- **Process Isolation**: Plugins run as separate processes for security
- **Input Validation**: Validate all input data in plugins
- **Signature Verification**: Use signed plugins with integrity checks
- **Regular Audits**: Perform security audits of plugin code
- **Security Updates**: Keep plugins updated with security patches

---

The plugin system provides powerful extensibility for the microgateway. For installation instructions, see [Plugin Installation](plugin-installation.md). For distribution, see [Plugin Distribution](plugin-distribution.md).
