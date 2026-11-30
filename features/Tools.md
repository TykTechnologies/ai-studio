## Tool System

**1. Overview & Purpose**

The Midsommar Tool System provides a framework for integrating external services and APIs with LLM interactions, enabling LLMs to interact with external data sources while maintaining security, privacy, and access controls.

**Core Objectives:**

* **External Service Integration:** Enable LLMs to interact with external services via OpenAPI specifications.
* **Privacy Control:** Enforce privacy scores to ensure tools are only used with compatible **LLM Provider** settings.
* **Access Management:** Control tool access through **User Management** and **Group Management** systems.
* **Security:** Manage authentication and authorization via the **Secrets Management** system.
* **Extensibility:** Support easy addition of new tools and tool types.
* **Organization:** Group related tools into catalogues for easier discovery and management.
* **Documentation Integration:** Associate file stores with tools to provide usage documentation to LLMs.

**User Roles & Interactions:**

* **Administrator:** Creates and manages tools and tool catalogues, assigns tools to groups, configures privacy settings.
* **Group Manager:** Assigns tool catalogues to groups, controlling which users have access to specific tools.
* **Chat Room Owner:** Configures default tools for chat rooms and manages tool usage within conversations.
* **End User:** Uses tools within chat sessions to accomplish tasks, receives tool-enhanced responses from LLMs.

**Slug uniqueness:** A tool's slug (`slug.Make(name)`) addresses it on every gateway, and edges store it under a unique index. `models.Tool.BeforeSave` refuses a slug another live tool has (`*models.SlugConflictError`, `errors.Is(err, models.ErrSlugConflict)`), in any namespace. Column updates that rename a tool (submission update approval and rollback, which use an `Updates` map and run no slug hook) go through `models.PrepareToolUpdates`, which also writes the new slug. The admin API answers `409`, submission approval `400`, and the plugin service API `AlreadyExists`. LLMs get the same check on their derived slug (`models.LLM.BeforeSave`). A row whose slug is unchanged is not re-checked, so duplicates stored before 2.3 stay editable. The hub leaves them out of edge snapshots (`pkg/snapshotguard`, lowest ID kept, listed in `omitted_entries`). Edges run the same guard before applying a snapshot, and report what was left out on the push (`skipped_entries`) and through a checksum of their own in heartbeats.

**2. Architecture & Data Flow**

**Complete System Architecture:**

```mermaid
flowchart TD
    subgraph "Admin Management"
        AdminUI["Admin UI"]
        ToolForm["Tool Form"]
        CatalogueForm["Tool Catalogue Form"]
        ImportWizard["Import OpenAPI Wizard"]
    end
    
    subgraph "Data Models"
        ToolModel["Tool Model"]
        CatalogueModel["Tool Catalogue Model"]
        FilterModel["Filter Model"]
        FileStoreModel["FileStore Model"]
        SecretModel["Secret Model"]
        GroupModel["Group Model"]
    end
    
    subgraph "Services"
        ToolService["Tool Service"]
        CatalogueService["Tool Catalogue Service"]
        SecretService["Secret Service"]
        GroupService["Group Service"]
        UniversalClient["Universal Client"]
    end
    
    subgraph "Chat Integration"
        ChatSession["Chat Session"]
        ChatUI["Chat UI"]
        LLMProvider["LLM Provider"]
        ExternalAPI["External API"]
    end
    
    AdminUI --> ToolForm
    AdminUI --> CatalogueForm
    AdminUI --> ImportWizard
    
    ToolForm --> ToolService
    CatalogueForm --> CatalogueService
    ImportWizard --> ToolService
    
    ToolService --> ToolModel
    ToolService --> SecretService
    ToolService --> UniversalClient
    CatalogueService --> CatalogueModel
    CatalogueService --> GroupService
    
    ToolModel --> FilterModel
    ToolModel --> FileStoreModel
    ToolModel --> SecretModel
    CatalogueModel --> GroupModel
    
    ChatUI --> ChatSession
    ChatSession --> ToolService
    ChatSession --> GroupService
    ChatSession --> SecretService
    ChatSession --> LLMProvider
    ChatSession --> UniversalClient
    UniversalClient --> ExternalAPI
```

