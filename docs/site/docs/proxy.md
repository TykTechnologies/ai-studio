# Proxy & API Gateway

The Tyk AI Studio Proxy is the central gateway for all Large Language Model (LLM) interactions within the platform. It acts as a secure, observable, and policy-driven entry point, managing requests from client applications to the configured backend LLM services.

## Gateway Variants

The proxy core library is shared between two gateway variants:

| Variant | Where it runs | Capabilities | Use case |
|---------|---------------|-------------|----------|
| **Embedded Gateway** | Inside AI Studio | LLM proxying, tool calling (REST + MCP), datasource querying. No filters, no middleware, no plugins. | Testing LLM configurations, powering the Chat interface |
| **Microgateway** | Standalone binary, deployed at edge | Full middleware pipeline: authentication, filters, plugins, analytics, budget enforcement, tool calling (REST + MCP), datasource querying | Production data plane in hub-and-spoke deployments |

Both variants use the same core proxy library and access control mechanisms. The key difference is that the embedded gateway is intentionally lightweight, while the Microgateway provides the complete feature set. Tools, datasources, and OAuth state are synced to edge gateways via the hub-spoke configuration system.

## Purpose

The Proxy serves several critical functions:

*   **Unified Access Point:** Provides a single, consistent endpoint for applications to interact with various LLMs.
*   **Security Enforcement:** Handles authentication, authorization, and applies security policies.
*   **Policy Management:** Enforces rules related to budget limits, model access, and applies custom [Filters](./filters.md).
*   **Observability:** Logs detailed analytics data for each request, feeding the [Analytics & Monitoring](./analytics.md) system.
*   **Vendor Abstraction:** Hides the complexities of different LLM provider APIs, especially through the OpenAI-compatible endpoint.

## Core Functions

1.  **Request Routing:** Incoming requests include an `llmSlug` in their path (e.g., `/llm/call/{llmSlug}/...`). The Proxy uses this slug (auto-generated from the LLM configuration name) to identify the target [LLM Configuration](./llm-management.md) and route the request accordingly.

2.  **Authentication & Authorization:**
    *   Validates the API key provided by the client application.
    *   Identifies the associated Application and User.
    *   Checks if the Application/User group has permission to access the requested LLM Configuration based on [RBAC rules](./user-management.md).
    *   The same check applies however the caller authenticated (API key, `Authorization: Bearer` app secret, or an auth plugin) and on every entry point: `/llm/...`, `/ai/...`, `/anthropic/...`, the unified `/v1` endpoint (the vendor prefix of the `model` string) and `/datasource/...`, on AI Studio's embedded gateway and on edge microgateways alike. An App may only call the LLMs and data sources it was granted, plus the fallbacks of a granted LLM's failover waterfall when reached through that waterfall. Naming anything else, including a slug that does not exist, returns `403`.

3.  **Policy Enforcement:** Before forwarding the request to the backend LLM, the Proxy enforces policies defined in the LLM Configuration or globally:
    *   **Budget Checks:** Verifies if the estimated cost exceeds the configured [Budgets](./llm-management.md) for the App or LLM.
    *   **Model Access:** Ensures the requested model is allowed for the specific LLM configuration.
    *   **Filters:** Applies configured request [Filters](./filters.md) to modify the incoming request payload.

4.  **Analytics Logging:** After receiving the response from the backend LLM (and potentially applying response Filters), the Proxy logs detailed information about the interaction (user, app, model, tokens used, cost, latency, etc.) to the [Analytics](./analytics.md) database.

## Endpoints

Every LLM endpoint below authenticates with the same App API key and enforces the same policies, budgets, [Filters](./filters.md) and analytics. They differ in **how the target LLM is chosen** and **what request format they accept**:

| Endpoint | LLM chosen by | Request format | Use it when |
|----------|---------------|----------------|-------------|
| **Main Ingress** — `/v1/chat/completions` | The `model` field, namespaced `{llmSlug}/{model}` | OpenAI Chat Completions only | You want one base URL covering every LLM the App can reach, choosing the model — including across vendors — per request |
| **Decisions** — `/v1/decisions` | The `model` field, namespaced `{llmSlug}/{model}` | OpenAI Decisions | Asking a [decision model](./decision-models.md) typed questions; System One providers (TypeSafe Jev, self-hosted) are translated |
| **Vendor-native** — `/llm/call/{llmSlug}/...` | The URL | The vendor's own API | You are working with a vendor's own SDK, or need a capability the OpenAI schema cannot express |
| **OpenAI-compatible** — `/ai/{llmSlug}/v1/...` | The URL | OpenAI | A client should only ever reach one LLM, or cannot send a namespaced model string |
| **Anthropic Messages** — `/anthropic/{llmSlug}` | The URL | Anthropic Messages | The client speaks the Anthropic Messages API (Claude Code, for example). Bedrock-backed LLMs only |
| **Legacy** — `/llm/rest/{llmSlug}/...`, `/llm/stream/{llmSlug}/...` | The URL | The vendor's own API | Existing integrations only |

The [Developer Portal](./ai-portal.md) shows each of these on an App's detail page, filled in for that App.

### How the vendor URL is built

Every entry point ends up sending the vendor `<LLM API endpoint path> + <the path the request carries>`, with any overlap between the two removed. So an LLM whose endpoint is `https://api.anthropic.com`, `https://api.anthropic.com/v1`, `https://my-proxy/anthropic` or `https://my-proxy/anthropic/v1` is called at `.../v1/messages` in every case, whether the request came through the Main Ingress, the OpenAI-compatible endpoint, or a vendor SDK on the vendor-native endpoint. A version segment is never doubled (`/v1/v1/...`) and never dropped. The same applies to OpenAI-compatible providers that mount their API under a prefix, such as `.../inference/v1` or `.../openai/v1`.

Studio's own chat and agents use the vendor's client library directly rather than the gateway; for Anthropic, that library expects an endpoint ending in `/v1`, and Studio appends it when the configured endpoint has no version segment. If you front a vendor with your own proxy, configure the endpoint as the path your proxy expects to see immediately before the vendor's versioned path.

### 1. Main Ingress (`/v1/chat/completions`)

A single OpenAI-compatible endpoint at the root of the gateway, fronting every LLM the calling App has access to. The LLM is selected per request rather than by URL, so a client can switch model or vendor without changing its base URL or credential.

*   **Models are namespaced:** send `{llmSlug}/{model}` (for example `openai-prod/gpt-4o`) rather than a bare model name — the prefix selects the LLM and is stripped before the request reaches the vendor. A model string without a prefix is rejected with **400**. The split is on the *first* slash, so model names that themselves contain slashes (fine-tune identifiers, for instance) survive intact.
*   **OpenAI format only:** requests and responses use the OpenAI Chat Completions schema whatever the upstream vendor is. For a vendor's own SDK and native parameters, use the vendor-native endpoint instead.
*   **Streaming** is detected from `stream: true`, as on the other endpoints.
*   **Model discovery:** `GET /v1/models` lists every model the authenticated App can call, already namespaced and ready to send back. The list is built from each LLM's allowed-models list plus its default model, so an LLM configured with neither does not appear.
*   `/v1/completions` is served alongside `/v1/chat/completions` for legacy completion-style clients.

    ```bash
    # Example using curl
    curl -X POST "https://your-gateway-host/v1/chat/completions" \
      -H "Authorization: Bearer YOUR_APP_API_KEY" \
      -H "Content-Type: application/json" \
      -d '{
        "model": "my-openai-config/gpt-4-turbo",
        "messages": [{"role": "user", "content": "Hello!"}]
      }'
    ```

    ```python
    # Example using OpenAI Python SDK - one client for every LLM in the App
    import openai

    client = openai.OpenAI(
        base_url="https://your-gateway-host/v1",
        api_key="YOUR_APP_API_KEY"
    )

    response = client.chat.completions.create(
        model="my-openai-config/gpt-4-turbo",       # or "my-bedrock-config/claude-3-5-sonnet"
        messages=[{"role": "user", "content": "Hello!"}]
    )
    print(response.choices[0].message.content)
    ```

