## LLM Management & Configuration

**1: Overview & Purpose**

The LLM Management & Configuration system allows administrators to define, manage, and configure the Large Language Models (LLMs) accessible through the Midsommar platform. This is primarily done via a dedicated **Admin UI** (a React application located in `ui/admin-frontend`) and its backing API. This system encompasses registering different LLM providers, securing their credentials, defining accessible sub-models, and configuring default generation parameters.

**Key Objectives:**

*   **Centralized Management:** Provide a single interface (**Admin UI** / API) to manage all integrated LLM providers and their configurations (`models.LLM`).
*   **Vendor Integration:** Support various LLM vendors (OpenAI, Anthropic, GoogleAI, Ollama, etc.) by storing necessary details (API endpoints, credentials via **Secrets Management**) and abstracting vendor-specific logic using the `models.LLMVendorProvider` interface.
*   **Model Control:** Allow administrators to specify which specific models within a provider are accessible (`llm.AllowedModels` using regex patterns) and set a default model (`llm.DefaultModel`).
*   **Selectable models (Bedrock, TAS-35):** `llm.SelectableModels` (JSON column `selectable_models`, schema 50) lists the Bedrock model ids a client may pick per request on the Anthropic Messages bridge (`/anthropic/{slug}/v1/messages`). `services.WithSelectableModels` (an `LLMOption`, passed on create and PATCH; other `UpdateLLM` callers keep the stored list) trims and deduplicates the ids, stores an empty list as nil, and returns an `LLMValidationError` (400) when the vendor is not Bedrock or `allowed_models` refuses an entry (`modelmatch.AllowedStrict`), so a REST create or PATCH that narrows `allowed_models` under a selectable model is refused too. The allowed-model helpers (`AddAllowedModel`, `RemoveAllowedModel`, `ClearAllowedModels`) do not re-check the list; the proxy stays fail-closed, as it offers and accepts only selectable models that `allowed_models` permits. A PATCH that moves an LLM with a stored list off Bedrock is a 400 unless it also sends `selectable_models: []`. PATCH keeps the list when the key is absent and clears it for `null` or `[]`. The proxy (`resolveAnthropicModelID`, `anthropicSelectableModels`) accepts a request's `model` only when it equals a listed id that `allowed_models` permits and calls Bedrock with it; another model is 403 `permission_error` naming the selectable models; an empty `model`, or a route with no list, gets `default_model` as before. Discovery (`GET /anthropic/{slug}/v1/models`) lists the same ids. **Admin UI** (gkwm.4): `LLMForm.js` has a Bedrock-only "Selectable Models" chip input under Allowed Models (deduplicated; a server 400 starting with `selectable` shows on the field) and sends `selectable_models: []` for other vendors, so moving a provider off Bedrock clears the list; `LLMDetails.js` lists them for Bedrock providers; `llmService.updateLLM` (quick-start wizard) omits the field for Bedrock unless given a list, so it keeps the stored one. **Edges** (gkwm.3): the snapshot carries it as `LLMConfig.selectable_models` (field 36, JSON array, empty when none so an LLM without it keeps its checksum; setting or changing it marks edges pending) into the edge's `llms.selectable_models` (`edge_sync_service.go`, and `convertPBLLMToDatabase` on the in-memory path), decoded onto the proxy's `models.LLM` by `gateway_adapter.go`, so the edge's bridge resolves and lists models as the hub does. Edges released before it ignore the field and use `default_model`. Not yet on the management gRPC, SDK, `mgw llm` CLI or plugin protos (midsommar-clean-ms2g).
*   **Parameter Tuning:** Enable the definition of default generation parameters (temperature, max tokens, system prompts, etc.) for specific model names using `models.LLMSettings`. These serve as base configurations that can potentially be overridden elsewhere. *(Note: Chat-specific prompt templates are managed separately via Chat configuration and components like `PromptTemplateManager.js`)*.
*   **Security & Compliance:** Manage API keys securely (**Secrets Management**), associate **Filters** with LLMs, and track privacy scores.
*   **Cost Awareness:** Integrate with **Budgeting** (setting `llm.MonthlyBudget`) and **Pricing** systems (linking model usage to costs via response analysis defined in `LLMVendorProvider.AnalyzeResponse`).
*   **Model Usage Visibility:** Answer "who is using model X?" from the provider details page. The "Models in use" table (`GET /analytics/total-cost-per-vendor-and-model?llm_id=`, `analytics.GetTotalCostPerVendorAndModel`) lists every model served through the provider with request count, distinct app count and last-used time, sortable by any column. Clicking a model opens `LLMModelDetails` (`/admin/llms/:id/models?model=`), which charts that model's usage (`GET /analytics/usage` with `model_name`) and lists the apps that called it with owner email and first/last use (`GET /analytics/apps-for-model`, `analytics.GetAppsForModel`). Everything is read from `llm_chat_records`, which both the embedded gateway and the edge analytics pulse populate, so no schema or data-plane change was needed. The view is scoped to the LLM entry (`llm_id`) rather than vendor-wide. Aggregated timestamps (`MAX(time_stamp)`) are scanned through `analytics.ScanTime` because SQLite returns them as text.
*   **Body Logging Controls:** `llm.DontLogBodies` blanks both bodies on every `ProxyLog` the proxy writes for that LLM, and is synced to edges in the config snapshot. On the microgateway there is also a gateway-wide switch: `ANALYTICS_STORE_REQUESTS` / `ANALYTICS_STORE_RESPONSES` (default `false`, truncated to `ANALYTICS_MAX_BODY_SIZE`) decide what is stored on the edge's `analytics_events` (`requestBodyToStore` / `responseBodyToStore` in `analytics_handler.go`). The pulse is given the row as it will be stored (built in memory by `RecordExchange` before the batched writer inserts it), so `include_request_response_data` can only send bodies both switches allow.
*   **Activation Control:** Enable/disable specific LLM providers (`llm.Active`), which triggers a configuration reload in the **Proxy**.