**Tool Creation and Usage Flow:**

```mermaid
flowchart TD
    A["Admin creates Tool via UI"] --> B["Tool Service validates & stores Tool"]
    B --> C["Tool added to Tool Catalogue"]
    C --> D["Tool Catalogue assigned to Group"]
    D --> E["User in Group starts Chat Session"]
    E --> F["Chat Session validates Tool access"]
    F --> G["Chat Session validates Privacy Score compatibility"]
    G --> H["Chat Session loads Tool dependencies"]
    H --> I["Chat Session applies Tool Filters"]
    I --> J["LLM receives Tool definition"]
    J --> K["LLM generates Tool Call"]
    K --> L["Chat Session executes Tool Call"]
    L --> M["Universal Client resolves Secret references"]
    M --> N["Universal Client calls external API"]
    N --> O["Response returned to LLM"]
    O --> P["LLM incorporates Tool response in message"]
    P --> Q["User receives enhanced response"]
    P --> R["Analytics tracks Tool usage"]
```

**Privacy Score and Filter Validation Flow:**

```mermaid
flowchart TD
    A["User adds Tool to Chat Session"] --> B{"User has access to Tool?"}
    B -- "No" --> C["Access Denied Error"]
    B -- "Yes" --> D{"Tool Privacy Score <= LLM Provider Score?"}
    D -- "No" --> E["Privacy Validation Error"]
    D -- "Yes" --> F["Load Tool Dependencies"]
    F --> G["Apply Tool Filters"]
    G --> H{"Filter validation passes?"}
    H -- "No" --> I["Filter Validation Error"]
    H -- "Yes" --> J["Tool added to Chat Session"]
    J --> K["Tool Documentation added to Chat Context"]
    K --> L["Tool available for LLM use"]
```

**Tool Dependency Management:**

```mermaid
flowchart TD
    A["Admin adds Dependency to Tool"] --> B{"Self-dependency check"}
    B -- "Is self-dependency" --> C["Error: Tool cannot depend on itself"]
    B -- "Not self-dependency" --> D{"Circular dependency check"}
    D -- "Would create circular dependency" --> E["Error: Circular dependency detected"]
    D -- "No circular dependency" --> F["Dependency added to Tool"]
    
    G["User adds Tool to Chat Session"] --> H["Tool Service loads Tool"]
    H --> I["Tool Service loads Tool Dependencies"]
    I --> J["Tool Service loads Dependencies of Dependencies"]
    J --> K["All Tools and Dependencies available in Chat Session"]
```

**3. Implementation Details**

* **Tool Model Structure:**
  ```go
  type Tool struct {
      ID                 uint   `json:"id" gorm:"primary_key"`
      Name               string `json:"name"`
      Description        string `json:"description"`
      ToolType           string `json:"tool_type"`
      OASSpec            string `json:"oas_spec"`             // Base64 encoded OpenAPI specification; a REST tool's spec must decode and parse (checked on create and when it changes)
      AvailableOperations string `json:"available_operations"` // Comma-separated list of operations
      PrivacyScore       int    `json:"privacy_score"`
      AuthKey            string `json:"auth_key"`             // Secret reference ($SECRET/name)
      AuthSchemaName     string `json:"auth_schema_name"`     // Auth scheme (e.g., "apiKey")
      FileStores         []FileStore `gorm:"many2many:tool_filestores;" json:"file_stores"`
      Filters            []Filter    `gorm:"many2many:tool_filters;" json:"filters"`
      Dependencies       []*Tool     `gorm:"many2many:tool_dependencies" json:"dependencies"`
      Apps               []App       `gorm:"many2many:app_tools;" json:"apps"`  // New relationship with Apps
  }
  ```

* **Privacy Scoring System:**
  * Integer value representing privacy requirements (higher values = more stringent).
  * Tools can only be used with **LLM Providers** having equal or higher privacy scores.
  * Validation occurs during chat session initialization and when adding tools.
  * Prevents sensitive tools from being used with less trustworthy **LLM Providers**.

