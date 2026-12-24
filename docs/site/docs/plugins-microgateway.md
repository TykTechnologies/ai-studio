# Microgateway Plugins Guide

Microgateway plugins provide middleware hooks in the LLM proxy request/response pipeline using the **Unified Plugin SDK**. Use them for custom authentication, request/response transformation, content filtering, and data collection to external systems.

All Microgateway plugins now use `pkg/plugin_sdk`, which automatically detects the Gateway runtime and provides access to universal services (KV storage, logging) and Gateway-specific services (app management, budget status).

## Plugin Capabilities

Microgateway plugins implement one or more of these capability interfaces:

### 1. PreAuthHandler

**Interface**: `PreAuthHandler`
**Method**: `HandlePreAuth(ctx Context, req *pb.EnrichedRequest) (*pb.PluginResponse, error)`

Executes **before** authentication. Use for:
- Request validation and early rejection
- Request enrichment with metadata
- Header modification
- Logging and auditing

**Working Example**: [`examples/plugins/gateway/request_enricher/`](../../../examples/plugins/gateway/request_enricher/)

### 2. AuthHandler

**Interface**: `AuthHandler`
**Method**: `HandleAuth(ctx Context, req *pb.AuthRequest) (*pb.AuthResponse, error)`

**Replaces** app-key authentication on the endpoints it is attached to. Use for:
- Custom authentication schemes (OAuth, JWT, API keys)
- Integration with external identity providers
- Multi-factor authentication

Return `Authenticated: true` with the `AppId` the caller acts as. An authenticated response without a valid `AppId` is treated as a rejection. Set `UserId` to who the call is for (a delegated token's subject, say), `Claims["auth_actor"]` to the agent acting for them (the token's `act` or `azp`), and put anything else worth auditing in `Claims`. The gateway passes them to post-auth plugins and custom endpoints, and records the subject and acting agent with the request: they reach Studio in the analytics pulse and show as **For** and **Agent** on the App's and the LLM's proxy logs (`on_behalf_of` and `acting_agent` on the proxy log and chat record; the user id stays the App owner). They are for audit only: what the request may reach is decided by the App's own grants, never by the plugin. From 2.4 a plugin can instead return a typed `Subject` and `Actor`, each with its issuer and whether the plugin verified it (see [Request identity](./plugins-sdk.md#request-identity)).

**Where auth plugins run.** Every endpoint the gateway serves has an ordered list of auth plugins:

| Endpoint | List |
|----------|------|
| `/llm/...` | the LLM's plugins (those with the auth hook) |
| `/ai/{slug}`, the unified `/v1`, `/anthropic/{slug}`, `/router/{slug}` | the LLM's list, or the model or semantic router's when the slug names a router |
| `/datasource/{slug}` | the datasource's list |
| `/tools/{slug}` and its MCP transports | the tool's list |
| `/plugins/{slug}/...` (endpoints that require auth) | the custom-endpoint plugin's list |

When an endpoint has auth plugins, they alone authenticate its requests: they are asked in order, the first to authenticate wins, and if all refuse the request gets a 401. App keys are refused on that endpoint. (Studio OAuth access tokens for MCP keep working on tools.) When none of the attached plugins can be loaded the request gets a 503 rather than falling back to app keys. An endpoint without auth plugins authenticates with app keys as usual, and no auth plugin is asked about its traffic.

**Note**: Unified SDK provides credential validation via `ctx.Services.Gateway().ValidateCredential()`

### 3. PostAuthHandler

**Interface**: `PostAuthHandler`
**Method**: `HandlePostAuth(ctx Context, req *pb.EnrichedRequest) (*pb.PluginResponse, error)`

Executes **after** authentication. Most common capability for gateway plugins. Use for:
- Enriching requests with user-specific data
- Per-user request transformation
- Access control enforcement
- Usage quota checks

**Working Example**: [`examples/plugins/gateway/request_enricher/`](../../../examples/plugins/gateway/request_enricher/)

**`X-Tyk-Project` is not sent to post-auth plugins.** On the Microgateway, the request a post-auth plugin receives leaves out the client's `X-Tyk-Project` header, however it is spelled, because for an App key the gateway checks that header only after the post-auth plugins run. The plugin context identifies the App (`ctx.AppID`) but does not carry its project; a plugin that relied on the header should key on the App ID instead. The header stays on the request, and the gateway handles it as before ([Which project a request is charged to](./projects-members.md#which-project-a-request-is-charged-to)).

A plugin that returns an `X-Tyk-Project` header of its own cannot change which project a request is charged to:

- **App keys, and other credentials tied to one App:** the plugin's value replaces the client's and is the one the gateway checks. A code that does not match the App's project is refused with `403 project_mismatch`.
- **Personal keys, and identity provider tokens acting as their user:** the client's header has already chosen the project by the time the plugin runs. On the native `/llm/` routes the plugin's value is ignored. On the translating routes, such as `/ai/`, a code other than that project's is refused with `403 project_mismatch`.