**User Roles & Interactions:**

*   **Administrator (via User Management):** Configures LLM providers (`models.LLM`) and default model settings (`models.LLMSettings`) via the **Admin UI** or API (`api/llm_handlers.go`, `api/llm_settings_handlers.go`). Manages API keys (**Secrets Management**). Associates **Filters**. Sets **Budgeting** limits. Defines **Pricing**. Monitors usage (**Analytics**).
*   **AI Developer/App Owner (via User Management):** Selects available LLMs for their applications (**App Management**). May override default `LLMSettings` within their application logic or `ChatSession`. Interacts via the Developer Portal UI or API.
*   **End User (Chat):** Interacts indirectly. Requests are routed by the **Proxy** to the appropriate LLM based on configuration. Chat behavior is influenced by the applied `LLMSettings` and potentially chat-specific prompt templates.

**2: Architecture & Data Flow**

**Core Components & Interactions:**

*   **Admin UI (`ui/admin-frontend`):** A React frontend application using Material UI components. Its static build (`index.html`, JS/CSS assets in `/static`, images in `/logos`) is served by the Go API server (`api/api.go`). It interacts with the `/api/v1/*` endpoints for management tasks.
*   **API Handlers (`api/llm_handlers.go`, `api/llm_settings_handlers.go`, `api/api.go`):** Expose REST endpoints (primarily under `/api/v1/`) for CRUD operations on LLMs and LLMSettings. Called by the **Admin UI** or directly via API. Trigger **Proxy** reloads (`proxy.Reload()`) on relevant changes to LLM configurations. Also responsible for serving the **Admin UI** static files.
*   **LLMService (`services/llm_service.go`):** Contains business logic for managing `models.LLM` entities. Handles CRUD, validation (`IsModelAllowed`), fetching active LLMs for the proxy (`GetActiveLLMs`), and interacts with the Database and **Secrets Management**.
*   **LLMSettingsService (`services/llm_settings_service.go`):** Contains business logic for managing `models.LLMSettings` entities (default model parameters). Interacts with the Database.
*   **Database (`models/llm.go`, `models/llm_settings.go`, `models/ivendor.go`):** Stores LLM provider configurations (`llms` table), default model parameter settings (`llm_settings` table), and defines the `LLMVendorProvider` interface. Also stores relationships like `llm_filters`. Usage data is stored in `llm_chat_records`.
*   **Proxy (`proxy/proxy.go`):**
    *   Loads active LLM configurations on startup and reload (`loadResources` called by `Reload`). Stores them in an internal map (`p.llms`) keyed by a URL-friendly slug (`slug.Make(llm.Name)`), protected by a RWMutex (`p.mu`).
    *   Handles incoming requests (`/llm/{rest|stream}/{llmSlug}/...`). Looks up LLM config using `GetLLM(llmSlug)` (read-locked access to `p.llms`).
    *   Uses the `switches` package to invoke vendor-specific logic based on `llm.Vendor` via the `models.LLMVendorProvider` interface (e.g., `SetVendorAuthHeader`, `ProxyScreenRequest`).
    *   Resolves credentials via **Secrets Management**.
    *   Validates requested sub-models against `llm.AllowedModels` (using `LLMService.IsModelAllowed`).
    *   Applies associated **Filters**.
    *   Interacts with **Budgeting** service (`BudgetService.CheckBudget`).
    *   Analyzes responses using vendor-specific logic (`LLMVendorProvider.AnalyzeResponse`/`AnalyzeStreamingResponse`) for logging usage data (tokens, cost) to `llm_chat_records`, which feeds **Pricing** and **Analytics**.