* **Operation Management:**
  * Operations stored as comma-separated strings in `AvailableOperations`.
  * `AddOperation`, `RemoveOperation`, and `GetOperations` methods for management.
  * `ListToolOperationsFromSpec` extracts available operations from OpenAPI specs.
  * Operations can be selectively enabled from the full set available in the spec.

* **Dependency Management:**
  * Tools can depend on other tools, creating a dependency graph.
  * Circular dependency detection prevents infinite loops via `WouldCreateCircularDependency`.
  * Self-dependency prevention stops tools from depending on themselves.
  * Dependencies are automatically loaded when a tool is added to a chat session.

* **Authentication & Security:**
  * `AuthKey` stores API keys or other authentication credentials as **Secret** references.
  * `AuthSchemaName` defines the authentication scheme (e.g., "apiKey", "bearer").
  * Keys are securely managed through the **Secrets Management** system.
  * Universal Client applies authentication when executing operations.

* **File Store Integration:**
  * Tools can have associated documentation files stored in `FileStores`.
  * Files are automatically added to chat context when a tool is used.
  * Supports multiple file formats (text, markdown, etc.).
  * Files help LLMs understand how to use the tools effectively.

* **Filter Integration:**
  * Tools can have associated **Filters** that control their behavior.
  * The filter's `response_filter` flag picks the direction: `false` governs the
    **arguments sent to the tool**, `true` governs the **response it returned**.
  * Filters can validate inputs, redact data, or block the call outright. An
    input block means the downstream tool is never contacted.
  * Filters run on the REST tool endpoint, on all MCP transports, and on tool
    calls made from a chat session - in AI Studio and in the Microgateway alike.
  * A blocked call returns a generic refusal (HTTP 403 `blocked by policy`, or
    an MCP tool error); the reason goes to the logs and to a compliance event.
  * Filter hierarchy: Tool filters → LLM Provider filters → Chat Room filters.
  * See `features/Filters.md` section 3a for the script contract.

* **App Integration:**
  * Tools can now be subscribed to by applications, similar to how applications can subscribe to LLMs and Data Sources.
  * Many-to-many relationship between Apps and Tools via the `app_tools` join table.
  * Apps can subscribe to multiple Tools, and Tools can be used by multiple Apps.
  * Tool access controlled by permissions and privacy settings.
  * New API endpoints for managing app-tool relationships:
    * `GET /apps/{app_id}/tools`: Get all tools associated with an app.
    * `POST /apps/{app_id}/tools/{tool_id}`: Associate a tool with an app.
    * `DELETE /apps/{app_id}/tools/{tool_id}`: Disassociate a tool from an app.
  * UI components for selecting and managing tool subscriptions in the App Form and App Details views.

**4. UI Components & Interactions**

* **Tool List Page:**
  * Displays all tools with search, filtering, and pagination.
  * Shows tool name, description, type, and privacy score.
  * Provides actions for editing, viewing details, and deleting tools.
  * Includes "Import OpenAPI" button to launch the Import Wizard.

* **Tool Form:**
  * Creates and edits tools with comprehensive configuration options.
  * Includes fields for name, description, privacy score, and OpenAPI specification.
  * Provides authentication configuration with **Secrets Management** integration.
  * Allows selection of operations from the OpenAPI specification.
  * Manages tool dependencies with add/remove functionality.