*   **Configuration:** the base path defaults to `/v1` but is configurable, and the ingress can be removed entirely — see [Configuring the Main Ingress](#configuring-the-main-ingress) below.

### 2. Vendor-native Endpoint (`/llm/call/{llmSlug}/...`)

*   **Purpose:** pass-through to the vendor's native API for one LLM, with no request manipulation beyond the fields needed for analytics and budgets. Everything after the slug is forwarded to the vendor as-is.
*   **Benefits:** full access to vendor-specific features and resilience to vendor API changes — a new parameter works the day the vendor ships it, with no gateway change.
*   **Streaming:** handled automatically. The endpoint inspects the request and routes it down the streaming or non-streaming path, so a single URL serves both.

    ```bash
    # Example using curl against an Anthropic-backed LLM, in Anthropic's own format
    curl -X POST "https://your-gateway-host/llm/call/my-anthropic-config/v1/messages" \
      -H "Authorization: Bearer YOUR_APP_API_KEY" \
      -H "Content-Type: application/json" \
      -d '{
        "model": "claude-3-5-sonnet-20241022",
        "max_tokens": 1024,
        "messages": [{"role": "user", "content": "Hello!"}]
      }'
    ```

#### Google's Interactions API

Calls to Google's Interactions API (`/v1beta/interactions`, and the same API on Vertex) are refused with `400`, because the gateway cannot meter their usage. Use `generateContent` or `streamGenerateContent`. OpenCode 2.6.6 uses the Interactions API for Google models by default, so it cannot reach Google through the gateway with that default.

#### Gemini Platform (Vertex)

A Gemini Platform (Vertex) LLM serves Google's Gemini models from a Google Cloud project. From AI Studio 2.3 it works on every gateway endpoint: the vendor-native routes, the OpenAI-compatible `/ai/{llmSlug}/v1` endpoint, the Main Ingress `/v1` and routers, in AI Studio's embedded gateway and on edge gateways. Before 2.3 the native routes answered `400` for Vertex LLMs and the OpenAI-compatible endpoints refused them.

*   **Native path.** Send the path the Vertex SDKs send, `/v1/projects/{project}/locations/{location}/publishers/google/models/{model}:generateContent`, or `:streamGenerateContent` for a stream (with `?alt=sse` for Server-Sent Events). For example, `POST /llm/call/{llmSlug}/v1/projects/my-project/locations/us-central1/publishers/google/models/gemini-2.5-flash:generateContent` with a Gemini request body (`contents`, `systemInstruction`, `tools`, `generationConfig`). On `/llm/call/` a Gemini API path (`/v1beta/models/{model}:generateContent`) is accepted too, and mapped to the Vertex path with the LLM's project and location.
*   **Project and location.** A native path reaches only the project and location in the LLM's endpoint. A path that names another project or location is refused with `403` and is not sent to Vertex. For example, a `us-central1` path on an LLM whose endpoint is `my-project:eu` is refused. The project must be written as in the endpoint: a project number is refused when the endpoint names the project ID, even for the same project. A path with an encoded slash (`%2F`) or with a `projects` segment that is not followed by `{project}/locations/{location}` is refused with `403` too. A path with a dot segment (`.` or `..`) is redirected or refused by the gateway's router, and is never sent as it is. A refused request leaves no analytics record. The error says which project and location the LLM may reach. `/ai/`, `/v1` and routers always use the LLM's own project and location, so they are not affected.
*   **Endpoint.** The LLM's API endpoint is `project:location`. The location sets the Vertex host:

    | Endpoint | Vertex host |
    |---|---|
    | `my-project:us-central1` (a region) | `https://us-central1-aiplatform.googleapis.com` |
    | `my-project:us` or `my-project:eu` (a multi-region) | `https://aiplatform.us.rep.googleapis.com`, `https://aiplatform.eu.rep.googleapis.com` |
    | `my-project:global` | `https://aiplatform.googleapis.com` |
    | `https://host/v1/projects/my-project/locations/us-central1` | `https://host`, for example a Private Service Connect endpoint |

    A URL that ends in `/v1/projects/{project}/locations/{location}` names the project and location, so it works on every endpoint. A URL without them (`https://host`) names no project to hold requests to, so a native path that names a project is refused with `403`, and the error says to put the project and location in the endpoint. On `/ai/` and `/v1` it is refused with `400`, because the gateway cannot build the Vertex path. Use `project:location` or a URL ending in `/v1/projects/{project}/locations/{location}`. A malformed endpoint (`my-project`, `a:b:c`) is refused when the LLM is saved.
*   **Credentials.** The gateway authenticates to Vertex with a short-lived Google access token, minted from the LLM's own credential. An App's key never reaches Google. See [LLM Management](./llm-management.md#gemini-platform-vertex-credentials) for what the API key holds. A request whose credential cannot be used (no key, a refused credential, or a token Google would not issue) is answered `502` with `LLM credential not usable` and the reason, on every endpoint, and nothing is sent to Vertex.
*   **Partner models** on Vertex (Anthropic via `:rawPredict`, Llama and other Model-as-a-Service models) use other wire formats. They are not translated on `/ai/` and `/v1`.

#### Claude Code and the Anthropic SDKs

Point an Anthropic client at the vendor-native endpoint of an Anthropic LLM and authenticate with the App's API key. Everything the SDK sends to `/v1/messages`, streaming or not, passes through as it would to Anthropic.

```bash
# Claude Code
export ANTHROPIC_BASE_URL="https://your-gateway-host/llm/call/my-anthropic-config"
export ANTHROPIC_AUTH_TOKEN="YOUR_APP_API_KEY"   # sent as Authorization: Bearer
claude
```

```python
# Anthropic Python SDK (the TypeScript SDK works the same way)
import anthropic
client = anthropic.Anthropic(
    base_url="https://your-gateway-host/llm/call/my-anthropic-config",
    api_key="YOUR_APP_API_KEY",   # sent as x-api-key
)
```

Use an edge gateway's address (for example `http://edge-host:8081/llm/call/my-anthropic-config`) to go through a Microgateway instead.

#### Message Batches and other native API operations

Some SDK features are not a single `POST` with a `model`, so a plain pass-through cannot govern them. The gateway serves these as **native API operations**. For Anthropic that is the [Message Batches API](https://docs.anthropic.com/en/api/creating-message-batches): `client.messages.batches.create`, `retrieve`, `list`, `cancel`, `results` and `delete` all work against the native endpoint above, with the same governance as a synchronous call:

*   **Every request in a batch is checked.** Each `params.model` must be one of the LLM's allowed models (otherwise 403, naming the `custom_id`), and the LLM's filters run on every request. A body with a duplicated key (two `model`s, or `messages` and `Messages`) is refused with 400, as it is on a synchronous `/v1/messages` call, because the gateway and Anthropic could read different values from it. Keys that differ only in case inside tool schemas or tool call inputs (`id` and `ID`) are allowed. A request a filter refuses rejects the whole batch (400) before it reaches Anthropic. Response filters run on every line of the results; a blocked line comes back as an `errored` result with the same `custom_id`.
*   **Budgets apply.** A batch create passes the same budget check as a synchronous call. Its usage is recorded once, when the results are first downloaded or, if nobody downloads them, by a background reconciler on the gateway that created the batch. It is priced at the batch rate (half the model's list price) and counts toward the App's budget and analytics like any other usage, including usage on an edge gateway. If you have negotiated pricing, set the LLM's **price multipliers** (**Add price override** in the LLM form, or `price_multipliers` in the LLM API), a map from service tier to the share of the list price, for example `{"batch": 0.4}` to bill batch usage at 40% of list price. A tier you don't list keeps the vendor's rate. The setting reaches edge gateways with the LLM's configuration, and it applies to usage recorded after the change, not to existing records.
*   **Batches belong to an App.** Batch IDs returned by the gateway are signed for the App and LLM that created them, for example `msgbatch_01Hk….t1k3f2a9c1d.9b…`. Use them exactly as returned. Another App's key or another LLM gets `404 not_found_error`, on every gateway, whatever the ID looks like. An altered ID gets `404` too, with one exception: the gateway that created the batch also has it in its own record of the App's batches, and accepts the ID from that App even when its signature does not verify (see the next point on rotation). The gateway's listing shows only the calling App's batches.
*   **Results come through the gateway.** `results_url` points at the gateway, never at `api.anthropic.com`, and results are streamed line by line. With `PROXY_URL` (AI Studio) or `GATEWAY_PUBLIC_URL` (Microgateway) set, `results_url` is an absolute URL. Without them it is a path such as `/v1/messages/batches/{id}/results`, which the Python and TypeScript SDKs resolve against their base URL.

Limitations:

*   **The gateway that created a batch owns it.** It keeps the list of batches it created, and it accounts their usage. On edge gateways, `list` shows only the batches created through that edge, and a batch can only be deleted through the edge that created it (other gateways answer `409`). AI Studio replicas share one list.
*   **Deleting a batch needs its usage accounted first.** A batch that is still in progress cannot be deleted (`409`). An ended batch is accounted first, then deleted.
*   **Results downloads are refused (`501`) on an LLM with response plugins.** A streamed results file cannot be handed to a plugin that rewrites response bodies.
*   **A failover rung or router does not grant batch access.** Batches need the App to hold the LLM directly (otherwise `403`). Plugin upstream overrides do not apply to batch calls, because the batches live in the LLM's own Anthropic account.
*   **Headers and query parameters are filtered.** Only `anthropic-version`, `anthropic-beta`, `content-type`, `accept` and `x-request-id` are forwarded, and only the `beta` query parameter. A client's `anthropic-workspace-id` and `anthropic-user-profile-id` are dropped, here and on ordinary `/v1/messages` calls. To run an LLM's calls in a specific Anthropic workspace, set the LLM's **Anthropic workspace ID** (under **Access Details** in the LLM form, or `vendor_workspace_id` in the LLM API): the gateway then sends it as `anthropic-workspace-id` on every call it makes for that LLM (batches, messages, Chat sessions and the `/ai/` and `/v1` bridges alike), on AI Studio and on edge gateways. Without it, calls run in the API key's default workspace.
*   **A dropped database connection can lose a batch's usage.** If the connection drops just after the gateway marks a batch as accounted, but before it gets the confirmation, the batch stays accounted and its usage is never recorded. The App is undercharged, never charged twice. This is rare. An affected batch shows as accounted in the `native_resources` table but has no matching usage in analytics.
*   **Batch IDs are signed with a key AI Studio generates for each LLM**, not with the API key, so rotating the LLM's Anthropic API key leaves outstanding batch IDs valid. Rotating the signing key stops outstanding IDs from being accepted by other gateways; it is not a way to revoke an App's access to its own batches (see below). To rotate: `POST /api/v1/llms/{id}/resource-signing-key/rotate` with an optional `{"grace_period_hours": N}` body. IDs signed with the old key keep working for the grace period (default 720 hours; `0`, "No grace period" in the admin UI, ends it at once), and edge gateways get the new key with the next configuration push. **What rotation revokes:** once the grace period is over, an old ID is refused (`404`) by every gateway **except the one that created the resource**. That gateway (an edge, or AI Studio itself, whose replicas share one record) keeps a record of the resources each App created through it and goes on accepting the creating App's old IDs from it, so a batch that was running when you rotated can still be read and is still accounted. Rotation therefore stops an ID from being used through other gateways; it does not cut the creating App off from its own resources on the gateway that made them, and it never lets another App in. To revoke an App's access to its resources, deactivate its key or the App. `GET /api/v1/llms/{id}/resource-signing-key` shows the current and previous key IDs (the `t1k…` part of a batch ID), never the key. In the admin UI, the LLM's details page shows the same key IDs under **Native API resource IDs**, and users who can edit LLMs can rotate the key there with **Rotate signing key**. LLMs that existed before this version keep accepting the batch IDs they already handed out for 30 days after the upgrade, even if you change the API key in that time. Standalone Microgateways (no AI Studio) still sign with the API key.

| Setting | AI Studio | Microgateway | Default |
|---------|-----------|--------------|---------|
| Public base URL for `results_url` | `PROXY_URL` | `GATEWAY_PUBLIC_URL` | unset (relative URL) |
| Batch create body limit (bytes) | `NATIVE_API_MAX_BODY_BYTES` | `NATIVE_API_MAX_BODY_BYTES` | `67108864` (64 MiB; at most 256 MiB) |
| Batch creates admitted at once | `NATIVE_API_MAX_CONCURRENT_CREATES` | same | `4` |
| Max requests per batch when the LLM has filters | `NATIVE_API_MAX_FILTERED_ITEMS` | same | `10000` |
| Max remote guardrail provider calls per batch create or upload; guardrails in [log-only mode](./filters.md#log-only-mode) have the same number again | `NATIVE_API_MAX_GUARDRAIL_CALLS` | same | `10000` |
| Max in-progress batches per App and LLM | `NATIVE_API_MAX_IN_PROGRESS_PER_APP` | same | `0` (no cap) |
| Reconciler pass interval | `NATIVE_API_RECONCILE_INTERVAL` | same | `30s` |
| Batches per reconciler pass | `NATIVE_API_RECONCILE_BATCH` | same | `50` |
| Batches reconciled at once | `NATIVE_API_RECONCILE_WORKERS` | same | `4` |
| Poll interval of an unfinished batch | `NATIVE_API_POLL_INTERVAL` | same | `2m` |
| Longest wait after failed polls | `NATIVE_API_POLL_MAX_BACKOFF` | same | `30m` |

`client.messages.count_tokens` (used by Claude Code before most turns) is checked the same way as a synchronous call: the `model` must be allowed (403 otherwise) and the LLM's filters run on the request. It is logged, and costs nothing against the budget.

#### OpenAI Responses

For OpenAI LLMs the [Responses API](https://platform.openai.com/docs/api-reference/responses) works on the native endpoint (`client.responses.create`, `retrieve`, `cancel`, `delete` and `input_items.list`), and so does the Conversations API (`client.conversations.create`, `retrieve`, `update`, `delete` and `items`). Responses and conversations belong to the App that created them:

*   **Response IDs are signed for the App and LLM.** The `id` (and `previous_response_id`) the gateway returns looks like `resp_67cc….t1k3f2a9c1d.9b…`, in JSON responses and in every streamed event. Use it exactly as returned. Continuing from another App's response (`previous_response_id`), or retrieving, cancelling or deleting it, gets `404`, and the request never reaches OpenAI. The same check applies to `responses.input_tokens` and `responses.compact`.
*   **Conversation IDs are signed too.** Using another App's conversation (the `conversation` parameter, or any `/v1/conversations/...` call) gets `404`. Items stored in a conversation are screened by the LLM's filters when they are stored.
*   **Filters and guardrails see the prompt.** They read `instructions`, a string `input` or each input item (message text, tool call outputs, tool call arguments, and the text of built-in items such as MCP call results, code interpreter logs and reasoning summaries) and `prompt` variables, and a redaction is written back into the same field. The items Codex sends for its tools (`additional_tools`, `tool_search_call` and `tool_search_output`) are supported: the arguments of a tool search are screened as one JSON text, and the tools are read as [tool definitions](./guardrails.md#tool-definitions). If a filter rewrites a tool search's arguments into something that is not valid JSON, for example by replacing a number without quotes with a word, the request is refused. With filters attached, a request whose prompt fields the gateway cannot read, or that contains an input item type the gateway does not know, is refused (`400`). Files attached as `input_file` are not screened. Batch lines with `url` `/v1/responses` are screened the same way.
*   **Usage is recorded as for chat completions.** A synchronous or streamed response is priced from its `usage` (cached input tokens at the cache price). A background response (`background: true`) is accounted once, by the gateway that created it, when it ends: a background reconciler polls it, and deleting it accounts it first.

Limitations:

*   **Response IDs handed out before this version are not accepted** as `previous_response_id`: start a new chain.
*   **A background response can only be deleted through the gateway that created it**, once it has ended (otherwise `409`). Other responses can be deleted through any gateway.
*   **Resuming a background stream (`retrieve(..., stream=True)`) is not supported** (`400`): poll the response instead.
*   **Every Responses call must name `model`.** A call that relies on a stored prompt's model or names only a conversation gets `400` ("model field is required"), because the gateway checks the model against the LLM's allowed models. Moderations are the exception: `/v1/moderations` without a `model` is checked as `omni-moderation-latest`, the model OpenAI then uses, so it works with no allowed-models list or one that includes that model.
*   **Attached files are not screened.** `input_file` parts (including base64 PDFs) pass the filters unread, and a `file_id` in an `input_file` or `input_image` part is passed to OpenAI unchecked. Files other than batch input cannot be uploaded through the gateway.
*   **Item IDs inside responses and conversations (`msg_…`, `fc_…`) are passed through unchanged.** They are random and only returned to the App that owns them.
*   `OpenAI-Organization` and `OpenAI-Project` headers are dropped from every Responses request, so responses always live in the project of the LLM's API key.

For OpenAI LLMs the filters also read the text of `/v1/embeddings`, `/v1/completions` and `/v1/moderations` requests (`input`, `prompt`, `suffix`). Inputs given as token arrays cannot be screened, so they are refused (`400`) on an LLM with request filters.

#### OpenAI Batches and Files

For OpenAI LLMs the [Batch API](https://platform.openai.com/docs/guides/batch) works on the native endpoint: `client.files.create(file=..., purpose="batch")`, `client.batches.create`, `retrieve`, `list` and `cancel`, and `client.files.content`, `retrieve`, `list` and `delete`. It is governed like Anthropic batches:

*   **Every request in the uploaded file is checked** when the file is uploaded: its `body.model` must be allowed (otherwise 403, naming the `custom_id`), and the LLM's filters run on its body. A request a filter refuses rejects the upload. A line with a duplicate key, an unsupported `url` or a method other than `POST` is refused (400). Only `purpose="batch"` uploads are accepted, in the plain multipart form the OpenAI SDKs send; unusual multipart encodings are refused (400), and so is a file name containing a backslash or a double quote (rename the file).
*   **A batch runs only under the filters that checked its file.** Because the file's requests are checked at upload, a batch create on an LLM with filters is refused (`400`, asking you to upload the file again) when the LLM's request filters have changed since the upload, for example when a guardrail was attached or edited. The same applies to files uploaded before AI Studio 2.3.0 and, on edge gateways, to a batch created through a different edge from the one that received the upload. Upload the file again and create the batch from the new file ID.
*   **Files and batches belong to an App.** File and batch IDs are signed for the App and LLM, so a batch can only be created from the App's own uploaded file, and another App gets `404` for both. Listings show only the calling App's files and batches.
*   **Usage is recorded once, at the batch rate** (half the list price), by the gateway that created the batch, after it ends. An output file cannot be deleted until its batch's usage has been accounted (`409`).

Limitations: uploads are limited to `NATIVE_API_MAX_BODY_BYTES` (64 MiB by default, up to 256 MiB) and, when the LLM has filters, to `NATIVE_API_MAX_FILTERED_ITEMS` requests (10,000 by default). On edge gateways, files and batches are listed and deleted only through the edge that created them, and on an LLM with filters a batch must be created through the edge that received its file. The `purpose` and `order` parameters of `files.list` are ignored.

The operations are counted in the `aistudio_native_*` metrics (see [Observability](./observability.md#governance-metrics)).

### 3. OpenAI-compatible Endpoint (`/ai/{llmSlug}/v1/...`)

*   **Purpose:** accepts OpenAI-format requests and translates them to the target vendor's API, translating the response back. Unlike the Main Ingress it is pinned to one LLM by its URL, so the `model` field takes a plain vendor model name — or can be omitted, falling back to the default model configured on that LLM.
*   **Use it when** a client should only ever reach a single LLM, or when a tool cannot be made to send a namespaced `{llmSlug}/{model}` model string.
*   **Tradeoff:** vendor-specific features not expressible in the OpenAI schema are unavailable.
*   **Vendors:** **Hugging Face LLMs are not supported** here or on the unified `/v1` endpoint: a request returns **400** with code `unsupported_vendor`, and no request reaches the vendor. Call them through the vendor-native endpoint (`/llm/rest/{llmSlug}` or `/llm/stream/{llmSlug}`). In a failover waterfall, such a rung is skipped and the next one is tried. Gemini Platform (Vertex) LLMs are served here and on `/v1` from AI Studio 2.3, when their endpoint names the project and location: see [Gemini Platform (Vertex)](#gemini-platform-vertex).
*   **Legacy completions (`/ai/{llmSlug}/v1/completions`):** the `prompt` is sent as one user message of a chat completion, and the answer comes back as a `text_completion` (each choice's message text as its `text`). From 2.4 it goes through `/llm/call/{llmSlug}/` like a chat completion, so request and response filters, plugins, the budget, the failover waterfall and analytics apply to it, in AI Studio and on edge gateways. Before 2.4 it called the vendor directly: no filter ran, and the call was neither logged nor charged. `echo` and `logprobs` are not supported, and `stream` is refused with `400`.

    ```python
    # Example using OpenAI Python SDK, pinned to one LLM
    import openai

    client = openai.OpenAI(
        base_url="https://your-gateway-host/ai/my-openai-config/v1",
        api_key="YOUR_APP_API_KEY"
    )

    response = client.chat.completions.create(
        model="gpt-4-turbo",                        # bare model name, not namespaced
        messages=[{"role": "user", "content": "Hello!"}]
    )
    print(response.choices[0].message.content)
    ```

*   **Finish reasons:** `length` when the token limit or the model's context window cut the answer short, `content_filter` when the vendor stopped it for safety or refused, `tool_calls` for tool calls, otherwise `stop`. From 2.4 this also holds for Gemini, Vertex and Ollama. A reason that has no match in the OpenAI format is also a `stop`, except `RECITATION` from Gemini and Vertex, which is an error. An answer that was cut off on the way is an error, never a `stop`: see [Time limits](#time-limits).
*   **Request parameters:** on this endpoint and on the Main Ingress, the parameters of an OpenAI chat completion request reach the vendor as follows. "As sent" means the value goes into the vendor request unchanged; "not sent" means the vendor has no equivalent the gateway translates, so the parameter is left out on purpose.

    | Parameter | OpenAI | Anthropic | Google AI and Vertex | Bedrock (Converse) |
    |---|---|---|---|---|
    | `stop` (string or list) | as sent | `stop_sequences` | `stopSequences` | `inferenceConfig.stopSequences` |
    | `top_p` | as sent | `top_p` | `topP` | `inferenceConfig.topP` |
    | `service_tier` | as sent | not sent | not sent | not sent |
    | `user` | as sent | not sent | not sent | not sent |
    | `store` | as sent | not sent | not sent | not sent |
    | `parallel_tool_calls` | as sent | not sent | not sent | not sent |
    | `logprobs`, `top_logprobs` | as sent | not sent | not sent | not sent |
    | `prompt_cache_key` | as sent | not sent | not sent | not sent |
    | `safety_identifier` | as sent | not sent | not sent | not sent |

    For OpenAI the response carries the `service_tier` the call was served at (`flex`, `priority`, `default`), and the call is recorded with that tier, as on the vendor-native endpoint. A streamed response does not repeat it on each chunk. Whether OpenAI accepts a value for a given model (for example `flex`) is OpenAI's answer, returned as its error.

*   **`tool_choice`:** on this endpoint and on the Main Ingress, OpenAI's `tool_choice` is translated for vendors that do not speak it:

    | `tool_choice` | Anthropic | Google AI and Vertex | Bedrock (Converse) |
    |---|---|---|---|
    | `"auto"` | `{"type":"auto"}` | mode `AUTO` | `toolChoice.auto` |
    | `"required"` | `{"type":"any"}` | mode `ANY` | `toolChoice.any` |
    | `{"type":"function","function":{"name":"f"}}` | `{"type":"tool","name":"f"}` | mode `ANY`, `allowedFunctionNames: ["f"]` | `toolChoice.tool` |
    | `"none"` | `{"type":"none"}` | mode `NONE` | the tools are not sent (Converse has no such setting); see below |
    | not set | not sent | not sent | not sent |

    A value that cannot be translated is refused with **400**, never ignored: a word other than these, an object that is not a named function, a function that is not in `tools`, and `"required"` without tools. One case is **not enforced**: on Bedrock, `"none"` in a conversation that already contains tool calls or results. Bedrock needs the tool definitions for such a conversation and has no setting for "call no tool", so the tools are sent and the model may still call one, as before 2.3. A vendor can still refuse a choice a particular model does not support. OpenAI-compatible vendors receive `tool_choice` exactly as sent. With a forced function, Anthropic and Bedrock may add a parallel call to another tool after the forced one; OpenAI and Google answer with the forced call alone.

*   **Gemini tool calls:** for Google AI and Gemini Platform (Vertex) LLMs, a tool call's `id` carries Gemini's thought signature, which Gemini 3 models require back on the next turn. These IDs can be several kilobytes long. Send the assistant message's `tool_calls` back unchanged, and use the same `id` as the tool message's `tool_call_id`. If an ID was changed or shortened, the request still succeeds, but the model continues without the reasoning context of the earlier turn. When such a conversation continues on another vendor (a failover, a router, or a different model on the Main Ingress), the gateway shortens these IDs for that vendor, in the tool calls and the tool results alike. This applies to this endpoint, the Main Ingress and routers; the vendor-native endpoints pass Gemini's own `thoughtSignature` through as it is.

### 4. Anthropic Messages Endpoint (`/anthropic/{llmSlug}`)

*   **Purpose:** accepts native Anthropic Messages API requests and translates them to Bedrock Converse, so clients that speak the Anthropic API — Claude Code, for example — can drive a Bedrock-backed LLM through the gateway.
*   **Scope:** **Bedrock-backed LLMs only.** Other vendors already speak their own API through the vendor-native endpoint; pointing this endpoint at one returns **400**.
*   **Usage:** set the URL as `ANTHROPIC_BASE_URL` and pass the App key as `ANTHROPIC_AUTH_TOKEN` (or `ANTHROPIC_API_KEY`). The client appends `/v1/messages` itself.

    ```bash
    export ANTHROPIC_BASE_URL="https://your-gateway-host/anthropic/my-bedrock-config"
    export ANTHROPIC_AUTH_TOKEN="YOUR_APP_API_KEY"
    ```

*   **Which model is called:** by default every request on this endpoint goes to the LLM's configured default model, whatever model name the client sends. To let users switch models, set **selectable models** on the LLM (Bedrock only): the Bedrock model ids clients may pick, such as `global.anthropic.claude-sonnet-4-5-20250929-v1:0` and `us.anthropic.claude-haiku-4-5-20251001-v1:0`. Each must be permitted by the LLM's allowed models, or saving fails with 400. Set them in the admin UI or with `selectable_models` on `POST`/`PATCH /api/v1/llms` (`null` or `[]` removes them). Edge gateways receive them with the LLM's configuration, after the next push; an edge older than 2.4 ignores them and sends every request to the default model. With selectable models set:
    *   a request whose `model` is exactly one of them is sent to that Bedrock model (the full id, inference-profile prefix included);
    *   a request with no `model` goes to the default model;
    *   any other model, including Claude Code's built-in names such as `claude-sonnet-4-5`, is refused with **403** `permission_error`, and the message lists the selectable models.

    Point Claude Code at the listed ids, with discovery on so `/model` shows them:

    ```bash
    export CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY=1
    export ANTHROPIC_MODEL="global.anthropic.claude-sonnet-4-5-20250929-v1:0"
    # Claude Code also calls a small model for background tasks, and its
    # haiku/sonnet/opus aliases: map them to listed ids too, or those calls get 403.
    export ANTHROPIC_DEFAULT_HAIKU_MODEL="us.anthropic.claude-haiku-4-5-20251001-v1:0"
    export ANTHROPIC_DEFAULT_SONNET_MODEL="global.anthropic.claude-sonnet-4-5-20250929-v1:0"
    export ANTHROPIC_DEFAULT_OPUS_MODEL="global.anthropic.claude-sonnet-4-5-20250929-v1:0"
    ```

*   **Model discovery (Claude Code `/model` picker):** so that Claude Code's picker shows the models this endpoint serves, not Anthropic's built-in list, the endpoint also answers `GET /anthropic/{llmSlug}/v1/models`. Developers turn discovery on in Claude Code:

    ```bash
    export CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY=1
    ```

    Pass the App key as `ANTHROPIC_AUTH_TOKEN`. In an interactive session, Claude Code skips discovery for a key that is only in `ANTHROPIC_API_KEY` until you approve that key when it prompts (its debug log says `[gatewayDiscovery] skipped: no credential`).

    The picker then shows one entry per selectable model that the allowed models permit, or, when the LLM has no selectable models, one entry for the default model. Each is marked "From gateway" and labelled `<LLM name> — <model id>`, for example `Bedrock Claude — eu.anthropic.claude-3-5-sonnet-20241022-v2:0`. The id is the Bedrock model id, unchanged, and picking it sends that id as the request's model.

    ```json
    {"data":[{"type":"model","id":"eu.anthropic.claude-3-5-sonnet-20241022-v2:0","display_name":"Bedrock Claude — eu.anthropic.claude-3-5-sonnet-20241022-v2:0"}],"has_more":false}
    ```

    *   It uses the same authentication and App access check as `/v1/messages`. It calls no model, so it spends no budget, runs no filters and records no usage.
    *   The list is empty (`"data":[]`) when the allowed models refuse every selectable model, or, with none set, when the LLM has no default model or its allowed models refuse it. Claude Code then falls back to its built-in list.
    *   **Use Claude Code v2.1.223 or later.** Claude Code keeps an id only if it contains "claude" or "anthropic". Versions from v2.1.129 (when discovery arrived) up to v2.1.222 needed the id to *start* with one of those words, so they hide region-prefixed ids such as `us.anthropic...` or `eu.anthropic...`.
    *   **Application inference profiles are not shown.** If the default model is an application inference profile ARN (`arn:aws:bedrock:...:application-inference-profile/...`), the id contains neither word and Claude Code drops it. Requests still work; only the picker entry is missing. System inference profile ARNs contain "anthropic" and are shown.
    *   **Don't redirect this path.** Claude Code treats any redirect as a failed discovery, including an ingress redirect from `http://` to `https://`. Point `ANTHROPIC_BASE_URL` at the final URL.

*   **Content blocks:** the endpoint translates `text`, `image`, `document`, `tool_use` and `tool_result` blocks to Bedrock Converse. Images and documents (PDFs included) attached in Claude Code reach the model as files, not as text.
    *   **Images:** base64 sources in PNG, JPEG, GIF or WebP (`image/png`, `image/jpeg`, `image/gif`, `image/webp`).
    *   **Documents:** base64 sources in a type Bedrock reads (PDF, CSV, DOC, DOCX, XLS, XLSX, HTML, plain text, Markdown), or a `text` source, sent as plain text. Bedrock needs a name for each document: the gateway uses the block's `title` with only letters, digits, single spaces, hyphens, parentheses and square brackets kept, or `document-1`, `document-2` and so on when there is no usable title. A repeated name gets a ` (2)`, ` (3)` suffix.
    *   **Tool results** keep their text, image and document parts, so a tool that returns a screenshot passes the image on.
    *   **Refused with 400 `invalid_request_error`:** a `url` source (the gateway never fetches URLs; send the file as base64), a `file` or `content` source, any other media type, data that is not valid base64, and `tool_result` content that is neither a string nor an array of blocks.
    *   **Other block types** (`thinking`, `redacted_thinking`, server tool blocks) have no Bedrock mapping here yet. They are dropped, and the gateway logs a warning naming the block type.
    *   A user message that carries a document must also carry a text block (Bedrock's rule; Anthropic does not require it). The gateway passes the message on as sent, and Bedrock answers 400 "A text block must be included when using documents". A document inside a tool result needs no text.
    *   Bedrock's own limits apply, for example on image dimensions and on how many images and documents one request may carry; a request over them gets Bedrock's error. A `cache_control` marker on an image or document works as on any other block.

*   **Prompt caching:** each `cache_control` marker becomes a Bedrock cache point after the same block (system, message or tool). The cache lifetime comes from the marker's `ttl`, which the client chooses per request (Claude Code sends `"1h"` when `promptCacheTtl` is `"1h"`). There is no admin setting.
    *   `"ttl": "1h"` is sent to Bedrock as a one-hour cache point.
    *   No `ttl`, `"5m"`, or any other value gives Bedrock's default 5-minute cache. An unknown value is logged at debug level.
    *   Claude 3 models (for example Claude 3.7 Sonnet and Claude 3.5 Sonnet v2) only have 5-minute caching, and Bedrock rejects a `ttl` on non-Anthropic models such as Amazon Nova. For both, the `ttl` is dropped and the cache points stay.
    *   The model is recognised from the configured model id. An application inference profile ARN names no model, so a `"1h"` ttl is passed through; Bedrock can reject the request if the profile points at a non-Anthropic model (such as Amazon Nova), Claude 3.7 Sonnet or Claude 3.5 Sonnet v2.
    *   As with Anthropic, one-hour markers must come before five-minute ones in the request. The gateway keeps the order the client sent.
    *   Bedrock reports how many cache writes had each lifetime. Cost reporting bills one-hour writes at the model's one-hour cache write price, and at its cache write price when that is not set; see [Model Prices](./model-prices.md).

### How the translating endpoints reach the vendor

The OpenAI-compatible endpoints (`/ai/{llmSlug}`, the Main Ingress `/v1`, routers) and the Anthropic Messages endpoint translate the request and send it through the gateway's own vendor-native endpoint, `/llm/call/{llmSlug}/`, before it goes to the vendor. Plugins, model checks, budgets, request and response filters, signing with the LLM's credentials and analytics all run there, once per attempt, on the vendor's own request and response.

**Bedrock, from AI Studio 2.3.** Bedrock LLMs take the same route; before 2.3 the Bedrock bridges called AWS directly. What changes for Bedrock traffic on `/ai/`, `/v1`, routers and `/anthropic/`:

*   **Plugins run.** Pre-auth, post-auth and response plugins attached to a Bedrock LLM run on these endpoints and see the Converse request and response (see [Microgateway Plugins](./plugins-microgateway.md#where-request-plugins-run)). Before, only auth plugins ran there.
*   **Filters read Converse.** Request and response filters, guardrails and filter scripts run on the internal hop against the Converse request and response, so scripts see `input.format == "bedrock"` instead of the OpenAI or Anthropic body the client sent. Check custom filter scripts on Bedrock LLMs that parse `raw_input` in the client's shape; `input.messages` and the redaction helpers handle Converse.
*   **Retries.** The AWS SDK no longer retries a call on its own. Retries are the failover waterfall's: a 5xx or 429 moves to the next rung, a 4xx does not.
*   **Errors keep their status.** A refusal on the internal hop reaches the client in the endpoint's own error format with its real status: a guardrail block is a `400`, a plugin block keeps its status and message, a budget refusal is a `403`. On `/anthropic/`, a stream refused before it opens now gets that status instead of a `200` with an error event.
*   **Headers.** `X-Cache*`, `X-Tyk-Compression*`, `X-LB-*` and `X-RateLimit-*` response headers that plugins set reach the client, buffered and streaming. Since 2.4 the `X-RateLimit-*` headers come from the Microgateway's [built-in rate limiting](rate-limiting.md), on every endpoint. With llm-load-balancer 1.2.1, llm-cache 1.3.1 and advanced-llm-cache 1.3.1, `X-LB-Upstream`, `X-LB-Pool` and `X-Cache-Status` are on every response, buffered and streamed, on `/llm/`, `/ai/` and `/v1` for every vendor. `X-LB-Latency-Ms`, and on a cache miss `X-Cache-Key` (and advanced-llm-cache's `X-Cache-Backend`), are set only on responses buffered end to end: buffered `/llm/` calls and buffered Bedrock calls on `/ai/` and `/v1`. advanced-llm-cache's token-threshold `BYPASS` applies only to those responses, so a stream or bridged call reads `MISS`. A client's `X-Tyk-Compression` header reaches the plugins and never AWS.
*   **Request logs.** A buffered Bedrock call's request log names the LLM in its model column, as for every vendor on the vendor-native endpoint; the chat record keeps the model ID. Cache read and write tokens are priced. A failed native Bedrock stream leaves a request log row.

AI Studio's embedded gateway shares this code, so Studio's own `/ai/` traffic to Bedrock takes the internal hop too. Studio Chat does not support Bedrock LLMs: a chat session on one fails to start. Plugins do not run on the embedded gateway, but its budget check, filters and analytics for Bedrock run on the internal hop, on the Converse body.

**Gemini Platform (Vertex).** Vertex speaks the Gemini API's wire format, so `/ai/`, `/v1` and routers reach a Vertex LLM with the same translation as a Google AI LLM. On the internal hop the Gemini API path is mapped to the Vertex path (`/v1/projects/{project}/locations/{location}/publishers/google/models/{model}:{method}`) with the project and location from the LLM's endpoint. Model checks, filters, plugins, budgets and analytics then run on the native Vertex request, and the gateway sets the Vertex access token. Token usage on the OpenAI-shaped response follows OpenAI's convention for reasoning models, for Google AI and Vertex LLMs alike: `prompt_tokens` is Gemini's `promptTokenCount`, `completion_tokens` is the output (`candidatesTokenCount`) plus the thinking tokens (`thoughtsTokenCount`), `completion_tokens_details.reasoning_tokens` is the thinking tokens, and `total_tokens` is their sum, which matches Gemini's `totalTokenCount` for a call without Google-run tools (Gemini's total also counts their `toolUsePromptTokenCount`). A model that did not think gets no `completion_tokens_details`. The same usage is on the last chunk of a stream. Analytics, budgets and rate limits count the thinking tokens with the output, as before.

### 5. Legacy Endpoints (`/llm/rest/...`, `/llm/stream/...`)

*   `/llm/rest/{llmSlug}/...` handles non-streaming (synchronous) requests only; `/llm/stream/{llmSlug}/...` handles Server-Sent Events streaming only.
*   **Note:** these predate the vendor-native endpoint, which auto-detects streaming and covers both. They remain supported for existing integrations, and their response-handling code is still used internally, but new integrations should use `/llm/call/{llmSlug}/...`.

### Configuring the Main Ingress

The Main Ingress sits at the root of the gateway, which is awkward when the gateway is embedded in a host that already owns `/v1`. Its base path is therefore configurable, and it can be switched off entirely — the per-LLM endpoints (`/ai/`, `/llm/`, `/anthropic/`) are unaffected either way.

The hub (AI Studio) and the edge (Microgateway) read **different environment variables** for the same setting, so set both, to the same value, in a hub-and-spoke deployment:

| Setting | AI Studio (hub) | Microgateway (edge) | Default |
|---------|-----------------|---------------------|---------|
| Base path | `UNIFIED_ROUTER_PATH` | `GATEWAY_UNIFIED_ROUTER_PATH` | `/v1` |
| Disable entirely | `UNIFIED_ROUTER_DISABLED` | `GATEWAY_UNIFIED_ROUTER_DISABLED` | `false` |

Setting the base path to `/ai-gateway/v1`, for example, moves all four routes to `/ai-gateway/v1/chat/completions`, `/ai-gateway/v1/completions`, `/ai-gateway/v1/decisions` and `/ai-gateway/v1/models`. The value is normalized on load: a leading slash is added, a trailing slash and any empty or dot segments are cleaned, and a value of `/` is refused in favour of the default so the ingress can never swallow the whole gateway.

The Developer Portal reads the **hub's** value when it advertises the Main Ingress on an App's detail page — that is why the two must agree — and hides the Main Ingress entirely when the hub has it disabled.

### LLM Slug

The `{llmSlug}` in the endpoint path is automatically generated from the LLM configuration name when you create it. For example, an LLM named "My OpenAI Config" would have a slug like `my-openai-config`.

## Request IDs

Every request through the gateway (AI Studio's and every Microgateway's) gets an id of its own, returned in the **`X-Tyk-AI-Request-ID`** response header, for example `X-Tyk-AI-Request-ID: tyai_0192d8a4f6b37c1e9a5b2d4c6e8f0a1b`.

- **One id per request.** The `/ai/` and `/anthropic/` bridges route through the gateway's own `/llm/call/` hop, and a failover waterfall makes one attempt per rung; all of them carry the id the client was answered with.
- **No collisions.** The id is `tyai_` followed by a UUIDv7 (time-ordered, 74 random bits), so ids from different edges and Studio replicas never collide, and the prefix tells them apart from other systems' ids in shared logs.
- **Your `X-Request-ID` is left alone.** The gateway never sets or overwrites `X-Request-ID`, which belongs to the caller and to proxies in front of the gateway. When a request carries one, it is recorded beside the gateway's id as the *client request id* (up to 128 characters of letters, digits and `- _ . : /`).
- **A client cannot choose the gateway's id.** An `X-Tyk-AI-Request-ID` sent by a client is ignored.

Where the id appears:

| Where | Field |
|---|---|
| Request logs (App and LLM pages, `GET /api/v1/analytics/proxy-logs-for-app`) | `request_id`, `client_request_id`; the log search matches either exactly |
| [Agent traces](./agent-tracing.md#request-id-and-proxy-log) (Enterprise) | **Request log** in the details of a model call; `tyk.request.id` in the API and the OpenTelemetry export |
| Guardrail and filter compliance events | `request_id`, `client_request_id` in the metadata; **Open the request log** in the event's details |
| HTTP guardrail classifiers | `meta.request_id` in the classify request |
| Plugins and hooks | the `request_id` value of the request context, `PluginContext.RequestID` |
| Analytics plugins on edges | `gateway_request_id`, `client_request_id` on `AnalyticsData` (`request_id` there is the analytics row's own key) |

**Trace IDs of a request log** (Enterprise, with [agent tracing](./agent-tracing.md) on). The API returns two more fields for each traced call. They match what the OpenTelemetry export sends:

- `trace_span_id` is the call's step in the agent trace. It is there from the start.
- `trace_id` is the trace, which is one turn of the agent. If the client sent the trace itself, it is there from the start. Otherwise it is added once the call is in its trace, usually within a minute or two. Until then it is missing. It changes if the call moves to another turn.

If the call has no stored trace, for example because it was left out by sampling, `trace_id` is not added. Anyone with `proxy-logs` read sees the two IDs, but opening the trace needs `traces` read. [Someone with both](./agent-traces-and-coding-sessions.md#privacy) can find out who is behind a pseudonym in the trace.

A request log row shows **Not stored** where it has no body. AI Studio stores bodies unless the LLM's **Disable Request/Response Body Logging** option (`dont_log_bodies`) is on. A request served by an edge gateway has bodies only when that edge stores them (`ANALYTICS_STORE_REQUESTS`, `ANALYTICS_STORE_RESPONSES`) and its analytics pulse forwards them (`include_request_response_data`). Both are off by default, so edge rows normally show **Not stored**.

Requests that produce no usage (a policy block, a vendor or gateway error) are request log rows too, from edges as well as from AI Studio's gateway: an edge sends them to AI Studio on the analytics pulse marked `no_usage`, and AI Studio records them without a chat record or spend.

## Configuration & Security

The behavior of the Proxy for a specific route is determined by the corresponding [LLM Configuration](./llm-management.md), which includes details about the backend vendor, model access, budget limits, and associated filters.

By centralizing LLM access through the Proxy, Tyk AI Studio provides a robust layer for security, control, and observability over AI interactions.

### Time limits

From 2.4 streams have limits of their own. You can change the limits on the Microgateway. AI Studio's embedded gateway has fixed ones, which are the same except for the write limit.

| Limit | Microgateway setting | Microgateway default |
|---|---|---|
| A call that is not streamed | `GATEWAY_TIMEOUT` | 5 minutes |
| A stream whose vendor sends nothing, per failover attempt | `GATEWAY_STREAM_IDLE_TIMEOUT` | 5 minutes |
| A whole stream, all failover attempts together | `GATEWAY_STREAM_MAX_DURATION` | 30 minutes |
| Sending to a slow client | `WRITE_TIMEOUT` | 5 minutes (embedded gateway: 10 minutes) |

The Microgateway does not start if a stream limit is 0 or negative, or if the idle limit is above the limit of the whole stream. To set the latter below 5 minutes, lower both. `WRITE_TIMEOUT=0` means 10 minutes on the LLM routes, not unlimited.

A client that reads slowly does not count as a silent vendor. The write limit covers only the time spent sending: a stream has it for each piece, a whole answer has it in all.

**What the client sees** when a limit passes, or when the vendor breaks off:

| Route | Nothing sent yet | Output already sent |
|---|---|---|
| `/ai/`, `/v1` | `504` for a limit, `502` for the vendor, or the next failover target | An error event and `[DONE]`, without a finish reason |
| `/anthropic/` | `504` or `502` | An `error` event, without `message_stop` |
| `/llm/call/`, `/llm/stream/` | `504` or `502`, or a broken connection if the vendor had sent its headers | The connection breaks |

A vendor that closes a stream early but cleanly counts as breaking off. On `/llm/call/` and `/llm/stream/` the client gets the vendor's bytes unchanged in that case. The request log shows 504 for a limit and 502 for the vendor, whatever status the client had already received.

The stream limits do not apply on `/llm/rest/`, which is for calls that are not streamed: a Bedrock `converse-stream` sent there ends at `GATEWAY_TIMEOUT`. Every call on `/llm/stream/` counts as a stream, even one with `stream: false`.

A load balancer or proxy in front of the gateway may have a shorter limit of its own.

### Large answers

From 2.4 the gateway limits how much of one answer it keeps in memory: 50 MiB, counted after decompression. On the Microgateway you can change this with `GATEWAY_MAX_RESPONSE_SIZE`, in bytes. AI Studio's embedded gateway has the same limit, and it is fixed.

A client can still receive more than that. What happens above the limit depends on the answer:

| Answer over the limit | What the client gets |
|---|---|
| Not streamed, on `/llm/`, or from Bedrock on any route, and no response plugin or response filter applies to the LLM | The whole answer |
| Not streamed, on `/llm/`, or from Bedrock on any route, and a response plugin or response filter applies to the LLM | `400` with the code `response_too_large` and the name of the setting |
| Not streamed, on `/ai/` or `/v1`, from a vendor other than Bedrock | The same `400` if the text, or a single event from the vendor, is over the limit. The text includes tool call arguments |
| Streamed | The whole answer, except in the cases below |

A stream on `/llm/rest/` is treated like an answer that is not streamed, unless the LLM has response filters: then it is handled as on `/llm/stream/`.

On the other routes the gateway ends a stream only when what it must hold is over the limit: the text, or a single large event. It holds these for LLMs with response filters, for Bedrock, and on `/ai/`, `/v1` and `/anthropic/`. A client on `/llm/` then sees the connection break. `/ai/`, `/v1` and `/anthropic/` send an error.

An answer that is refused or ended this way is logged with status 400 and is charged (see [Large answers and early disconnects](./budgeting.md#large-answers-and-early-disconnects)). It does not fail over, because the next vendor would charge for the same answer again.

**When to change the limit:**

*   **Raise it** if clients get `response_too_large`. Large embedding batches and file downloads are the most likely cause. If a response plugin has to read answers over 64 MiB, raise [`PLUGIN_GRPC_MAX_MSG_BYTES`](./plugins-deployment.md#plugin-message-size) too.
*   **Lower it** if the gateway handles many large answers at the same time and memory is short. Reading, decoding and checking an answer takes memory too, so one call can use several times the limit. In our tests with the default, a single large answer added 130 to 810 MiB to a Microgateway's memory.

A JSON answer that is not streamed goes to the client once it has arrived whole. A larger one starts going out when it reaches the limit, unless it is refused (see the table).

### Upstream credentials and errors

*   **Google AI key.** From 2.4 the gateway sends a Google AI LLM's key in the `x-goog-api-key` header only, never in the URL. A `key=` query parameter in the client's request (an App key, which the Google AI routes accept there) is removed before the request goes to Google.
*   **Error responses.** When the gateway cannot complete a request (the vendor cannot be reached, times out or drops the connection, or a tool call fails), the JSON error body has `status` and `message`, and no `error` field. The underlying error stays in the gateway's log, so upstream URLs, internal addresses and driver detail do not reach the client. A refusal by the outbound network policy and an LLM credential that cannot be used still name their reason in `message`, and a spent budget still gives its reason in `error`. Before 2.4 every such body also carried an `error` field with the underlying error text.
*   **Logs and analytics.** When the gateway logs or records a failed vendor call, it strips the query string from the upstream URL in the error text.
*   **Redirects.** Streaming requests no longer follow a vendor's redirect. The redirect response goes back to the client as it came, as on non-streaming requests. This applies to Bedrock streams too.
*   **Streams the vendor breaks off.** When the vendor's connection breaks in the middle of a streamed answer, the client's connection breaks too, as it would without the gateway. The client then sees an error and not an answer that just stops. What arrived before the break is passed on, except for an event that response filters have not read. On `/ai/`, a break before the first event is an HTTP error or goes to the fallback, and a later one is an error event. With a Bedrock LLM on `/ai/`, `/v1` and `/anthropic/`, it is always an error event in the stream.

### Request limits and client headers

*   **Request body size.** From 2.4 the gateway reads at most `PROXY_MAX_REQUEST_BODY_BYTES` of a request body (default 64 MiB) on every route: `/llm/`, `/ai/`, `/anthropic/`, `/v1`, tools and MCP. A larger body is refused with `413` in the route's error format (OpenAI-style on `/ai/` and `/v1`, Anthropic-style on `/anthropic/`). A body whose declared length is over the limit is refused before it is read, and a body without a declared length is refused once reading passes the limit. The vendor is never called. Two routes also cap the body at 10 MiB, even when `PROXY_MAX_REQUEST_BODY_BYTES` is higher: `POST` to the unified router's `/v1/chat/completions`, `/v1/completions` and `/v1/decisions`, and `POST /ai/{route}/v1/decisions`. Both refuse a larger body with an OpenAI-style `413`. Native API operations keep their own limits, such as `NATIVE_API_MAX_BODY_BYTES` for a batch create, which can be up to 256 MiB, and data source routes keep theirs, 1 MiB (a larger body answers `400`). A large inline image under the limit is served as before, streamed or not.
*   **Slow clients.** AI Studio's gateway port and the Microgateway allow a client 30 seconds to send its request headers (`ReadHeaderTimeout`), or the server's read timeout if that is shorter. A client that takes longer is disconnected.
*   **Client headers that never reach the vendor.** On `/llm/rest/` and `/llm/stream/` (and the routes that use them: `/llm/call/`, `/ai/`, `/v1`), the gateway removes these client headers before it calls the vendor:

    | Kind | Headers |
    |---|---|
    | Vendor credentials | `Authorization`, `X-Api-Key`, `Api-Key`, `X-Goog-Api-Key`, `X-Amz-Security-Token` |
    | Vendor account selectors | `OpenAI-Organization`, `OpenAI-Project`, `X-Goog-User-Project` |
    | The caller's cookies and network details | `Cookie`, `Forwarded`, `X-Forwarded-*`, `X-Real-IP`, `Proxy-*` |

    The vendor's own credential is then set from the LLM's stored key, so the call is billed and scoped to the LLM's account, not one the caller names. The gateway does not add `X-Forwarded-For` either, so the vendor does not see the caller's address. Vendor feature headers pass: `anthropic-beta`, `anthropic-version`, `openai-beta` and `x-stainless-*`. Add your own with `PROXY_STRIP_CLIENT_HEADERS`, a comma-separated list of header names in which a trailing `*` names a prefix (`X-Internal-*`). Native API operations forward only the headers each operation declares.
*   **Allowed model patterns.** An LLM's allowed models are regular expressions matched anywhere in the requested model name, so `gpt-4.*` also lets `legacy-gpt-4o` through. Anchor a pattern at both ends to match the whole name: `^gpt-4.*$`. From 2.4, saving an LLM with a pattern that is not anchored at both ends succeeds and returns a warning in the response's `meta.warnings` (`POST` and `PATCH /api/v1/llms`), and the LLM form shows the same warning. Existing patterns are not changed.

### Outbound network policy

Since 2.3, AI Studio and the Microgateway refuse outbound connections to internal network addresses by default: loopback (`localhost`, `127.0.0.0/8`, `::1`), private ranges (`10/8`, `172.16/12`, `192.168/16`, `fc00::/7`), shared address space (`100.64/10`), link-local and cloud metadata addresses (`169.254/16`, `fe80::/10`), multicast, reserved and benchmarking ranges, and IPv6 prefixes that embed an IPv4 address (NAT64, 6to4). The check runs on the address actually dialled, after DNS resolution, so a hostname that resolves to an internal address, or is re-pointed at one later, is refused too, and so is a redirect to one.

| Setting | Effect |
|---|---|
| `LLM_UPSTREAM_BLOCK_INTERNAL` | Unset or `true`: internal addresses are refused. `false`: allowed. Any other value stops AI Studio or the Microgateway at startup. |
| `LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS` | Comma-separated hosts that may be internal while blocking stays on for everything else. `.suffix` matches a domain and its subdomains (`.svc.cluster.local`). Use it for a local Ollama (`ollama`, `localhost`), an in-cluster model server or classifier. |
| `LLM_UPSTREAM_ALLOWED_HOSTS` | Optional global allowlist: when set, every other host is refused. |
| `ALLOW_INTERNAL_NETWORK_ACCESS` | `true` lifts every internal-address check in the process, plugin hosts included. For development only. |

AI Studio and the Microgateway log a warning at startup whenever internal addresses are allowed. Each process applies its own setting: an edge refuses an internal upstream that the hub configured when blocking is on at the edge, whatever the hub's setting.

#### Allow internal host, per asset

Each LLM, embedder, tool, datasource, guardrail, plugin and MCP server has an **Allow internal host** switch (`allow_internal_host` in the API), off by default. On, that asset's own host may be an internal address, while blocking stays on for everything else, including another asset on the same host. Use it for a local Ollama, an in-cluster model server, classifier or vector database, or an internal plugin registry, instead of opening the whole process with the environment settings.

- **Admin-only.** Only an administrator can set or change it; anyone else gets `403` for a request that changes it, and an update that leaves the field out keeps the stored value. Community submissions never carry it: an approved submission starts with it off.
- **It does not follow the asset to new hosts.** From 2.4.0, with the switch on, only an administrator can change the hosts it covers (an LLM's endpoint or vendor, a tool's API server, a data source's connection string hosts, an embedder's endpoint, a guardrail's connection URLs, a plugin's command or OCI registry); anyone else gets `403` for such a write, whatever it says about the switch. An administrator's write that changes them keeps the switch only when it sets `allow_internal_host: true` again; otherwise the switch is turned off. Writers that cannot set the switch turn it off when they change the hosts: the plugin management API, object hooks, approved update submissions, version rollbacks, and (Enterprise) a Tyk Dashboard change to an MCP server's upstream. A change that keeps the hosts (another path, a new model, a renamed asset) keeps the switch, and an asset with the switch off can be retargeted as before. A `$SECRET/` or `$ENV/` reference counts as a change of host whenever the reference itself changes.
- **Its own hosts only.** An LLM's switch covers its endpoint, on every route to it (gateway routes, routers, Studio chat, semantic routing) and its linked embedders. A standalone embedder's covers its endpoint; a tool's its API host; a data source's its vector store; a guardrail's the URLs in its connection; a plugin's its OCI registry (fetches, signatures and token servers) or `grpc://` host. An MCP server's (Enterprise), set in the registration wizard and stored on the server, covers AI Studio's tool discovery call to its upstream.
- **It lifts only the internal-address check.** `LLM_UPSTREAM_ALLOWED_HOSTS`, when set, still applies. The environment settings stay global overrides: `LLM_UPSTREAM_BLOCK_INTERNAL=false` and `ALLOW_INTERNAL_NETWORK_ACCESS=true` allow everything, `LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS` adds hosts.
- **Turning it off always saves.** A plugin edit that keeps its internal command saves with the switch off; the plugin is then refused when it loads or connects, in AI Studio and on edges once the change is pushed. A new internal command with the switch off is refused at the edit.
- **Turning it off takes effect without a restart.** AI Studio's gateway reloads on an LLM, embedder, data source, guardrail or plugin change, tools are read per request, a plugin AI Studio has loaded is reloaded (and refused if its host is internal), and an open chat rebuilds its LLM client on its next model call after the LLM changes (a chat whose LLM was deleted or deactivated gets an error).
- **Edges honour it** for the assets the hub pushes. Edges released before it ignore the switch and keep blocking.

**What the policy covers:**

- LLM upstreams on every gateway route (`/llm/`, `/ai/`, `/anthropic/`, `/v1`, native and Bedrock routes), in AI Studio's embedded gateway and the Microgateway;
- Studio chat's own LLM calls and semantic routing (OpenAI, Anthropic and Ollama clients, whose endpoint is configurable), and embedders;
- guardrail providers (Enterprise);
- `tyk.makeHTTPRequest` in filter scripts (Enterprise). A script has no host of its own, so only the environment settings exempt one;
- tool (OpenAPI) calls, from chat, the gateway's tool REST and MCP endpoints, and edges;
- data source and vector store connections (Chroma, Pinecone, pgvector, Qdrant, Redis, Weaviate);
- AI Studio's tool discovery call to a remote MCP server in the registration wizard (Enterprise).

OCI plugin registries, their signatures and token servers, marketplace index URLs, and `grpc://` plugin hosts follow the plugin host rule, which refuses internal addresses whatever `LLM_UPSTREAM_BLOCK_INTERNAL` says (see [Plugin Security](./plugins-security.md)); a plugin's Allow internal host switch exempts its own. Webhooks and Tyk Gateway connections (Enterprise) have their own always-on URL policies.

A refused upstream answers `502`, and the error message says why, naming the setting (for example `upstream endpoint not permitted: upstream host "10.0.0.5" is an internal address — blocked by LLM_UPSTREAM_BLOCK_INTERNAL`). This is the same on every route: `/llm/`, the `/ai/` and unified `/v1` bridges, and native routes.

**What it does not cover:** SSO and identity providers, SMTP and the hub-to-edge gRPC connection, which are operator configuration. Restrict those with network policy (a Kubernetes `NetworkPolicy`, firewall rules or an egress proxy). Marketplace index fetches are covered, by the plugin host rule above.

**Behind an HTTP(S) proxy** (`HTTPS_PROXY`, `HTTP_PROXY`, `NO_PROXY`), the proxy may be on an internal address, and the policy is applied to each request's target by name before the request is handed to the proxy. See [Outbound proxy](./deployment-outbound-proxy.md) for what is proxied, what to put in `NO_PROXY`, and proxy-only DNS.

For the metrics and traces the Proxy emits — request latency, time to first token, token usage, cost and policy blocks — see [Observability](./observability.md).