*   **Vendor Switching (`switches/switches.go`, `models/ivendor.go`):** Uses a map (`VendorMap`) to look up the correct `models.LLMVendorProvider` implementation based on `llm.Vendor`. This interface defines methods for vendor-specific actions like authentication, request screening, response analysis, and driver/embedder creation. Implementations reside in the `vendors/` directory.
*   **ChatSession (`chat_session/chat_session.go`):** Can load `LLMSettings` based on the model being used to apply default parameters. Uses `llmSettings.GenerateOptionsFromSettings` to prepare call options for the `langchaingo` library.
*   **Secrets Management (`secrets` package):** Securely stores and retrieves sensitive data like `llm.APIKey` and `llm.APIEndpoint`.
*   **Filters (`features/Filters.md`, `models/filter.go`):** LLMs can be associated with Filters.
*   **Budgeting (`features/Budgeting.md`, `services/budget_service.go`):** LLMs can have monthly spending limits.
*   **Pricing (`features/Pricing.md`, `models/model_price.go`):** Defines model costs, used by response analysis and **Budgeting**.

**Data Flows:**

The overall process involves several distinct flows: Admin Configuration, Proxy Initialization/Reload, Request Handling, and UI Serving.

**Flow 1: Admin Configuration**

This flow describes how an administrator defines or updates LLM providers and settings using the UI.

```mermaid
graph TD
    AdminUI[/"Admin UI (React App)"/] -- "1: API Call /api/v1/{llms|llm-settings}" --> API["API Handlers (Go)"];
    subgraph "API Backend Processing"
        API -- "2a: Call LLMService" --> LS["LLMService"];
        LS -- "3a: Store LLM (Refs Secret)" --> DB1[(Database - llms)];
        LS -- "4a: Store Secret" --> SM["Secrets Management"];
        API -- "2b: Call LLMSettingsService" --> LSS["LLMSettingsService"];
        LSS -- "3b: Store Settings" --> DB2[(Database - llm_settings)];
    end
    API -- "5: If LLM changed, Trigger Proxy.Reload()" --> P["Proxy (Reload Triggered)"];

    style AdminUI fill:#lightblue,stroke:#333,stroke-width:2px
    style SM fill:#f9f,stroke:#333,stroke-width:2px
```

**Flow 2: Proxy Initialization / Reload**

This flow shows how the Proxy loads or reloads its internal configuration based on active LLMs in the database.

```mermaid
graph TD
    P_Start["Proxy Startup / Reload Trigger"] --> P["Proxy"];
    P -- "1: Call internal loadResources()" --> LS["LLMService"];
    LS -- "2: GetActiveLLMs()" --> DB[(Database - llms)];
    LS -- "3: Resolve Secrets" --> SM["Secrets Management"];
    LS -- "4: Return Active LLM Configs" --> P;
    P -- "5: Update internal p.llms map (Write Lock)" --> P_State["Proxy Internal State (p.llms map)"];

    style SM fill:#f9f,stroke:#333,stroke-width:2px
```

**Flow 3: Request Handling**

This flow details how an incoming user request for an LLM is processed by the proxy.