* **Import OpenAPI Wizard:**
  * Multi-step wizard for importing tools from OpenAPI specifications; opened from the Tools list (needs `tools:write`).
  * Two import methods: **Direct Import** (URL, file upload or paste; steps Select Provider → Import Specification → Configure Tool) and **Tyk Dashboard** (Enterprise; steps Select Provider → Choose Connection → Select API → Configure Tool).
  * The Tyk Dashboard method reads the Dashboard through a saved **Tyk connection** (`tyk_connections`, the same table, Dashboard client, URL policy and capability probe the Tyk MCP integration uses; see `TykMCPIntegration.md`). There is no per-wizard URL/token entry any more: the old process-global `providers/` registry and the `/api/v1/providers/*` routes were removed on 2026-09-17, so the community edition offers Direct Import only and shows the enterprise prompt on the Tyk card.
  * The connection step lists non-disabled connections with their status and whether the Dashboard user may read APIs, and offers an inline **Add connection** form (name, Dashboard URL, access token, optional organisation id; "Allow internal host" only with `tyk-connections:execute`) with Test connection (`POST /tyk-connections/probe`) and Save (`POST /tyk-connections`, catalogue mode by default). The button is shown only to holders of `tyk-connections:write`; others are told to ask an administrator. A pending (not yet activated) connection is enough to import.
  * Backend routes, all `tools:write`: `GET /api/v1/tools/import/tyk/connections` (slim projection: id, name, dashboard_url, status, degraded, effective_mode, `apis_read` capability state; never a token hint), `GET …/connections/:id/apis?q=` (Tyk OAS APIs; Classic definitions are filtered out) and `GET …/connections/:id/apis/:api_id` (`tykmcp.SourceAPIDocument`). The definition keeps the `x-tyk-api-gateway` block but every credential under it (`upstream.authentication`, credential-looking request-header transforms) is masked to `***` by the enterprise service before it leaves the server, so a tool never stores an upstream secret.
  * The wizard derives the tool name from the Dashboard API name, the description from the OAS `info.description`, and extracts operations and the security scheme client-side exactly like Direct Import does; the operator can edit everything on the Configure Tool step before `POST /tools`.

* **Chat Interface Tool Integration:**
  * Sidebar displays available and currently used tools.
  * Allows adding/removing tools during active chat sessions.
  * Shows tool documentation when tools are added.
  * Displays tool calls and responses in the chat thread.

**5. API Endpoints**

* **Tool Management:**
  * `POST /tools`: Create a new tool.
  * `GET /tools/{id}`: Get a tool by ID.
  * `PATCH /tools/{id}`: Update a tool.
  * `DELETE /tools/{id}`: Delete a tool.
  * `GET /tools`: List all tools.
  * `GET /tools/search`: Search tools by name or description.

* **Tool Operations:**
  * `POST /tools/{id}/operations`: Add an operation to a tool.
  * `GET /tools/{id}/operations`: Get all operations for a tool.
  * `GET /tools/{id}/spec-operations`: List operations from the OpenAPI spec.
  * `POST /tools/{id}/call-operation`: Call a tool operation.

* **Tool Relationships:**
  * `POST /tools/{id}/filestores/{filestore_id}`: Add a file store to a tool.
  * `POST /tools/{id}/filters/{filter_id}`: Add a filter to a tool.
  * `POST /tools/{id}/dependencies/{dependency_id}`: Add a dependency to a tool.

* **Tool Catalogue Management:**
  * `POST /tool-catalogues`: Create a new tool catalogue.
  * `GET /tool-catalogues/{id}`: Get a tool catalogue by ID.
  * `POST /tool-catalogues/{id}/tools`: Add a tool to a catalogue.

* **Chat Session Integration:**
  * `POST /chat-sessions/{session_id}/tools`: Add a tool to a chat session.
  * `DELETE /chat-sessions/{session_id}/tools/{tool_id}`: Remove a tool from a chat session.

* **Model Context Protocol (MCP) Integration:**
  * `POST /tools/{toolSlug}/mcp`: Default MCP endpoint using StreamableHTTP format for modern clients.
  * `GET /tools/{toolSlug}/mcp/sse`: SSE endpoint for older/legacy MCP clients.
  * `POST /tools/{toolSlug}/mcp/message`: Message endpoint for older/legacy MCP clients.

**5a. Access methods: Chat, REST API, MCP**

A tool is a chat capability first. Reaching it from an App on the gateway is optional, and each way of doing so is an *access method* an administrator switches on per tool.