### 4. ResponseHandler

**Interface**: `ResponseHandler`
**Methods**:
- `OnBeforeWriteHeaders(ctx Context, req *pb.ResponseWriteRequest) (*pb.ResponseWriteResponse, error)`
- `OnBeforeWrite(ctx Context, req *pb.ResponseWriteRequest) (*pb.ResponseWriteResponse, error)`

Modifies LLM responses before returning to client. Two-phase processing:
- **OnBeforeWriteHeaders**: Modify response headers
- **OnBeforeWrite**: Modify response body

Use for:
- Response filtering and content moderation
- Response transformation and formatting
- Injecting additional metadata
- Response validation

**Working Example**: [`examples/plugins/gateway/response_modifier/`](../../../examples/plugins/gateway/response_modifier/)

### 5. DataCollector

**Interface**: `DataCollector`
**Methods**:
- `HandleProxyLog(ctx Context, log *pb.ProxyLogData) error`
- `HandleAnalytics(ctx Context, analytics *pb.AnalyticsData) error`
- `HandleBudgetUsage(ctx Context, usage *pb.BudgetUsageData) error`

Intercepts data before database storage. Use for:
- Exporting proxy logs to external systems
- Sending analytics to data warehouses
- Custom budget tracking
- Real-time monitoring and alerting

**Working Examples**:
- [`examples/plugins/unified/data-collectors/file-analytics-collector/`](../../../examples/plugins/unified/data-collectors/file-analytics-collector/) (unified SDK)
- [`examples/plugins/unified/data-collectors/file-budget-collector/`](../../../examples/plugins/unified/data-collectors/file-budget-collector/) (unified SDK)
- [`examples/plugins/unified/data-collectors/file-proxy-collector/`](../../../examples/plugins/unified/data-collectors/file-proxy-collector/) (unified SDK)
- [`examples/plugins/gateway/elasticsearch_collector/`](../../../examples/plugins/gateway/elasticsearch_collector/)

### 6. CustomEndpointHandler

**Interface**: `CustomEndpointHandler`
**Methods**:
- `GetEndpointRegistrations() ([]*pb.EndpointRegistration, error)`
- `HandleEndpointRequest(ctx Context, req *pb.EndpointRequest) (*pb.EndpointResponse, error)`
- `HandleEndpointRequestStream(ctx Context, req *pb.EndpointRequest, stream grpc.ServerStreamingServer[pb.EndpointResponseChunk]) error`

Registers and serves custom HTTP endpoints under `/plugins/{slug}/`. Plugins have full control over the response. Use for:
- Custom APIs (OAuth endpoints, webhooks, health checks)
- MCP Streamable HTTP proxy servers
- Protocol-specific proxies
- Any endpoint that doesn't fit the LLM/Tool/Datasource model

Supports both unary responses and streaming (SSE) via the `stream_response` flag on endpoint registrations.

**Full Guide**: [Custom Endpoints Guide](plugins-custom-endpoints.md)

## When a Plugin Cannot Be Loaded

An edge gateway refuses requests to an LLM while one of the LLM's pre-auth or post-auth plugins cannot be loaded. The plugin that failed may be the one enforcing policy (a firewall, a rate limiter), so the gateway does not run the rest of the chain without it and does not forward the request. Before 2.3.0 such a request skipped every plugin on the LLM and went to the vendor.

- **What fails a load.** A missing or unsigned binary, a failed signature or transparency-log check, a source that `PLUGINS_ALLOWED_SOURCES` refuses, an internal host that is not allowed, an unreachable registry or `grpc://` host, or a plugin that does not start.
- **What the client gets.** `503` with `Retry-After: 30` and an error whose `code` is `plugin_load_failed`. The message names the LLM, not the plugin or the cause:

  ```json
  {"error": {"message": "A plugin attached to LLM \"claude\" could not be loaded, so the gateway did not forward the request. ...", "type": "api_error", "code": "plugin_load_failed"}}
  ```

  On `/ai/`, `/v1`, `/anthropic/` and `/router/` the refusal arrives in that endpoint's error format with the same status, and a failover waterfall moves on to its next rung. An AWS SDK calling a Bedrock LLM gets a `ServiceUnavailableException`.