```mermaid
graph TD
    UserApp["User Application / ChatSession"] -- "1: Request /llm/{type}/{slug}/..." --> P["Proxy"];
    P -- "2: GetLLM(slug) from p.llms (Read Lock)" --> P_State["Proxy Internal State (p.llms map)"];
    P -- "3: Check Budget" --> BS["Budget Service"];
    P -- "4: Check Allowed Model" --> LS["LLMService"];
    P -- "5: Apply Filters" --> FS["Filter Service"];
    P -- "6: Use 'switches' -> LLMVendorProvider" --> VP{"LLMVendorProvider Interface"};
    subgraph "Vendor Interaction"
      VP -- "7: SetVendorAuthHeader, ProxyScreenRequest" --> VendorAPI["LLM Vendor API"];
      P -- "8: Forward Request" --> VendorAPI;
      VendorAPI -- "9: Response" --> P;
    end
    P -- "10: Use 'switches' -> LLMVendorProvider" --> VP;
    VP -- "11: AnalyzeResponse (Tokens/Cost)" --> P;
    P -- "12: Log Usage (llm_chat_records)" --> DB[(Database)];
    P -- "13: Return Response" --> UserApp;

    style P_State fill:#eee,stroke:#333,stroke-width:1px,stroke-dasharray: 5 5
    style BS fill:#ccf,stroke:#333,stroke-width:2px
    style FS fill:#cfc,stroke:#333,stroke-width:2px
    style VP fill:#ffcc99,stroke:#333,stroke-width:2px
```

On the OpenAI-compatible `/ai/{slug}/v1/chat/completions` hop, steps 2-13 run once per rung of the LLM's failover waterfall: if the primary's upstream fails with a triggering status, times out or cannot be reached, the same request is re-targeted at the next `(LLM, model)` rung before an error is returned to the caller (see **Failover Waterfalls** under Implementation Details).

**3: Implementation Details**