| Access method | What it is | Switch | Served by |
|---|---|---|---|
| Chat | Chats and agents that have the tool call its operations | always on | chat session (`chat_session/`) |
| REST API | `POST /tools/{slug}` with `{operation_id, parameters, payload, headers}` | `rest_access_enabled` | embedded gateway and edge gateways (`proxy/proxy.go` `handleToolRequest`) |
| MCP | `/tools/{slug}/mcp` (Streamable HTTP) and `/tools/{slug}/mcp/sse` + `/mcp/message` | `mcp_access_enabled` | the same gateways (`handleMCPTool*`) |

* **Storage.** `models.Tool.RESTAccessDisabled` / `MCPAccessDisabled`, stored inverted on purpose. The zero value means "enabled", so a row that predates the switches, and a snapshot from a hub that does not send them, keep both methods on. Avoids the GORM `default:true` trap as well. Read them only through `RESTAccessEnabled()`, `MCPAccessEnabled()` and `AppGrantable()`. A `CLIENT` tool has no gateway endpoint: all three are false for it, and the API refuses a switch set to `true` on one (400).
* **Defaults.** A new tool is **chat only** (both off): `models.DefaultToolRESTAccessEnabled` / `DefaultToolMCPAccessEnabled`, applied in the one place every creator passes through, `services.CreateToolWithOptions` (`CreateTool` and `CreateToolWithDB` delegate to it with no options; callers are the admin API, import wizard, submission approval and plugin gRPC). The admin API creates a tool there in one step (`ToolCreateOptions`: operations, namespace, live state, access methods), so the create hooks and the single `system.tool.created` event describe the tool as it will be served, and a refused namespace leaves no tool behind. Existing tools stay on. `ToolInput` takes `rest_access_enabled` / `mcp_access_enabled` as optional booleans: omitted on create means the default, omitted on update means unchanged. Both fall under `tools:write`.
* **Enforcement** is at request time in the shared proxy handlers, so the embedded gateway and the edge agree and the cached MCP server is irrelevant: a switched-off method answers **403** (`REST API access is not enabled for this tool` / `MCP access is not enabled for this tool`). It is a 403 and not the uniform 401 because the check only runs after the App ACL has passed; a 401 would send an MCP client into an OAuth re-authorisation loop and a 404 makes clients probe the SSE transport. A caller whose App does not hold the tool still gets the uniform 401.
* **Same rules on both methods.** REST refuses an `operation_id` that is not on the tool's whitelist (403), as MCP and chat always did; an empty whitelist allows nothing; a missing `operation_id` is a 400. Input filters cannot change the operation (`scripting.RunToolInputFilters` takes back only parameters, payload and headers). `services.GetToolBySlug`, the gateway's lookup, resolves active tools only, matching the edge, which never receives an inactive tool.
* **Chat only means not in the portal.** A tool with both methods off (every client tool, the built-in Generative UI tool included) is offered in the chat tool picker and nowhere else: `models.AccessibleToolQuery` (Browse and the asset page) filters on `AppGrantableToolScope`, the per-catalogue page and `GET /common/tools/:id/docs` skip it, and `GET /common/accessible-tools?app_grantable=true` (the App builder) leaves it out while the same endpoint without the flag feeds the chat picker.
* **Apps.** Binding a chat-only tool to an App grants nothing, so it is refused with `ErrResourceNotAppGranted` (400) in `CreateApp`, `CreateAppWithNamespace`, `UpdateApp` and `AddToolToApp` (`services.rejectChatOnlyTools`). As with plugin resources, tools already bound to the App are exempt, so an update that resends the App's whole tool list still works after an administrator switched one of them off; the gateway refuses that tool instead and the portal App page says why. The OAuth consent screen offers an App only if it has a tool with MCP access on, and names every tool the token will reach.
* **API shape.** Tool responses (`ToolResponseAttributes`, one named type replacing seven copies) embed `ToolGatewayAccess`: `slug`, `rest_access_enabled`, `mcp_access_enabled`, `app_grantable`, `rest_endpoint_url`, `mcp_endpoint_url`. The URLs are built server-side from `TOOL_DISPLAY_URL` (else `PROXY_URL`) and the stored slug, because the slug is transliterated (`gosimple/slug`) and cannot be rebuilt from the name in a browser. Portal catalogue items carry the two flags and, for a method that is on, its URL.
* **Edge.** `ToolConfig.rest_access_disabled` (19) and `mcp_access_disabled` (20) in `proto/common.proto`, copied by `syncTools` into `database.Tool` and by `convertDatabaseToolToModel` into the `models.Tool` the proxy reads. Tool events (`system.tool.*`) are now among the control server's config topics, the admin `updateTool` / `createTool` handlers and the operation add/remove services emit `EmitToolUpdated`, so flipping a switch or editing the whitelist marks edges as pending. An edge older than this change ignores the switches and keeps serving both methods.