- **Where to look.** The gateway logs the plugin and the cause once when the failure starts or its cause changes (`Plugin could not be loaded; requests to the LLMs it is attached to are refused until it loads`), not once per request, and logs once more when the plugin loads again. The plugin's health is `failed`.
- **Retries.** A failed load is remembered for 30 seconds. Requests in that time are refused at once, with no new registry request, signature check or connection attempt. The first request after it starts a new attempt in the background and is itself refused, so requests never queue behind the retries of a plugin that keeps failing; once an attempt succeeds, the LLM serves again without a restart. A configuration push from AI Studio retries at once.
- **Unreachable `grpc://` plugins.** One load makes three attempts to connect, each at most 5 seconds to reach the host and 5 more for the plugin to answer, 2 seconds apart: 19 seconds when the host drops packets, 34 at most. A request that needs a plugin that is loading for the first time waits for it at most 20 seconds. Only requests for the LLMs that use the plugin wait; other LLMs on the gateway are served as usual.
- **Other LLMs** on the same gateway are not affected, and the gateway stays ready: `/ready` answers `200` while a plugin has failed or is still loading, so Kubernetes keeps the pod in service. Its body lists them, without the cause: `"plugins_not_ready": [{"id": 7, "name": "llm-firewall", "status": "failed"}]`, with the counts in `plugin_health`. `/ready` answers `503` only when the gateway cannot serve at all (its database does not answer). `/health` (liveness) does not look at plugins and is unchanged.
- There is no setting that lets requests through without the plugin. Fix the plugin, or detach it from the LLM (or deactivate it) in AI Studio and push the configuration.