*   **`models.LLM` Structure:**
    *   `Name`: User-friendly name (e.g., "OpenAI GPT"). Used to generate the slug key for the proxy map (`slug.Make(llm.Name)`).
    *   `APIKey`, `APIEndpoint`: References to secrets stored via **Secrets Management**, or literal values.
    *   **Credentials at rest (aa5, 2.3):** a literal `api_key`, and the literal values of credential metadata keys (`models.IsCredentialMetadataKey`: the name contains `key`, `secret` or `token`, such as Bedrock's `aws_access_key_id`, `aws_secret_access_key` and `aws_session_token`), are stored as `secrets.EncryptValue` output (`$ENC/`) when `TYK_AI_SECRET_KEY` is set (`models/llm_credentials.go`). `$SECRET/` and `$ENV/` references, empty values and `[redacted]` are never encrypted (`models.LLMCredentialValue`).
        *   `LLM.BeforeSave` encrypts; `AfterSave` and `AfterFind` decrypt, so every gorm reader (the service getters, preloads into Chat and the like, the snapshot builder) sees plaintext. Metadata is replaced by a copy, so a map a caller shares is never changed.
        *   An unchanged credential is saved with the ciphertext it was read from (`llmCiphers`, by LLM and field), so saving an unchanged LLM writes an unchanged row, and edges' config checksums stay put (the snapshot is built from decrypted values).
        *   A value that does not decrypt (the key unset or changed; there is no rotation tool) reads as `secrets.RefusedCredential`, is logged without the value, and a save keeps the stored ciphertext. `secrets.ForEdgeCredential` also refuses a value still `$ENC/`.
        *   The one column update of these columns, `UpdateLLMMetadata`, encrypts with `models.EncryptLLMMetadata`; `TestLLMCredentialColumnsAreOnlySavedWhole` fails on any new `Update("api_key"|"metadata")` or map update of an LLM.
        *   `models.BackfillLLMCredentialEncryption` (startup, after the resource signing backfill) encrypts rows written in plaintext: idempotent, with a compare-and-set on the values read, so replicas starting together and edits made meanwhile are safe. Without a key nothing changes, as before (with the existing warnings).
        *   `SchemaVersion` and `MinReaderSchemaVersion` are 23 (no schema change): a headless replica built before the encryption refuses the database rather than sending ciphertext as a key.
    *   **Credentials leaving the process:** `system.llm.created`/`updated` events (and so plugin subscribers and `cluster_events`) carry `models.RedactLLMCredentials`' copy: literal credentials `[redacted]`, references kept. Object hooks, before and after, get the same copy (`HookManager.sanitizeObject`), and a before-hook's result that still reads `[redacted]` gets the original back (`models.RestoreLLMCredentials`); a credential the hook sets is used. SQL is logged without values at every level, Studio's `GormLogger.ParamsFilter` and the edge's `ParameterizedQueries`; `DB_LOG_SQL_PARAMS=true` brings them back for local debugging, with a warning at start.
    *   `Vendor`: Enum (`openai`, `anthropic`, etc.) used by `switches` to select the correct `LLMVendorProvider`.
    *   `DefaultModel`: Default sub-model if not specified in request.
    *   `AllowedModels`: List of *regex patterns*. Checked by `LLMService.IsModelAllowed`. Empty list allows all. The matching rule itself lives in `pkg/modelmatch` so the proxy (request time), the LLM service (save time) and the failover validator agree.
    *   `Failover`: Ordered waterfall of `{llm_id, model}` fallback rungs plus optional triggers (`models.LLMFailover`, JSON column via Scanner/Valuer, NULL when empty). See **Failover Waterfalls** below.
    *   `Active`: Boolean flag. Only active LLMs are loaded by the proxy during `loadResources`.
    *   `Filters`: Many-to-many relationship.
    *   `MonthlyBudget`, `BudgetStartDate`: Configuration for the **Budgeting** system.
    *   Metadata fields: `PrivacyScore`, descriptions, `LogoURL`.
*   **`models.LLMSettings` Structure:**
    *   `ModelName`: Specific model identifier (e.g., "gpt-4").
    *   Generation Parameters: `MaxLength`, `MaxTokens`, `Temperature`, etc. Mapped to `langchaingo/llms.CallOption` via `GenerateOptionsFromSettings`. Used by `ChatSession`. A zero `Temperature`, `TopP` or `TopK` is not sent, so the vendor default applies; the admin form's default preset is 0 for temperature and top_p because current Anthropic models (Claude Sonnet 5 and later) reject any sampling parameter (lsj.31).
    *   **Seeded default and catalogue (TAS-76):** `models.DefaultBootstrapModels` seeds a new install's Anthropic LLM on `claude-sonnet-5-5` (`TestDefaultBootstrapModelsAreInCatalogue` keeps it in `DefaultLLMSettings`); its catalogue entry and the UI preset (`modelPresets.js`) send no sampling. Claude models Anthropic lists as deprecated or retired stay in the catalogue and presets under a Legacy group (comments and order only, no schema field), so existing LLMs keep their settings. Upgrades change no data.
    *   **Claude capability table (TAS-76):** `third_party/langchaingo/llms/anthropic/capabilities.go` (`ModelCapabilities`, `NormalizeModelID`) says per model whether it rejects sampling parameters (`NoSampling`), takes only adaptive thinking (`AdaptiveThinkingOnly`), rejects a forced tool choice (`NoForcedToolChoice`) and thinks by default (`ThinksByDefault`). IDs are normalized first (Bedrock region prefixes and `-v1:0`, Vertex `@...`, dated snapshots, ARN paths), so every spelling of a model matches; an unknown model gets the zero value and its request goes out as configured. The Anthropic driver, the proxy translators, and Studio chat (thinking replay, 16,000 max-token floor) use it; the guardrail and Semantic Router judges normalize Claude IDs with `NormalizeModelID` in `llmclient.ReasoningModel` to pick their larger token limit.
    *   `SystemPrompt`: Default system prompt.
*   **`models.LLMVendorProvider` Interface (`models/ivendor.go`):** Defines the contract for vendor implementations:
    *   `GetTokenCounts`: Extracts token counts from a response choice.
    *   `GetDriver`: Creates a LangchainGo `llms.Model` instance.
    *   `GetEmbedder`: Creates a LangchainGo `embeddings.EmbedderImpl` instance (if supported).
    *   `AnalyzeResponse`/`AnalyzeStreamingResponse`: Processes HTTP responses to extract token usage, calculate cost (using **Pricing** data), and prepare data for logging.
    *   `ProxySetAuthHeader`: Modifies the outgoing HTTP request to add vendor-specific authentication headers.
    *   `ProxyScreenRequest`: Validates or modifies the incoming request before proxying.
    *   `ProvidesEmbedder`: Indicates if the vendor implementation supports embedding.
*   **Proxy Loading & Access:**
    *   `proxy.loadResources()` fetches active LLMs using `service.GetActiveLLMs()`.
    *   Configurations are stored in `proxy.llms` (a `map[string]*models.LLM`), keyed by slug.
    *   Access to `proxy.llms` is protected by `proxy.mu` (RWMutex). `GetLLM` uses `RLock`. `loadResources` (called by `Reload`) uses `Lock`.
*   **Failover Waterfalls (`proxy/failover.go`, `services/llm_failover_validate.go`):**
    *   An LLM may carry `Failover.Targets`, an ordered list of `(llm_id, model)` rungs, and `Failover.Triggers` (`status_codes`, default 408/429/500/502/503/504; `on_timeout`; `on_connection_error`; `attempt_timeout_seconds`). Only 5xx, 408 and 429 may trigger failover: other 4xx are caller or config errors every rung would repeat.
    *   **Save-time validation** (`Service.ValidateLLMFailover`, run by `CreateLLM`/`UpdateLLM`): each rung's model must satisfy the target's `AllowedModels`; the target must exist, be active, not be the primary, have a privacy score at least the primary's, and be in the primary's namespace or global; no duplicates; at most 10 rungs. Failures are `*LLMFailoverValidationError{Index, Field, Detail}` which the API returns as 400 naming the rung. `DeleteLLM` refuses (API 409) while another LLM's waterfall references the target.
    *   **Runtime** lives on the outer `/ai/{slug}/v1/chat/completions` hop (also reached by the unified `/v1/chat/completions` router and the Enterprise model router), the only hop holding a vendor-neutral request. `planFailover` builds `[primary, rungs...]`, re-checking each rung at request time (loaded and active, model still allowed, advisory budget check) and skipping unusable rungs with a warning. Each attempt re-targets the request at the rung's LLM and model via the loopback `/llm/call/{slug}` hop, so auth, budget, filters, vendor auth and analytics run per attempt as for a plain request. Bedrock rungs run inline through the AWS SDK with the same open-then-write split.
    *   `shouldFailover` moves to the next rung on a triggering status, on the attempt timeout (`attempt_timeout_seconds`), which for a streamed attempt, Bedrock included, holds only until the first output (`streamAttempt`, `proxy/stream_attempt.go`; a turn of only tool calls reaches the bridge once it is complete on the langchaingo vendors, so the timeout covers it whole). Without one, a buffered attempt has the LLM timeout and a streamed one the inner hop's idle limit; the stream duration limit covers all attempts together. It also moves on after a connection error, or when the rung's driver cannot be built; never on `context.Canceled`. Streaming retries only while no frame has been written; after the first frame the existing in-band error behaviour applies.
    *   **Inherited access:** the app was granted the primary, not the rung. The loopback request carries `X-Tyk-Failover-Origin/Attempt/Token` (a per-process random token); `CheckAPICredential` grants access only when the token matches, the app is allowed the origin LLM and the origin's waterfall lists the target. The marker is stripped before any vendor egress and is never honoured from outside.
    *   **Observability:** the client gets `X-Tyk-Served-LLM`, `X-Tyk-Served-Model` and `X-Tyk-Failover: true`; the response `model` echoes the model that answered. Every attempt that calls its vendor writes its own `ProxyLog` (504 for one that timed out, 502 for a vendor that could not be reached), fallback rows carrying `FailoverFromLLMID`/`FailoverAttempt`. The proxy-log endpoints serialise the marker as `failover_attempt` and `failover_from_llm_id` (omitted when nil) alongside `llm_id` and `model_name` (`models.ProxyLogAttributes`, built by `NewProxyLogResponse`); the LLM and App detail pages render it in a Failover column (`FailoverCell`). The served headers are written with the documented case (`X-Tyk-Served-LLM`, assigned directly rather than via `Header.Set`, which would canonicalise it to `X-Tyk-Served-Llm`) and, with `X-Tyk-Served-Model` and `X-Tyk-Failover`, are listed in `Access-Control-Expose-Headers` so browser clients can read them. The marker is carried edge→hub in `AnalyticsEvent.failover_from_llm_id/failover_attempt`; on the microgateway it has to survive the plugin hand-off (`interfaces.AnalyticsData.FailoverFromLLMID/FailoverAttempt`, filled from the merged analytics event in `analytics_handler.go`) or the pulse plugin buffers an unmarked event; request counts should filter `failover_attempt = 0`. Metric `aistudio_llm_failover_total{from_llm,to_llm,reason}`; span attributes `aistudio.failover.*`.
    *   **Edge sync:** `LLMConfig.failover` (JSON) rides the configuration snapshot; the microgateway stores it on `database.LLM.Failover` and `GatewayServiceAdapter` hands it to the shared proxy as `models.LLM.Failover`, so edges fail over identically. Out of scope: pass-through `/llm/call`, the Anthropic-Bedrock bridge and chat sessions. The deprecated `/ai/{slug}/v1/completions` is sent as a one-message chat completion through the same buffered path (`serveBufferedChat`), so it fails over too.
*   **API Endpoints:** Standard RESTful endpoints under `/api/v1/` for `llms` and `llm-settings`, plus search and filtering options. Public endpoints exist for auth and potentially portal features. The root and other non-API routes serve the Admin UI.
*   **Admin UI (`ui/admin-frontend`):** React application built using `npm`. Served statically by the Go API server from the embedded filesystem (`ui/admin-frontend/build`). Communicates with `/api/v1/*` endpoints. Includes components for managing various platform aspects.
*   **Credential Handling:** Uses the `secrets` package. `LLMService` resolves secrets (`secrets.GetValue`) for internal use (proxy) but preserves references for API display.

**4: Use Cases & Behavior**

*   **Admin Registers OpenAI via UI:** Admin uses the **Admin UI**, fills a form for a new LLM. UI sends `POST /api/v1/llms`. Backend service stores LLM, resolves/stores secrets. Handler calls `proxy.Reload()`. Proxy fetches active LLMs including the new one, updates `p.llms` map. (Follows Flow 1 & 2).
*   **Admin Sets GPT-4 Defaults via UI:** Admin uses UI form for LLM Settings. UI sends `POST /api/v1/llm-settings`. Backend service stores settings. (Follows Flow 1).
*   **User Requests GPT-3.5:** Request hits `/llm/rest/openai-gpt/gpt-3.5-turbo`. Proxy finds `openai-gpt` in `p.llms`. Checks budget. Calls `LLMService.IsModelAllowed("gpt-3.5-turbo")`. Uses `switches` -> OpenAI provider -> `ProxySetAuthHeader`, `ProxyScreenRequest`. Forwards request. On response, OpenAI provider's `AnalyzeResponse` calculates tokens/cost. Proxy logs usage. Returns response. (Follows Flow 3).
*   **User Requests GPT-4 via ChatSession:** App uses `ChatSession`. `ChatSession` loads `LLMSettings` for "gpt-4". Applies defaults (Temperature, etc.) via `GenerateOptionsFromSettings`. Sends request via Proxy (Follows Flow 3).
*   **Admin Deactivates Anthropic via UI:** Admin toggles 'Active' switch in UI. UI sends `PATCH /api/v1/llms/{anthropic_id}` with `active: false`. Handler calls `proxy.Reload()`. Proxy reloads, Anthropic is no longer in `p.llms`. Subsequent requests to `/llm/rest/anthropic-claude/...` get 404 from proxy lookup. (Follows Flow 1 & 2).
*   **User Accesses Admin UI:** Browser requests `/`. Go API serves `index.html` from `ui/admin-frontend/build`. Browser loads JS/CSS from `/static/*`. React app initializes and makes API calls to `/api/v1/*` for data. (Follows Flow 4).

**5: Potential Considerations & Future Enhancements**

*   **Vendor Implementation:** Adding new vendors requires implementing the `LLMVendorProvider` interface and registering it in `switches/switches.go`.
*   **UI Completeness:** Ensure the Admin UI provides controls for all relevant `LLM` and `LLMSettings` fields and actions (like managing `AllowedModels` patterns).
*   **Configuration Complexity:** As features grow, managing settings inheritance or environment-specific overrides might become necessary.
*   **Error Handling:** Consistent and informative error handling across different vendor interactions and API responses is crucial.
*   **Performance:** Proxy map lookups (read-locked) should be fast. Potential bottlenecks include DB access during reload, secret resolution, budget checks, and vendor API latency. Response analysis (`AnalyzeResponse`) should be efficient.
*   **Scalability:** Consider the impact of a large number of configured LLMs on proxy reload time and memory usage. The current model loads all active LLMs into the proxy's memory.

This document provides a comprehensive overview of the LLM Management and Configuration system within Midsommar, detailing its architecture, components, distinct data flows, and key implementation aspects based on code analysis and user feedback.

**Declarative management:** LLMs can be created, updated and deleted by a caller-defined `external_id` (`PUT /api/v1/llms/by-external-id/{external_id}`); see [External IDs](ExternalIDs.md).