**5b. Internal hosts (w4e)**

A tool's calls (`universalclient`) refuse internal network addresses by default, as every client whose destination comes from stored configuration does: a tool's spec can be a community submission. `universalclient.NewClient`'s HTTP client is `netguard.Exemption{}.HTTPClient` (URL policy on every request, redirects included, and the dial-time check). An administrator's per-tool **Allow internal host** switch (`models.Tool.AllowInternalHost`, `allow_internal_host` on `ToolInput`/`ToolResponseAttributes`) exempts the tool's own API host (`WithAllowInternalHost`, `netguard.ExemptionFor(true, baseURL)`); every other internal address stays blocked, and `LLM_UPSTREAM_ALLOWED_HOSTS` still applies. Every caller passes it: the tool service (`CallToolOperation`), chat (`chat_session`), the gateway's tool routes (`proxy.getParsedOpenAPISpec`) and edges (`GatewayServiceAdapter.CallToolOperationContext`, from `ToolConfig.allow_internal_host`).

* **Who sets it.** Only an administrator (`IsAdmin`): `api.allowInternalHostUpdate` answers 403 to anyone else who sets or changes it; omitted keeps the stored value. Object hooks cannot change it (`models.KeepAllowInternalHost` in the hook manager), the plugin service API never touches it, and submissions never carry it: a payload naming `allow_internal_host` is refused on create, update and approval (`ErrSubmissionAllowInternalHost`), an update submission never applies it, and approval creates the tool with it off.
* **UI.** The tool form's **Network** section (non-client tools), with the shared admin-only `AllowInternalHostSwitch` (read-only for others; never in the portal).

*Tools and MCP servers.* An **MCP server** (`features/TykMCPIntegration.md`) is a different object: an MCP endpoint served by a **Tyk Gateway**, which AI Studio catalogues and issues Tyk keys for; its traffic never passes through AI Studio. A Tool's MCP endpoint is served by **AI Studio**, runs the tool's filters, and takes the App credential. User-facing text calls the latter "the tool's MCP endpoint", never an "MCP server", and calls an MCP server's primitives "MCP tools". The shared wording lives in `admin/components/tools/toolsVsMcpServers.js`; the portal labels every endpoint with `Served by AI Studio` or `Served by Tyk Gateway` and builds one MCP client configuration for both kinds in `portal/components/connect/mcpConfig.js`.

**6. Model Context Protocol (MCP) Support**

The Tool System provides native integration with the Model Context Protocol (MCP), enabling seamless connectivity with MCP-compatible AI clients such as Claude Desktop, VS Code, Zed, and other AI applications. It is an access method of a tool and is off until an administrator switches it on (section 5a).

* **Dual Transport Support:**
  * **StreamableHTTP Transport (Default):** Modern, efficient single-endpoint transport (`/tools/{toolSlug}/mcp`) using streamable HTTP format. This is the recommended default endpoint for all new MCP client integrations.
  * **SSE Transport (Legacy):** Dual-endpoint transport (`/tools/{toolSlug}/mcp/sse` + `/tools/{toolSlug}/mcp/message`) for older MCP clients that require Server-Sent Events compatibility.