Auth plugins have their own rule (see [above](#2-authhandler)): the request is refused with a `503` only when none of the endpoint's auth plugins can be loaded. Response plugins that cannot be loaded do not stop a response.

## Where Request Plugins Run

Pre-auth, post-auth and response plugins run on the gateway's `/llm/` endpoints, on the vendor's own API. The other LLM endpoints reach them through the gateway itself:

- `/ai/{slug}`, the unified `/v1`, `/router/{slug}` and `/anthropic/{slug}` translate the client's request into the vendor's API and send it to the gateway's internal `/llm/call/{slug}/` hop, where the plugin chain runs once, on the vendor-native body and response. A failover waterfall makes one attempt per rung, and each attempt runs the chain again under the same request ID.
- Auth plugins run once, on the endpoint the client called. The internal hop takes over that authentication and runs no auth plugin.

**Bedrock (from AI Studio 2.3).** The Bedrock bridges (`/ai/`, `/v1`, routers and `/anthropic/`) take the internal hop like every other vendor. Before 2.3 they called AWS directly, and only auth plugins ran on them. A plugin attached to a Bedrock LLM now sees, on every endpoint:

| What | Bedrock |
|------|---------|
| `Vendor` | `bedrock` |
| Path | `/llm/call/{slug}/model/{modelId}/converse` or `.../converse-stream`. The body has no `model`: the model ID is in the path, and an ARN or inference profile shows up there with its `/`. |
| Request body | a Converse request (`messages` of content blocks, `system`, `inferenceConfig`, `toolConfig`, ...) |
| Buffered response (`OnBeforeWrite`) | a Converse response (`output.message`, `stopReason`, camelCase `usage.inputTokens`/`outputTokens`) |
| Streamed response (`OnStreamComplete`) | one SSE `data:` line per Converse event in AWS JSON union form, such as `{"contentBlockDelta":{...}}` and `{"metadata":{"usage":{...}}}`; an exception is keyed by its type (`{"throttlingException":{...}}`) |

Read the model, the streaming flag and the token usage with the SDK helpers `plugin_sdk.RequestModel`, `IsStreamingRequest` and `ResponseUsage` (see [Plugin SDK](plugins-sdk.md)) rather than parsing bodies by hand; they know each vendor's shape, Bedrock's included. From 2.3 the host also puts `model` and `stream` in `PluginContext.Metadata`, but a plugin that relies on them does not work on older hosts.

What reaches the client from the internal hop:

- **Blocks.** A plugin block keeps its status and message, in the error format of the endpoint the client called (OpenAI on `/ai/` and `/v1`, Anthropic on `/anthropic/`). A plugin that blocks a Bedrock call with a `200` and a body that is not a Converse response gives the client a `502` with the body's message. A 4xx never fails over to the next rung; a 5xx or 429 does.
- **Headers.** `X-Cache*`, `X-Tyk-Compression*`, `X-LB-*` and `X-RateLimit-*` response headers that plugins set are passed on, buffered and streaming. Other plugin headers stay on the internal hop. With llm-load-balancer 1.2.1, llm-cache 1.3.1 and advanced-llm-cache 1.3.1, `X-LB-Upstream`, `X-LB-Pool` and `X-Cache-Status` are on every response, buffered and streamed, on `/llm/`, `/ai/` and `/v1` for every vendor. `X-LB-Latency-Ms`, and on a cache miss `X-Cache-Key` (and advanced-llm-cache's `X-Cache-Backend`), are set only on responses buffered end to end: buffered `/llm/` calls and buffered Bedrock calls on `/ai/` and `/v1`. advanced-llm-cache's token-threshold `BYPASS` applies only to those responses, so a stream or bridged call reads `MISS`.
- **Refusals on Bedrock's own API.** When a plugin refuses a Bedrock runtime call (a `/model/{id}/` path, the internal hop included) with a status of 400 or more and sets no `X-Amzn-ErrorType`, the gateway answers in AWS's error shape: `X-Amzn-ErrorType` from the status (`AccessDeniedException` for 401 and 403, `ThrottlingException` for 429, `ValidationException` for other 4xx, ...) and `{"message": ...}` with the plugin's message, so AWS SDK clients show it.

Data collectors get the proxy log the internal hop records, so for Bedrock traffic on the bridges they see Converse request and response bodies, as they see each other vendor's own API.

## Quick Start

### 1. Project Setup

```bash
# Create plugin directory
mkdir my-gateway-plugin && cd my-gateway-plugin

# Initialize Go module
go mod init github.com/myorg/my-gateway-plugin

# Add unified SDK dependency
go get github.com/TykTechnologies/midsommar/v2/pkg/plugin_sdk
```

### 2. Implement Plugin Structure

Use the unified SDK with `BasePlugin` convenience struct:

```go
package main

import (
    "github.com/TykTechnologies/midsommar/v2/pkg/plugin_sdk"
    pb "github.com/TykTechnologies/midsommar/v2/proto"
)

type MyGatewayPlugin struct {
    plugin_sdk.BasePlugin
    apiKey string
}

func NewMyGatewayPlugin() *MyGatewayPlugin {
    return &MyGatewayPlugin{
        BasePlugin: plugin_sdk.NewBasePlugin(
            "my-gateway-plugin",
            "1.0.0",
            "Custom gateway middleware",
        ),
    }
}

// Initialize is called when plugin starts
func (p *MyGatewayPlugin) Initialize(ctx plugin_sdk.Context, config map[string]string) error {
    // Parse configuration
    p.apiKey = config["api_key"]

    ctx.Services.Logger().Info("Plugin initialized",
        "runtime", ctx.Runtime,
    )

    return nil
}

// Shutdown performs cleanup
func (p *MyGatewayPlugin) Shutdown() error {
    return nil
}

func main() {
    plugin_sdk.Serve(NewMyGatewayPlugin())
}
```

### 3. Implement Capability Interfaces

Implement one or more capability interfaces based on your needs:

#### PostAuthHandler (Most Common)

```go
// Implement PostAuthHandler interface
func (p *MyGatewayPlugin) HandlePostAuth(ctx plugin_sdk.Context, req *pb.EnrichedRequest) (*pb.PluginResponse, error) {
    // Log request
    ctx.Services.Logger().Info("Processing request",
        "app_id", ctx.AppID,
        "user_id", ctx.UserID,
        "path", req.Path,
    )

    // Enrich request with custom header
    if req.Headers == nil {
        req.Headers = make(map[string]string)
    }
    req.Headers["X-Custom-Header"] = "gateway-plugin"
    req.Headers["X-App-ID"] = fmt.Sprintf("%d", ctx.AppID)

    return &pb.PluginResponse{
        Modified: true,
        Request:  req,
    }, nil
}
```

#### PreAuthHandler

```go
// Implement PreAuthHandler interface
func (p *MyGatewayPlugin) HandlePreAuth(ctx plugin_sdk.Context, req *pb.EnrichedRequest) (*pb.PluginResponse, error) {
    // Validate request early
    if req.Method != "POST" {
        return &pb.PluginResponse{
            Block:        true,
            ErrorMessage: "Only POST requests allowed",
        }, nil
    }

    // Check budget before processing
    if ctx.Runtime == plugin_sdk.RuntimeGateway {
        status, err := ctx.Services.Gateway().GetBudgetStatus(ctx, ctx.AppID)
        if err == nil {
            budgetResp := status.(*gwmgmt.GetBudgetStatusResponse)
            if budgetResp.RemainingBudget <= 0 {
                return &pb.PluginResponse{
                    Block:        true,
                    ErrorMessage: "Budget exceeded",
                }, nil
            }
        }
    }

    return &pb.PluginResponse{Modified: false}, nil
}
```

#### ResponseHandler

```go
// Implement ResponseHandler interface
func (p *MyGatewayPlugin) OnBeforeWriteHeaders(ctx plugin_sdk.Context, req *pb.ResponseWriteRequest) (*pb.ResponseWriteResponse, error) {
    // Add custom response headers
    if req.Headers == nil {
        req.Headers = make(map[string]string)
    }
    req.Headers["X-Processed-By"] = "gateway-plugin"
    req.Headers["X-Request-ID"] = req.RequestId

    return &pb.ResponseWriteResponse{
        Modified: true,
        Headers:  req.Headers,
    }, nil
}

func (p *MyGatewayPlugin) OnBeforeWrite(ctx plugin_sdk.Context, req *pb.ResponseWriteRequest) (*pb.ResponseWriteResponse, error) {
    // Modify response body if needed
    modifiedBody := transformResponse(req.Body)

    return &pb.ResponseWriteResponse{
        Modified: true,
        Body:     modifiedBody,
    }, nil
}
```

#### DataCollector

```go
// Implement DataCollector interface
func (p *MyGatewayPlugin) HandleProxyLog(ctx plugin_sdk.Context, log *pb.ProxyLogData) error {
    // Export to external system
    ctx.Services.Logger().Debug("Proxy log received",
        "app_id", log.AppId,
        "vendor", log.Vendor,
        "status", log.ResponseCode,
    )

    return p.sendToElasticsearch(ctx, log)
}

func (p *MyGatewayPlugin) HandleAnalytics(ctx plugin_sdk.Context, analytics *pb.AnalyticsData) error {
    // Process analytics
    ctx.Services.Logger().Debug("Analytics received",
        "llm_id", analytics.LlmId,
        "tokens", analytics.TotalTokens,
        "cost", analytics.Cost,
    )

    return p.sendAnalytics(ctx, analytics)
}

func (p *MyGatewayPlugin) HandleBudgetUsage(ctx plugin_sdk.Context, usage *pb.BudgetUsageData) error {
    // Track budget usage
    ctx.Services.Logger().Debug("Budget usage",
        "app_id", usage.AppId,
        "cost", usage.Cost,
    )

    return p.trackBudget(ctx, usage)
}
```

### 4. Build Plugin

```bash
# Build for current platform
go build -o my-plugin main.go

# Build for Linux (if deploying to Docker/K8s)
GOOS=linux GOARCH=amd64 go build -o my-plugin-linux main.go
```

### 5. Deploy Plugin

Create plugin in AI Studio dashboard or via API:

```bash
curl -X POST http://localhost:3000/api/v1/plugins \
  -H "Authorization: Bearer YOUR_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "My Plugin",
    "slug": "my-plugin",
    "description": "Custom plugin",
    "command": "file:///path/to/my-plugin",
    "hook_type": "pre_auth",
    "is_active": true,
    "plugin_type": "gateway"
  }'
```

### 6. Attach to LLM

Associate the plugin with an LLM to activate it:

```bash
curl -X PUT http://localhost:3000/api/v1/llms/1/plugins \
  -H "Authorization: Bearer YOUR_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "plugin_ids": [1, 2, 3]
  }'
```

### 7. Attach an Auth Plugin to Other Endpoints

Datasources, tools, model routers, semantic routers and custom-endpoint plugins take an ordered list of auth plugins of their own. Set it on the endpoint's detail page in the admin UI (**Authentication plugins**), or through the API:

```bash
curl -X PUT http://localhost:3000/api/v1/datasources/4/auth-plugins \
  -H "Authorization: Bearer YOUR_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"plugin_ids": [7]}'
```

The same `GET`/`PUT .../auth-plugins` route exists under `/api/v1/tools/{id}`, `/api/v1/model-routers/{id}`, `/api/v1/semantic-routers/{id}` and `/api/v1/plugins/{id}`. Only plugins that provide the auth hook can be listed; an empty list detaches them all. Edges pick the change up with the next configuration push, and need to be on a release that knows these lists (an older edge keeps app keys on those endpoints).

## Configuration Schema

Provide JSON Schema for plugin configuration using the `ConfigSchemaProvider` interface:

```go
//go:embed config.schema.json
var configSchema []byte

func (p *MyPlugin) GetConfigSchema() ([]byte, error) {
    return configSchema, nil
}
```

Example `config.schema.json`:

```json
{
  "$schema": "http://json-schema.org/draft-07/schema#",
  "type": "object",
  "properties": {
    "api_key": {
      "type": "string",
      "description": "API key for external service",
      "minLength": 1
    },
    "endpoint": {
      "type": "string",
      "format": "uri",
      "description": "External service endpoint",
      "default": "https://api.example.com"
    },
    "batch_size": {
      "type": "integer",
      "description": "Batch size for data collection",
      "minimum": 1,
      "maximum": 1000,
      "default": 100
    }
  },
  "required": ["api_key"]
}
```

Configuration values are passed to `Initialize()` and can be updated via the API.

## Complete Examples

### Example 1: Custom Authentication Plugin

This example uses the **Unified SDK** for consistency with other gateway plugins like `llm-firewall` and `llm-cache`.

```go
package main

import (
    "strings"

    "github.com/TykTechnologies/midsommar/v2/pkg/plugin_sdk"
    pb "github.com/TykTechnologies/midsommar/v2/proto"
)

type CustomAuthPlugin struct {
    plugin_sdk.BasePlugin
    validToken string
}

func NewCustomAuthPlugin() *CustomAuthPlugin {
    return &CustomAuthPlugin{
        BasePlugin: plugin_sdk.NewBasePlugin(
            "custom-auth",
            "1.0.0",
            "Custom token authentication plugin",
        ),
    }
}

func (p *CustomAuthPlugin) Initialize(ctx plugin_sdk.Context, config map[string]string) error {
    // Parse configuration
    if token, ok := config["valid_token"]; ok && token != "" {
        p.validToken = token
    } else {
        p.validToken = "default-token"
    }

    ctx.Services.Logger().Info("CustomAuthPlugin initialized",
        "runtime", ctx.Runtime,
    )

    return nil
}

func (p *CustomAuthPlugin) Shutdown(ctx plugin_sdk.Context) error {
    return nil
}

// HandleAuth implements the AuthHandler interface
func (p *CustomAuthPlugin) HandleAuth(ctx plugin_sdk.Context, req *pb.EnrichedRequest) (*pb.PluginResponse, error) {
    // Extract token from Authorization header
    authHeader := ""
    if req.Request != nil && req.Request.Headers != nil {
        authHeader = req.Request.Headers["Authorization"]
    }

    token := strings.TrimPrefix(authHeader, "Bearer ")

    if token == p.validToken {
        ctx.Services.Logger().Info("Authentication successful",
            "request_id", ctx.RequestID,
        )

        return &pb.PluginResponse{
            Modified: true,
            Credential: &pb.Credential{
                UserID:   "plugin-user",
                Username: "Plugin User",
                Claims: map[string]string{
                    "source": "custom-auth-plugin",
                },
            },
        }, nil
    }

    ctx.Services.Logger().Warn("Authentication failed",
        "request_id", ctx.RequestID,
        "token_provided", token != "",
    )

    return &pb.PluginResponse{
        Block:        true,
        StatusCode:   401,
        ErrorMessage: "Invalid token",
        Headers: map[string]string{
            "WWW-Authenticate": "Bearer",
        },
    }, nil
}

func main() {
    plugin := NewCustomAuthPlugin()
    plugin_sdk.Serve(plugin)
}
```

**Working Example**: See [`community/plugins/llm-firewall/`](../../../community/plugins/llm-firewall/) for a production-ready content filtering plugin using this pattern.

### Example 2: Elasticsearch Data Collector

```go
package main

import (
    "bytes"
    "context"
    "encoding/json"
    "fmt"
    "net/http"
    "time"

    "github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/sdk"
)

type ElasticsearchCollector struct {
    esURL  string
    client *http.Client
}

func (p *ElasticsearchCollector) Initialize(config map[string]interface{}) error {
    if url, ok := config["elasticsearch_url"].(string); ok {
        p.esURL = url
    } else {
        p.esURL = "http://localhost:9200"
    }

    p.client = &http.Client{Timeout: 10 * time.Second}
    return nil
}

func (p *ElasticsearchCollector) GetHookType() sdk.HookType {
    return sdk.HookTypeDataCollection
}

func (p *ElasticsearchCollector) GetName() string {
    return "elasticsearch-collector"
}

func (p *ElasticsearchCollector) GetVersion() string {
    return "1.0.0"
}

func (p *ElasticsearchCollector) Shutdown() error {
    return nil
}

func (p *ElasticsearchCollector) HandleProxyLog(ctx context.Context,
    req *sdk.ProxyLogData,
    pluginCtx *sdk.PluginContext) (*sdk.DataCollectionResponse, error) {

    doc := map[string]interface{}{
        "@timestamp":    req.Timestamp.Format(time.RFC3339),
        "app_id":        req.AppID,
        "user_id":       req.UserID,
        "vendor":        req.Vendor,
        "request_body":  string(req.RequestBody),
        "response_body": string(req.ResponseBody),
        "response_code": req.ResponseCode,
        "request_id":    req.RequestID,
    }

    indexName := fmt.Sprintf("microgateway-proxy-logs-%s",
        req.Timestamp.Format("2006.01.02"))

    if err := p.indexDocument(ctx, indexName, doc); err != nil {
        return &sdk.DataCollectionResponse{
            Success:      false,
            Handled:      false,
            ErrorMessage: err.Error(),
        }, nil
    }

    return &sdk.DataCollectionResponse{
        Success: true,
        Handled: true, // Don't store in database
    }, nil
}

func (p *ElasticsearchCollector) HandleAnalytics(ctx context.Context,
    req *sdk.AnalyticsData,
    pluginCtx *sdk.PluginContext) (*sdk.DataCollectionResponse, error) {

    doc := map[string]interface{}{
        "@timestamp":      req.Timestamp.Format(time.RFC3339),
        "llm_id":         req.LLMID,
        "model_name":     req.ModelName,
        "vendor":         req.Vendor,
        "prompt_tokens":  req.PromptTokens,
        "response_tokens": req.ResponseTokens,
        "total_tokens":   req.TotalTokens,
        "cost":           req.Cost,
        "request_id":     req.RequestID,
    }

    indexName := fmt.Sprintf("microgateway-analytics-%s",
        req.Timestamp.Format("2006.01.02"))

    if err := p.indexDocument(ctx, indexName, doc); err != nil {
        return &sdk.DataCollectionResponse{
            Success:      false,
            Handled:      false,
            ErrorMessage: err.Error(),
        }, nil
    }

    return &sdk.DataCollectionResponse{
        Success: true,
        Handled: true,
    }, nil
}

func (p *ElasticsearchCollector) HandleBudgetUsage(ctx context.Context,
    req *sdk.BudgetUsageData,
    pluginCtx *sdk.PluginContext) (*sdk.DataCollectionResponse, error) {

    doc := map[string]interface{}{
        "@timestamp":      req.Timestamp.Format(time.RFC3339),
        "app_id":         req.AppID,
        "llm_id":         req.LLMID,
        "tokens_used":    req.TokensUsed,
        "cost":           req.Cost,
        "requests_count": req.RequestsCount,
        "period_start":   req.PeriodStart.Format(time.RFC3339),
        "period_end":     req.PeriodEnd.Format(time.RFC3339),
    }

    indexName := fmt.Sprintf("microgateway-budget-%s",
        req.Timestamp.Format("2006.01.02"))

    if err := p.indexDocument(ctx, indexName, doc); err != nil {
        return &sdk.DataCollectionResponse{
            Success:      false,
            Handled:      false,
            ErrorMessage: err.Error(),
        }, nil
    }

    return &sdk.DataCollectionResponse{
        Success: true,
        Handled: true,
    }, nil
}

func (p *ElasticsearchCollector) indexDocument(ctx context.Context,
    indexName string, doc map[string]interface{}) error {

    jsonDoc, err := json.Marshal(doc)
    if err != nil {
        return err
    }

    url := fmt.Sprintf("%s/%s/_doc", p.esURL, indexName)
    req, err := http.NewRequestWithContext(ctx, "POST", url,
        bytes.NewBuffer(jsonDoc))
    if err != nil {
        return err
    }

    req.Header.Set("Content-Type", "application/json")

    resp, err := p.client.Do(req)
    if err != nil {
        return err
    }
    defer resp.Body.Close()

    if resp.StatusCode >= 400 {
        return fmt.Errorf("elasticsearch returned status %d", resp.StatusCode)
    }

    return nil
}

func main() {
    plugin := &ElasticsearchCollector{}
    sdk.ServePlugin(plugin)
}
```

## Plugin Context

The `PluginContext` provides contextual information about the request:

```go
type PluginContext struct {
    RequestID    string                 // Unique request ID
    LLMID        uint                   // LLM being called
    LLMSlug      string                 // LLM slug identifier
    Vendor       string                 // LLM vendor (openai, anthropic, etc.)
    AppID        uint                   // App making the request
    UserID       uint                   // User making the request
    Metadata     map[string]interface{} // Additional metadata
    TraceContext map[string]string      // Distributed tracing headers
}
```

Use this context for logging, tracing, and per-request customization.

## Testing Your Plugin

### Unit Testing

```go
func TestProcessPreAuth(t *testing.T) {
    plugin := &MyPlugin{}
    plugin.Initialize(map[string]interface{}{
        "setting": "value",
    })

    req := &sdk.PluginRequest{
        Method: "POST",
        Path:   "/v1/chat/completions",
        Body:   []byte(`{"messages": []}`),
    }

    ctx := &sdk.PluginContext{
        RequestID: "test-123",
        LLMID:     1,
    }

    resp, err := plugin.ProcessPreAuth(context.Background(), req, ctx)
    if err != nil {
        t.Fatalf("unexpected error: %v", err)
    }

    if !resp.Modified {
        t.Error("expected response to be modified")
    }
}
```

### Integration Testing

Use `file://` deployment to test with real LLM requests:

```bash
# Build plugin
go build -o my-plugin main.go

# Create plugin in AI Studio
curl -X POST http://localhost:3000/api/v1/plugins \
  -H "Authorization: Bearer $TOKEN" \
  -d '{
    "command": "file:///full/path/to/my-plugin",
    ...
  }'

# Test LLM request
curl -X POST http://localhost:3000/api/v1/llms/1/proxy/v1/chat/completions \
  -H "Authorization: Bearer $TOKEN" \
  -d '{"messages": [{"role": "user", "content": "test"}]}'
```

## Best Practices

### Performance

- Keep plugin logic lightweight and fast
- Use timeouts for external API calls
- Implement connection pooling for external services
- Cache frequently accessed data
- Return early for requests that don't need processing

### Error Handling

- Log errors with context (request ID, LLM ID, etc.)
- Return descriptive error messages
- Don't panic - return errors properly
- Implement graceful degradation

### Security

- Validate all configuration inputs
- Sanitize user-provided data
- Use secure connections for external services
- Don't log sensitive data (tokens, PII)
- Implement rate limiting for external calls

### Configuration

- Provide sensible defaults
- Use JSON Schema for validation
- Document all configuration options
- Support configuration updates without restart

## Troubleshooting

### Plugin Not Loading

- Check plugin command path is absolute with `file://`
- Verify plugin binary has execute permissions
- Check logs for initialization errors
- Ensure plugin implements all required interfaces

### Plugin Crashes

- Check plugin logs for panics
- Verify external service connectivity
- Test with minimal configuration
- Use defensive error handling

### Performance Issues

- Profile plugin with Go profiler
- Check for blocking operations
- Monitor external service latency
- Review resource usage (CPU, memory)

## Gateway Services

Gateway plugins have access to Gateway-specific services via `ctx.Services.Gateway()`:

```go
if ctx.Runtime == plugin_sdk.RuntimeGateway {
    // Get app configuration
    app, err := ctx.Services.Gateway().GetApp(ctx, ctx.AppID)

    // Check budget status
    status, err := ctx.Services.Gateway().GetBudgetStatus(ctx, ctx.AppID)

    // Validate credentials
    valid, err := ctx.Services.Gateway().ValidateCredential(ctx, token)

    // Get LLM configuration
    llm, err := ctx.Services.Gateway().GetLLM(ctx, llmID)
}
```

See [Service API Reference](plugins-service-api.md) for complete Gateway Services documentation.

## Sending Data to Control Plane

Gateway plugins can send data back to AI Studio (the control plane) using the `SendToControl` API. This is useful for:
- Aggregating statistics from edge instances
- Synchronizing state across the hub-and-spoke architecture
- Sending alerts or notifications to central plugins

```go
import "github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/sdk"

func (p *MyPlugin) HandlePostAuth(ctx sdk.Context, req *pb.EnrichedRequest) (*pb.PluginResponse, error) {
    // Send JSON data to control plane
    stats := map[string]interface{}{
        "requests": p.requestCount.Load(),
        "errors":   p.errorCount.Load(),
    }

    pendingCount, err := sdk.SendToControlJSON(ctx, stats, "", map[string]string{
        "metric_type": "gateway_stats",
    })
    if err != nil {
        ctx.Services.Logger().Warn("Failed to queue stats", "error", err)
    }

    return &pb.PluginResponse{Modified: false}, nil
}
```

The control plane plugin receives this data via the `EdgePayloadReceiver` interface.

See [Edge-to-Control Communication](plugins-edge-to-control.md) for complete documentation.

## Working with Both Runtimes

Plugins using the unified SDK can work in both Gateway and Studio:

```go
func (p *MyPlugin) HandlePostAuth(ctx plugin_sdk.Context, req *pb.EnrichedRequest) (*pb.PluginResponse, error) {
    // Universal services (always available)
    ctx.Services.Logger().Info("Processing request")
    data, _ := ctx.Services.KV().Read(ctx, "config")

    // Runtime-specific logic
    if ctx.Runtime == plugin_sdk.RuntimeGateway {
        // Gateway-specific code
        app, _ := ctx.Services.Gateway().GetApp(ctx, ctx.AppID)
    } else if ctx.Runtime == plugin_sdk.RuntimeStudio {
        // Studio-specific code
        llms, _ := ctx.Services.Studio().ListLLMs(ctx, 1, 10)
    }

    return &pb.PluginResponse{Modified: false}, nil
}
```

## Migration from Old SDK

If you have existing plugins using the old Microgateway SDK (`microgateway/plugins/sdk`), see the [Migration Guide](plugins-migration-guide.md) for step-by-step upgrade instructions.

**Key changes:**
- Import path: `pkg/plugin_sdk` instead of `microgateway/plugins/sdk`
- Serving: `plugin_sdk.Serve()` instead of `sdk.ServePlugin()`
- Context-based services instead of direct API calls
- Unified interface names (e.g., `HandlePostAuth` instead of `ProcessPostAuth`)

## Next Steps

- **[Plugin SDK Reference](plugins-sdk.md)** - Complete SDK documentation
- **[Service API Reference](plugins-service-api.md)** - Gateway Services API
- **[Edge-to-Control Communication](plugins-edge-to-control.md)** - Send data to control plane
- **[Plugin Examples](plugins-examples.md)** - Browse working examples
- **[Plugin Deployment](plugins-deployment.md)** - Deployment options
- **[Migration Guide](plugins-migration-guide.md)** - Upgrade from old SDK
- **[Plugin Overview](plugins-overview.md)** - All plugin types