* **Automatic Tool Conversion:**
  * Tools with OpenAPI specifications are automatically converted to MCP-compatible tool definitions.
  * Parameter types, descriptions, and requirements are mapped from OpenAPI schemas to MCP parameter formats.
  * Tool dependencies and filters are preserved in the MCP context.

* **Authentication & Security:**
  * MCP endpoints use Bearer token authentication via the `Authorization` header.
  * Same authentication and authorization model as regular tool API endpoints.
  * Tool access is controlled through user app permissions and group memberships.

* **MCP Server Implementation:**
  ```go
  type MCPServerCache struct {
      SSEServer         *server.SSEServer           // SSE transport server
      StreamableServer  *server.StreamableHTTPServer // StreamableHTTP transport server
      MCPServer         *server.MCPServer           // Underlying MCP server
      ToolVersion       int64                       // Tool version for cache invalidation
      OperationHash     string                      // Hash of operations for change detection
  }
  ```

* **Dynamic Server Management:**
  * MCP servers are created on-demand when tools are first accessed.
  * Servers are cached and automatically invalidated when tools are updated.
  * Operation hash detection ensures MCP schemas stay synchronized with tool changes.

* **Client Integration Examples:**
  * **Claude Desktop:** Uses `mcp-remote` with Bearer authentication for secure connection.
  * **VS Code:** Supports StreamableHTTP transport for improved performance.
  * **Custom Clients:** Can use standard MCP SDK with either transport method.

* **Tool Operation Mapping:**
  * OpenAPI operations become MCP tools with matching names and descriptions.
  * Request parameters are mapped to MCP tool arguments with proper typing.
  * Tool responses are formatted as MCP text content with JSON serialization when appropriate.

* **Tool Annotations:**
  * Each operation's MCP annotations are derived from its HTTP method:

    | Method | `readOnlyHint` | `destructiveHint` | `idempotentHint` |
    |---|---|---|---|
    | `GET`, `HEAD`, `OPTIONS` | `true` | `false` | `true` |
    | `PUT`, `DELETE` | `false` | `true` | `true` |
    | `POST`, `PATCH` | `false` | `true` | `false` |

  * `openWorldHint` is `true` for every operation: they all reach a third-party API.
  * The HTTP method only approximates what an operation does, so a spec can
    override any hint per operation with a boolean extension:

    ```yaml
    paths:
      /search:
        post:
          operationId: searchRates
          x-mcp-read-only: true      # a POST that only reads
          x-mcp-destructive: false
          # x-mcp-idempotent, x-mcp-open-world are also honoured
    ```

  * A non-boolean extension value is ignored and the method-derived hint stands.

**7. Potential Considerations & Future Enhancements**

* **Additional Tool Types:** Support for non-REST tool types (e.g., database queries, custom functions).
* **Enhanced Privacy Controls:** More granular privacy scoring system and per-operation privacy scores.
* **Performance Optimization:** Caching of tool execution results and parallel execution of multiple tool calls.
* **Advanced Dependency Management:** Versioning of tools and dependencies and conditional dependencies based on context.
* **Improved Documentation:** Structured documentation format for better LLM understanding and automatic example generation.
* **Analytics Integration:** Tracking of tool usage patterns and performance metrics for tool operations.
  Tool calls are recorded per operation wherever they are served. On an edge
  Microgateway, `MicrogatewaAnalyticsHandler.RecordToolCall` queues the call to
  the analytics pulse plugin's buffer; the next pulse (every 30 seconds by
  default) batches it into the gRPC `AnalyticsPulse` message as a
  `ToolCallProto`, and the control server's `SendAnalyticsPulse` handler
  records it exactly as it would a locally served call. `tool-usage-statistics`,
  `tool-operations-usage-over-time` and `tool-calls-per-day` therefore count
  edge and embedded-gateway traffic alike.
* **Enhanced Security:** More authentication methods, request signing and verification, and rate limiting.

**Declarative management:** Tools can be created, updated and deleted by a caller-defined `external_id` (`PUT /api/v1/tools/by-external-id/{external_id}`); see [External IDs](ExternalIDs.md).
