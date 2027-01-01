---
title: "Reference Architecture"
weight: 1
---

# Reference Architecture

This page describes the recommended production deployment of Tyk AI Studio: one **control plane** (AI Studio, one or more replicas) managing a fleet of **data-plane** gateways (the Microgateway, running in edge mode). To run the control plane in two sites at once, see [Active-Active (Two Sites)](./deployment-active-active.md). It shows how the pieces connect, what happens when one of them fails, and how to size the data plane using the measured performance of Tyk AI Studio 2.2.

Two deployment shapes are left out on purpose:

- **Standalone Microgateway** (no control plane), and
- **Studio's embedded gateway** used as the API gateway for applications.

Both work, but neither gives you central configuration with independently scaled traffic handling. If you are planning a production build-out, start from the model on this page.

> Edge management and multiple namespaces are **Enterprise Edition** features. See [Edge Gateways](./edge-gateways.md) for the management UI and API.

## The short version

- **Studio is the brain, not the pipe.** Application traffic to LLMs goes through the Microgateways. Studio holds configuration, identity, the portal, chat and analytics, and it is only on a request's path when an edge meets an access token it has not validated in the last five minutes. Tokens in use are revalidated in the background before their cache entry expires.
- **Edges connect out; Studio never connects in.** Each edge opens one long-lived gRPC connection to Studio on port 50051. Edges can therefore sit in private networks, other clouds or on-premises with outbound-only access.
- **Scale the data plane horizontally.** One 4-vCPU edge sustained **~690 streaming requests per second** (about 3,000 concurrent streams) or **~8,500 short non-streaming requests per second**, adding **about 0.55 ms at p50**. Both limits are CPU. Add nodes behind a load balancer for more.
- **Make Studio's database highly available, and run as many Studio replicas as you need.** From 2.3 several Studio replicas can serve one PostgreSQL database, in one site or in two (see [Several replicas](#several-replicas-from-2-3) and [Active-Active](./deployment-active-active.md)); one instance, with an optional cold standby, remains a valid choice. Availability comes from a replicated PostgreSQL with automatic failover, which Studio follows without a restart. Running edges keep serving while Studio is down; edges set to start from their last-known-good configuration can start too.

## The picture

```
      Applications / agents / SDKs                  Admins, developers, chat users
                  │  HTTPS                                        │  HTTPS
                  ▼                                               ▼
       ┌─────────────────────┐                        ┌─────────────────────────┐
       │  Load balancer (L7) │                        │  Ingress (sticky, TLS)  │
       └──────────┬──────────┘                        └────────────┬────────────┘
                  │ :8080                                          │ :8080
    ┌─────────────┼──────────────┐                                 ▼
    ▼             ▼              ▼                   ┌──────────────────────────────┐
┌────────┐   ┌────────┐     ┌────────┐               │  AI Studio (control plane)   │
│ Edge 1 │   │ Edge 2 │ ... │ Edge N │               │  Admin UI · Portal · Chat    │
│ SQLite │   │ SQLite │     │ SQLite │               │  REST API · gRPC :50051      │
└───┬──┬─┘   └───┬──┬─┘     └───┬──┬─┘               └───────┬──────────────┬───────┘
    │  │         │  │           │  │                         │              │
    │  └─────────┼──┼───────────┼──┼── gRPC/TLS :50051 ─────►│              ▼
    │            │  └───────────┼──┼── (edge dials out) ────►│      ┌───────────────┐
    │            │              │  └────────────────────────►│      │  PostgreSQL   │
    │            │              │                                   │  (HA, managed)│
    ▼            ▼              ▼                                   └───────────────┘
┌─────────────────────────────────────────────┐
│ LLM providers: OpenAI, Anthropic, Bedrock,  │     Optional, from every node:
│ Vertex, Azure, self-hosted (vLLM, ...)      │     Prometheus scrape of /metrics,
│ Tool and datasource upstreams               │     OTLP traces to a collector,
└─────────────────────────────────────────────┘     OCI registry for edge plugins
```

Each edge pool serves one **namespace**. A single-region deployment has one pool in the default namespace. A multi-region deployment has one pool per region, each with its own namespace (see [Topologies](#topologies)).

## Components

| Component | Role | Runs as | State |
|---|---|---|---|
| **AI Studio** | Control plane: configuration of LLMs, Apps, filters, plugins, budgets and routers; users, SSO and RBAC; AI Portal and Chat; analytics dashboards; the gRPC control server that edges connect to (`GATEWAY_MODE=control`) | One or more replicas on one PostgreSQL (from 2.3; one instance in 2.2), `tykio/tyk-ai-studio-ent` | PostgreSQL, plus a small data directory (branding assets, exports, plugin cache) |
| **PostgreSQL** | System of record for configuration, credentials and all analytics shipped from edges | Managed service or HA cluster, PostgreSQL 14+ | Everything that matters |
| **Microgateway (edge)** | Data plane: authenticates requests, applies access control, filters, guardrails, plugins and budgets, proxies to the LLM, records analytics (`GATEWAY_MODE=edge`) | N stateless-by-design nodes per namespace, `tykio/tyk-microgateway-ent` | A local SQLite file per node: a cache of the configuration snapshot, budget counters, and a local copy of recent analytics (`ANALYTICS_RETENTION_DAYS`). Configuration is rebuilt from Studio on every start. |
| **Load balancer** | Spreads application traffic across the edges of one pool | Any L7 load balancer or Kubernetes Ingress/Gateway | None |
| **Observability stack** (optional) | Prometheus scrapes, OTLP trace collector | Your existing tooling | Yours |
| **OCI registry** (optional) | Source of gateway plugins distributed as OCI artifacts | Your registry, or the plugin marketplace's | Plugin images |

The edge has **no dependency on Redis, NATS or a shared database**. Everything it needs to serve a request is in its own process and its own SQLite file.

## How the pieces connect

### Network paths

| From | To | Port / protocol | Direction | Needed for |
|---|---|---|---|---|
| Applications | Edge load balancer | 443 → edge `:8080` (`PORT`), HTTP/1.1 and SSE | inbound to edges | All LLM, tool and datasource traffic |
| Edge | Studio | `:50051` (`GRPC_PORT`), gRPC over HTTP/2, TLS | **outbound from edge** | Config, heartbeats, token validation, analytics, budget sync |
| Edge | LLM providers, tool and datasource upstreams | 443 | outbound | Proxying |
| Edge | OCI registry | 443 | outbound | Only if you distribute gateway plugins as `oci://` artifacts |
| Browsers, admin API clients | Studio | 443 → Studio `:8080` (`SERVER_PORT`) | inbound to Studio | Admin UI, Portal, Chat, management API |
| Studio | PostgreSQL | 5432 | outbound | Always |
| Studio | LLM providers, tools, datasources, embedders | 443 | outbound | Chat, RAG ingestion, tool calls made from Chat |
| Prometheus | Studio `:8080`, edges `:8080` at `METRICS_PATH` | HTTP | inbound | Metrics (optional) |
| Studio, edges | OTLP collector | gRPC (`TRACING_ENDPOINT`) | outbound | Traces (optional) |

Studio's embedded gateway listener (`PROXY_PORT`, 9090) and its documentation server (`DOCS_PORT`, 8989) are not part of this architecture: do not publish them.

The load balancer in front of Studio's gRPC port must support **HTTP/2 and long-lived streams**. Each edge holds one stream open indefinitely and sends a keepalive ping every 30 seconds, so idle timeouts of a minute or more are fine.

### What travels over the control link

Everything between an edge and Studio goes over the single gRPC connection that the edge opens:

| Flow | Direction | When | Notes |
|---|---|---|---|
| **Configuration snapshot** | Studio → edge | At edge start, and when an admin pushes configuration | Global objects plus the edge's own namespace: LLMs, Apps, filters, plugins, model prices, routers, tools, datasources. Secrets in the snapshot are encrypted with `MICROGATEWAY_ENCRYPTION_KEY`. Pushes are manual: admins decide when a change reaches the data plane. App edits arrive without a push (see [Why changes wait for a push](./edge-gateways.md#why-changes-wait-for-a-push)). |
| **Heartbeat** | edge → Studio | Every 30 s (`EDGE_HEARTBEAT_INTERVAL`) | Reports the loaded configuration checksum, so Studio can show each edge as In Sync, Pending or Stale. Also carries queued [edge-to-control plugin payloads](./plugins-edge-to-control.md). |
| **Token validation** | edge → Studio → edge | On a cache miss, and ahead of expiry for tokens in use | By default credentials are not bulk-synced (with `EDGE_CREDENTIAL_SYNC=full`, Enterprise, an edge keeps a hashed list of its namespace's keys instead: see [Active-Active](./deployment-active-active.md#keys-an-edge-has-never-seen-full-credential-sync-enterprise)). An edge asks Studio about a token the first time it sees it and caches the answer in memory for 5 minutes (`EDGE_TOKEN_CACHE_TTL`). Requests that miss together share one call, which times out after 5 s. From 80% of the TTL, the first request to use an entry triggers one background revalidation and is served from the cache, so a busy token never expires under load. A token revoked in Studio stops working on a connected edge within about a second (Studio sends every edge a `credential.changed` notice and the edge drops its cached entry), and on every edge within that TTL at the latest. |
| **Analytics pulse** | edge → Studio | Every 10 s in the Helm chart and packaged example (`interval_seconds` in the file at `PLUGINS_CONFIG_PATH`), or sooner when the buffer fills | Token usage, cost, proxy logs and budget events. Buffered in memory (`max_buffer_size`, 10,000 records; each request adds two to three). One pulse carries at most `max_buffer_size` records and 8 MB; a larger backlog (after pulses failed, or behind one slow pulse) goes as several pulses, one after the other, so a pulse always fits the control plane's gRPC message limit (`GRPC_MAX_MESSAGE_SIZE`, 16 MB). `max_batch_size` is unused: the setting is accepted but nothing reads it. A busy edge fills the buffer before the interval and sends early, logging `Analytics buffer is full` at WARN each time: size `max_buffer_size` to about three times your peak request rate times `interval_seconds` to keep the interval. A batch that is not acknowledged is sent again unchanged, for up to `edge_retention_hours` (24), and Studio stores each batch once, so a lost acknowledgement does not count spend twice (2.3 on both sides). |
| **Budget sync** | Studio → edge | Every 30 s (`BUDGET_SYNC_INTERVAL`, set on Studio) | Estate-wide spend per App and the current block list, so every edge enforces budgets on the total, not just its own traffic. |

> **Set `PLUGINS_CONFIG_PATH`.** The analytics pulse is loaded from that file. An edge without it serves traffic normally but never reports analytics, so dashboards and budgets stay empty. If the file omits `interval_seconds`, the pulse runs every 5 minutes. Both Studio and the Microgateway log each configured path at startup (`grep 'startup path'`).

### The path of one request

For an application calling `POST /llm/call/{llm-slug}/v1/chat/completions` on an edge:

1. **Authenticate.** The edge looks up the App credential in its in-memory token cache. On a miss it asks Studio over gRPC (the only step that can involve the control plane) and caches the result; concurrent misses for one token share that call.
2. **Authorise.** It checks that the App may use this LLM, using the Apps and LLMs from its local snapshot.
3. **Budget.** Enterprise edges check the App's spend against its budget from local counters, which Studio's budget sync keeps aligned with the estate-wide total.
4. **Policy.** Filters, guardrails and plugins run in-process (plugins as local subprocesses).
5. **Proxy.** The edge forwards the request to the upstream provider and relays the response, streaming chunk by chunk for SSE.
6. **Record.** Usage, cost and the proxy log are queued for the next analytics pulse and for the edge's local database, which a single background writer updates in batches, off the request path.

Steps 1–4 and 6 are what the benchmark's "0.13–0.16 ms of the gateway's own processing" measures.

## Failure behaviour

Plan the control plane's availability around this table.

| Situation | What happens | What to plan for |
|---|---|---|
| **Studio unreachable, edges running** | Edges keep serving from their loaded configuration and reconnect in the background (`EDGE_RECONNECT_INTERVAL`, 5 s by default, doubling to at most 30 seconds). Tokens validated in the last 5 minutes keep working. Budgets are enforced on local counters. Analytics buffer in memory and are sent after reconnection. | Short Studio outages (restarts, upgrades, a database failover) are invisible to cached callers. |
| **A token the edge has not seen, while Studio is down** | Rejected: validation fails closed, with `503` and `Retry-After` (error code `credential_check_unavailable`), which vendor SDKs retry. The same applies to a cached token once its cache entry and any stale grace have run out. `401` is reserved for a token Studio has actually rejected. | On Enterprise, set `EDGE_CREDENTIAL_SYNC=full`: the edge holds the hashed list of its namespace's keys and accepts a key it has never seen while Studio is down, for up to `EDGE_CREDENTIAL_SYNC_MAX_AGE` (24 h) after its last sync ([full credential sync](./edge-gateways.md#full-credential-sync-enterprise)); a key created after that sync still gets `503`. Otherwise, if availability matters more than prompt revocation, set `EDGE_TOKEN_CACHE_STALE_GRACE` (for example `30m`) to keep serving expired cache entries while Studio is unreachable. An explicit rejection from Studio always wins. |
| **An edge starts while Studio is down** | By default the edge exits: it will not serve without a configuration from Studio. On Kubernetes the pod crash-loops until Studio is back. With `EDGE_START_FROM_LAST_KNOWN_GOOD=true` an edge whose database survived the restart waits `EDGE_STARTUP_CONTROL_TIMEOUT` (30 s) for a control plane, then starts from the configuration snapshot it last applied (stored encrypted in its database), reports `config_source: last_known_good` on `/ready`, and takes the live configuration when it reconnects. It refuses, and exits as before, if it has no stored snapshot, if the snapshot is for another namespace or does not decrypt with its `ENCRYPTION_KEY`, or if it has been without a control plane for longer than `EDGE_LAST_KNOWN_GOOD_MAX_AGE` (72 h). Without full credential sync (Enterprise) that is every token: its token cache is in memory and empty after a restart, so every request gets `503` (the row above) until Studio answers. With full credential sync it validates tokens from the hashed list in its database. | Decide whether edges may start from last-known-good: such an edge serves what it last knew, so something removed in Studio since then keeps working on it until it reconnects, and with full credential sync so does a key revoked meanwhile (the same trade as `EDGE_TOKEN_CACHE_STALE_GRACE`). It needs a database that outlives the pod: the StatefulSet form of the chart with persistence. Without the option, run enough edges to carry peak load **without** autoscaling, so that a Studio outage during a scale-up or a node replacement does not remove capacity. |
| **Studio down for a long time** | Undelivered analytics wait in the edge's memory as a backlog of serialized pulses, up to `max_backlog_bytes` (256 MiB, about 900,000 requests; 64 MiB in the Helm chart, whose default memory limit is 1Gi), and are sent, oldest first, when Studio answers. Beyond that bound, or older than 24 hours (`edge_retention_hours`), they are dropped with a warning that says why pulses were failing, and counted in `microgateway_analytics_pulse_dropped_records_total{reason}` on the edge's `/metrics`. The backlog is lost if the edge restarts during the outage; the edge's local database keeps its own copy. Budget blocks decided by the estate-wide total stop updating until the backlog arrives. | Size `max_backlog_bytes` for the longest outage whose analytics must survive (about 280 bytes per request without stored bodies) and give edges that much memory, plus about 50 MB; watch `microgateway_analytics_pulse_backlog_bytes` and the dropped counter. Sizing, memory and what it means for budgets: [Analytics during a control-plane outage](./edge-gateways.md#analytics-during-a-control-plane-outage). |
| **An edge is pushed past its capacity** | Latency rises as the CPU fills. If Go memory passes 85% of the memory limit (`OVERLOAD_MEMORY_THRESHOLD`), new requests get 503 with `Retry-After: 1`, which vendor SDKs retry, until it falls; requests in flight complete. `MAX_INFLIGHT_REQUESTS` adds an optional cap. | Size for peak with the planning figure below, and alert on `microgateway_overload_shedding`. |
| **An upstream provider fails** | A refused or dropped upstream connection is answered with 502, a timed-out one with 504. | Use LLM fallbacks or routers if a provider's availability matters. |
| **An edge crashes or is killed** | Other edges carry the traffic. That edge's in-memory analytics buffer (up to one pulse interval of records) is lost; graceful shutdown flushes it. | Use graceful termination (the chart's 40 s grace period is enough). |
| **A whole site is lost** (two-site deployment) | Edges of that site move to the other site's control plane (`CONTROL_ENDPOINTS`); the surviving replicas follow the database failover, if there is one, without a restart. | See [When something fails](./deployment-active-active.md#when-something-fails) on the Active-Active page, including why automatic failover between two sites needs a witness in a third location. |
| **PostgreSQL fails over** | From 2.3, Studio's readiness probe (`/ready`) stays 200 for `DATABASE_READY_GRACE` (30 s) after the database stopped taking writes, so a failover shorter than that keeps every replica in the load balancer and requests get an answer from Studio rather than a refused connection; after it, `/ready` fails until the database is back. The body says `"database": "writable"`, `"read_only"` or `"unreachable"`. Studio does not need restarting, and its liveness probe (`/health`) never fails for the database. Edges are unaffected apart from the token-miss and analytics behaviour above. | Use a managed or replicated PostgreSQL with automatic failover, and keep `DATABASE_READY_GRACE` longer than its promotion time (see [Readiness during a failover](./configuration.md#postgres-with-a-standby-failover)). |

**Budget accuracy.** With several edges, a budget is enforced on the estate-wide total with a delay of roughly one analytics pulse plus one budget sync (about 40 seconds with the defaults). An App can overrun its budget by the spend it makes across all edges in that window. See [Budget Control](./budgeting.md).

## The control plane

### One instance, with a cold standby

> **In 2.2 this is the only supported shape.** Never run two 2.2 Studio instances against the same database at the same time, including behind a load balancer and as a "warm" standby. From 2.3, several replicas can run at once ([below](#several-replicas-from-2-3)); a single instance remains a valid choice when one site is enough.

Run AI Studio as a **hot / cold singleton**: exactly one **hot** instance serves the UI, the API and the edges, and an optional **cold** standby is installed and configured but stopped. Availability comes from the database and from fast restarts or failover, not from replicas:

- **In 2.2, Studio keeps edge connections, the embedded gateway's routing table, loaded Studio plugins and live chat sessions in memory, per process.** With two instances running, a configuration push handled by one does not reach edges connected to the other, and UI requests need session affinity. Two instances starting together also run the database migrations concurrently. The Helm chart deploys a single replica for this reason.
- **It does not need more.** Studio is not on the data path: it serves administration, the portal, chat and the edges' control traffic. Scale it vertically if chat usage grows.
- **A restart or failover is cheap.** Edges reconnect on their own, and callers with cached tokens do not notice.

Set up the pair like this:

- **Hot instance.** On Kubernetes, a single-replica Deployment with the `Recreate` strategy (so two instances never run side by side during an upgrade; the Helm chart's default, `midsommar.strategy`), readiness on `/ready` and liveness on `/health`. The scheduler restarts it or moves it to another node, which is the cold failover. On VMs, one instance under systemd with an automatic restart.
- **Cold standby** (VMs, or a second cluster or region). The same version and configuration as the hot instance: the same `DATABASE_URL`, `TYK_AI_SECRET_KEY`, `MICROGATEWAY_ENCRYPTION_KEY`, `GRPC_AUTH_TOKEN`, TLS certificates and license, and access to the same `data/` contents (a shared or replicated volume, or restored from backup). Keep it stopped, and upgrade it whenever the hot instance is upgraded.
- **Failover.** Confirm the hot instance is stopped (fence it, or stop its host) before starting the standby. Then point the UI/API endpoint and the edges' gRPC endpoint (`CONTROL_ENDPOINT`) at the standby, for example with a DNS record or a load balancer target that you switch, so edges reconnect without being reconfigured. Fail back the same way: stop one instance before starting the other.

### Several replicas (from 2.3)

> This section describes 2.3. In 2.2, run the hot / cold singleton above.

From 2.3, several AI Studio replicas can serve one PostgreSQL database behind a load balancer, in one site or spread over two (see [Active-Active (Two Sites)](./deployment-active-active.md) for the second case: the database, the witness, what must match in both sites and the runbooks). The replicas coordinate through the database; there is nothing to configure beyond running them against the same database:

- **Edges** connect to any replica. A configuration push is delivered by whichever replica holds each edge's connection, and its outcome can be read from any replica. An edge that reconnects to another replica during a push still gets it.
- **Changes** made on one replica reach the others within about a second: their embedded gateways reload changed LLMs, datasources and filters, budget caches are cleared, and Studio plugins that were changed, deactivated or deleted are restarted or stopped. Events for edges (budget sync, plugin events) reach the edges of every replica.
- **Work that must happen once** runs on one replica, the leader: budget aggregation and alerts, the budget sync to edges, marketplace sync and usage reports. If the leader stops, another replica takes over within about 30 seconds (at once on a clean shutdown). A replica restarted after a crash on the same host takes over from its dead predecessor at once (its process is gone), or 5 to 10 seconds after the crash when it is a new container in the same pod, and catches up on the leader's start-up work (marketplace sync, budget sync to edges) when it gets the lease. With SQLite, the one Studio process always leads. Scheduled plugin tasks have their own lease and move the same way.
- **Upgrades** can roll one replica at a time: database migrations run under a lock, and a replica that stops hands its edges and pushes over to the others. Use a rolling update strategy: the Helm chart uses one when `replicaCount` is above 1, and `Recreate` for a single instance (see [Several Studio replicas](./deployment-helm-k8s.md#several-studio-replicas)).

`GET /api/v1/cluster/status` (administrators) lists the live replicas, the edges each holds and which one is the leader, and warns about anything that needs attention, including replicas whose [shared secrets](#secrets-that-must-match) differ.

What the deployment must provide:

- **PostgreSQL.** Several replicas need PostgreSQL; SQLite is single-process.
- **Session affinity for the UI.** Chat and agent conversations, and MCP connections over SSE, are held by the replica that started them. Route each browser session to one replica (sticky sessions on the load balancer).
- **Health checks on `/ready`.** The load balancer checks `GET /ready`, which stays 200 through a database failover shorter than `DATABASE_READY_GRACE` (30 s) and fails on a replica that cannot reach the database for longer; use `GET /ready?require=write` instead to send traffic only to replicas whose database takes writes. Use `GET /health` for liveness: it never looks at the database. See [Readiness during a failover](./configuration.md#postgres-with-a-standby-failover).
- **Nothing shared for branding.** The logo and favicon are in the database: an upload through one replica is served by the others within a second or two.
- **Log exports stay on the replica that made them.** Download an export through the replica that created it (session affinity does this), or give the replicas of one site a shared volume at `EXPORT_STORAGE_PATH`.
- **Plugins from the marketplace or an OCI registry.** A plugin installed from a local file (`file://`) must exist at the same path on every replica.
- **The same configuration and secrets** on every replica (the table below).

Two settings change on their own schedule rather than at once: team budget settings and webhook targets are re-read every 30 seconds.

### Database

- **PostgreSQL in production**, 14 or later (`DATABASE_TYPE=postgres`, `DATABASE_URL`). Use a managed service or a replicated cluster with automatic failover and point-in-time recovery. SQLite is for development.
- **Plan for analytics growth.** Every request handled by any edge becomes rows in Studio's analytics tables (`llm_chat_records`, `proxy_logs`, `tool_call_records`). By default, Studio keeps them all. From 2.4 you can set how long it keeps `llm_chat_records` and `proxy_logs` (see [Data Retention](./data-retention.md)); it doesn't delete `tool_call_records`. At 400 req/s, the planning figure of one streaming edge, that is about 35 million requests a day. Studio stored about 700 bytes per request across `llm_chat_records` and `proxy_logs` with bodies off, so about 25 GB a day at that rate. Size storage for your retention period. Don't delete chat records with a job of your own: Studio adds them up into daily totals first, so that reports stay right.
- **Table size does not slow Studio's periodic work.** The budget sync (every 30 s) and usage telemetry read only rows added since their last pass. They sum the current period once at start-up, so the first pass after a restart on a very large database takes longer.
- **Bodies are opt-in.** Request and response bodies are stored only when `ANALYTICS_STORE_REQUESTS` / `ANALYTICS_STORE_RESPONSES` are set on the edges (up to `ANALYTICS_MAX_BODY_SIZE`, 4 KB each). Leave them off unless you need them: they multiply database size and they copy prompts into the control plane's region (see [Data residency](#data-residency)).

### Persistent files

Studio also writes a small amount to its working directory's `data/` folder: log exports (`EXPORT_STORAGE_PATH`) and the OCI plugin cache (`AI_STUDIO_OCI_CACHE_DIR`). Log exports are per replica: an export is a file on the replica that made it, and is downloaded from that replica. The export folder is created with mode 0700 (an existing one is changed to 0700) and each export file with 0600, so only the Studio user can read them.

From 2.3 the uploaded logo and favicon are stored in the database, not in `data/branding`, so they survive restarts and every replica serves them. When you upgrade an installation that has a custom logo or favicon, start the first 2.3 replica with the old `data/branding` volume (`BRANDING_STORAGE_PATH`) still mounted: it imports the files once. After that the directory is not used. The OCI cache is also what enables the plugin marketplace: without `AI_STUDIO_OCI_CACHE_DIR`, the marketplace does not start.

### Secrets that must match

| Setting on Studio | Setting on every edge | Purpose |
|---|---|---|
| `GRPC_AUTH_TOKEN` (and `GRPC_AUTH_TOKEN_NEXT` during rotation) | `EDGE_AUTH_TOKEN` | The shared edge token. It authenticates edges in the default namespace only; an edge in another namespace uses an edge token instead (see [Edge tokens and namespaces](./edge-gateways.md#edge-tokens-and-namespaces)). With neither set, only edges with an edge token can connect. |
| `MICROGATEWAY_ENCRYPTION_KEY` (exactly 32 characters) | `ENCRYPTION_KEY` | Encrypts provider API keys and other secrets inside configuration snapshots. The 32 characters are the key itself, so generate it with `openssl rand -base64 24` (24 random bytes); a key from `openssl rand -hex 16` has only 16 random bytes in its 32 characters. Changing an existing key means changing it on AI Studio and every edge together. |
| `TYK_AI_LICENSE` | `TYK_AI_LICENSE` | Enterprise license. The same license on every Studio replica and every edge. |
| `TYK_AI_SECRET_KEY` | — | Encrypts secrets at rest in Studio's database. Required: Studio does not start without it, or with one of the example values listed in [Secrets](./secrets.md). Back it up: losing it makes stored secrets unreadable. |
| `CSRF_KEY` | — | Signs the CSRF tokens of the admin UI and portal. Required with more than one Studio replica: without it each replica generates its own key at start, and a form loaded from one replica is refused by another. |

With several Studio replicas, every setting in the Studio column must have the same value on each replica, in every site. Each replica records a short keyed fingerprint (never the value) of `CSRF_KEY`, `TYK_AI_SECRET_KEY`, `MICROGATEWAY_ENCRYPTION_KEY` and `GRPC_AUTH_TOKEN` with its registration, and `GET /api/v1/cluster/status` warns, naming the setting and the replicas, when live replicas disagree or when more than one replica runs without `CSRF_KEY`. A replica that notices a disagreement when it starts logs the same warning. Replicas are never refused for it: during a rolling rotation they disagree for a while, and the warning goes when the last one has the new value.

Rotate the edge token without downtime: set the new value as `GRPC_AUTH_TOKEN_NEXT` on Studio, roll the edges onto it, then promote it to `GRPC_AUTH_TOKEN`.

## The data plane

### Measured performance

From the 2.2 benchmark: the Enterprise Microgateway in edge mode, built from the 2.2 release commit and run with its default settings, on one **c7i.xlarge (4 vCPU, 8 GiB)** on AWS, connected to Studio, with analytics shipping, a budget on the App and a priced model. The full method and results are in the benchmark report (`benchmarks/gateway/benchmark-results.md` in the source repository).

| | One 4-vCPU edge |
|---|---|
| Latency added, native endpoints (`/llm/call`, `/llm/rest`, `/llm/stream`), including one network hop | **0.54–0.58 ms p50, 0.75–0.84 ms p99** |
| Of which, the gateway's own processing | 0.13–0.16 ms p50, 0.18–0.23 ms p99 |
| Latency added, OpenAI-compatible endpoints (`/ai/…`, unified `/v1`) | 0.77–0.93 ms p50, 1.05–1.25 ms p99 |
| Non-streaming capacity (upstream answers in 20 ms) | **~8,550 req/s** at 3.5 cores, 0 errors; +0.55 ms p50 and +8 ms p99 at 6,000 req/s |
| Streaming capacity (300 ms to first token, 4.3 s streams) | **~690 req/s**, ~3,000 concurrent streams, all 4 cores, 0 errors; time to first token within ~15 ms of the upstream's up to 450 req/s |
| 3× burst to 570 req/s for 30 s | 0 errors; gateway p99 peaked at 1.5 ms, recovered immediately |
| One hour at 377 streaming req/s | 0 errors; no latency, memory or goroutine drift; gateway p99 0.52–0.55 ms throughout |
| Memory (RSS) | 560–650 MB at 377 streaming req/s; up to 1.45 GB at streaming saturation; under 0.9 GB at the non-streaming ceiling |
| Cost of prompt size | about 0.02 ms per KB (a 256 KB prompt adds ~5 ms) |

Two things to take from this:

1. **Latency is not the sizing constraint.** A model takes hundreds of milliseconds to seconds to produce its first token; the gateway adds about half a millisecond until the node runs out of CPU. Where you place the edge relative to your applications and your providers matters far more than the gateway itself.
2. **Size by throughput per node, and scale out.** Both limits are CPU, and each edge serves from its own copy of the configuration, so capacity grows linearly with the number of nodes.

### Sizing the edge pool

1. **Estimate peak request rate per namespace**, split into streaming and non-streaming. Chat and agent traffic is mostly streaming.
2. **Use a planning figure per 4-vCPU node of about 400 streaming req/s or 6,000 non-streaming req/s**, about 60% and 70% of measured capacity. At those rates latency is flat (time to first token within ~10 ms of the upstream's, non-streaming p50 within ~0.6 ms of direct), the one-hour soak held 377 streaming req/s without drift, and there is room for bursts.
3. **Nodes = ceiling(peak ÷ planning figure) + 1**, and never fewer than 2 per pool, spread across availability zones. The extra node covers a node or zone loss and rolling upgrades.

| Peak load (one namespace) | Calculation | Edges (4 vCPU) |
|---|---|---|
| 50 streaming req/s (a few thousand interactive users) | 50 ÷ 400 → 1, +1 | **2** (the minimum) |
| 1,200 streaming req/s | 1,200 ÷ 400 → 3, +1 | **4** |
| 5,000 streaming req/s | 5,000 ÷ 400 → 13, +1 | **14** |
| 20,000 non-streaming req/s (batch classification) | 20,000 ÷ 6,000 → 4, +1 | **5** |

Adjust for your traffic:

- **Long streams.** The benchmark's streams lasted 4.3 s. Reasoning models and long generations keep streams open for 30 s or more, so the same request rate means many more concurrent streams (concurrent streams ≈ request rate × stream duration). Check concurrency as well as rate, and measure with your own stream profile if it is far from the benchmark's.
- **Large prompts.** RAG and agent workloads with prompts of tens or hundreds of KB spend more CPU per request. Lower the planning figure, or measure.
- **Policy you add.** The benchmark ran with a budget but no filters, guardrails or plugins. Guardrails that call a model, and plugins that do real work, add their own cost.
- **OpenAI-compatible endpoints** (`/ai/…`, `/v1`) do a second internal pass and add about 0.3 ms more than the native endpoints. Their capacity was not measured separately; expect it to be lower, since each request is handled twice.

### Node shape

- **4 vCPU and a 4 GiB memory limit per edge** matches the benchmarked node with headroom. Memory stayed under 650 MB through the one-hour soak and reached 1.45 GB at streaming saturation, so a 4 GiB limit keeps overload protection out of the way until the CPU is full. Larger nodes should help both kinds of traffic, since both are CPU-bound, but only 4 vCPU was measured; more nodes is the proven lever.
- **Leave headroom above the working set for overload protection.** In a container with a memory limit, the edge sets a soft `GOMEMLIMIT` at 90% of it and starts refusing new requests at 85% (see [Failure behaviour](#failure-behaviour)). With a limit close to the working set, shedding would start before the CPU is used.
- **Garbage collection.** With `GOGC` unset the edge adapts it to its live heap, from 400 down to Go's default of 100 as open streams grow (`microgateway_gogc`). For streaming-heavy edges with memory to spare, `GOGC=400` measured about 9% more streaming capacity for about 2.4 times the memory (3.4 GB at saturation).
- **The Helm chart's default resources (500m CPU; 256 MiB memory request, 1 GiB limit) are for evaluation.** Set requests and limits for production. The 1 GiB limit covers the working set measured at 3,000 requests per second (about 480 MB) with the chart's 64 MiB analytics backlog and about 50 MB more, under the 85% shedding line; it does not cover streaming saturation (1.45 GB above), nor the microgateway's own 256 MiB backlog with room to spare.
- **Local disk for the SQLite file**, one per node, never shared between nodes. The edge rewrites its tables on every sync and its queued data carries no node identity, so two edges cannot share one database. A node-local volume (Kubernetes `emptyDir` or a PVC) is right: configuration is rebuilt from Studio on every start.
- **Disk space.** The edge keeps one analytics row per request (about 360 bytes) for `ANALYTICS_RETENTION_DAYS`: 7 days by default when the analytics pulse ships every row to Studio, 90 days otherwise. At a steady 1,000 req/s that is about 31 GB a day, so about 220 GB for the default week. The rows back the edge's own analytics API; Studio's dashboards and budgets use the copies shipped to Studio. Set `ANALYTICS_RETENTION_DAYS=1` on busy edges unless you query the edge directly, and size the volume for your retention. The write-ahead log is capped at 64 MB. Watch `microgateway_sqlite_db_bytes`.

### Autoscaling

Autoscaling on CPU works for both kinds of traffic, since both reach their limit with the CPU nearly full (all 4 cores for streaming, 3.5 for non-streaming). The chart's HPA (off by default) targets 75% CPU, which is close to the planning point. One caution:

- New edges need Studio to start. Set `minReplicas` to cover normal peak load, and let autoscaling handle bursts above it.

### Load balancing

- Use round-robin or least-connections across the edges of one pool. Edges keep no session state, so no affinity is needed.
- Health-check `GET /ready` (checks the local database and plugins) and use `GET /health` for liveness.
- Allow long-lived responses. A stream can run for up to 30 minutes (`GATEWAY_STREAM_MAX_DURATION`) and be silent for up to 5 minutes per failover attempt (`GATEWAY_STREAM_IDLE_TIMEOUT`). Set the load balancer's idle timeout above 5 minutes, or higher if you use failover, and its total request timeout, if it has one, above 30 minutes. See [Time limits](./proxy.md#time-limits).
- Do not buffer SSE responses at the load balancer.
- `/metrics` is served on the same port as traffic. Protect it with `METRICS_AUTH_TOKEN`, or block it at the load balancer.

## Topologies

### Single region

The starting point for most organisations: one Studio, one edge pool in the default namespace, one region.

```
   Region A
   ┌──────────────────────────────────────────────────────────────┐
   │  AZ 1            AZ 2            AZ 3                        │
   │  ┌───────┐      ┌───────┐      ┌───────┐                     │
   │  │Edge 1 │      │Edge 2 │      │Edge 3 │  ◄── Load balancer  │
   │  └───┬───┘      └───┬───┘      └───┬───┘                     │
   │      └──────────────┼──────────────┘                         │
   │                     ▼ gRPC :50051                            │
   │             ┌──────────────┐     ┌──────────────────────┐    │
   │             │  AI Studio   │────►│ PostgreSQL (multi-AZ)│    │
   │             └──────────────┘     └──────────────────────┘    │
   └──────────────────────────────────────────────────────────────┘
```

- At least 2 edges (3 is better) across availability zones. Studio in any one zone; PostgreSQL multi-AZ.
- On Kubernetes, edges and Studio can share a cluster. Keep them on separate node pools if you want gateway capacity isolated from Chat and ingestion work in Studio.

### Multi-region and data residency

One Studio manages edge pools in several regions. Each region's pool uses its own **namespace** (`EDGE_NAMESPACE`), so it receives only the global objects plus its region's LLMs, Apps, filters and plugins. For example, an EU pool can be given only LLM configurations pointing at EU endpoints.

```
                         ┌───────────────────────────┐
                         │  Control region           │
                         │  AI Studio + PostgreSQL   │
                         └───▲──────────▲─────────▲──┘
                  gRPC :50051│          │         │ (edges dial out)
          ┌──────────────────┘          │         └──────────────────┐
  ┌───────┴─────────────┐   ┌───────────┴─────────┐   ┌──────────────┴──────┐
  │ eu-west             │   │ us-east             │   │ ap-southeast        │
  │ namespace: eu       │   │ namespace: us       │   │ namespace: apac     │
  │ 3 edges + LB        │   │ 4 edges + LB        │   │ 2 edges + LB        │
  │ → EU model endpoints│   │ → US model endpoints│   │ → AU model endpoints│
  └─────────────────────┘   └─────────────────────┘   └─────────────────────┘
```

- **Latency.** The control link is not on the request path, so the distance between a region and the control region affects only token-cache misses (one round trip, at most once per token per 5 minutes per edge), analytics delay and configuration pushes.
- **Sizing.** Size each regional pool on its own with the method above.
- **Pushes are per namespace.** An admin can roll a change out to one region before the others.
- On Kubernetes, deploy one Microgateway release per region with its own `edgeNamespace`. See [Kubernetes / Helm](./deployment-helm-k8s.md).

#### Data residency

Prompts and completions pass through the regional edge to the regional provider and **do not cross to the control region** in the default configuration. What does cross is the analytics record for every request: App, model, token counts, cost, latency and status. If you turn on body storage (`ANALYTICS_STORE_REQUESTS` / `ANALYTICS_STORE_RESPONSES`), up to 4 KB of each request and response is shipped to Studio too, so keep it off for regions under residency rules, or place Studio in the most restrictive jurisdiction. Guardrails and filters run on the edge, inside the region.

### Two sites (active-active)

Two control planes, one per site, over one PostgreSQL replicated synchronously between the sites; edges list both control planes, their own site first, and keep serving when either site is lost. The whole design (database requirements, why automatic failover needs a witness in a third location, what must match, failure behaviour and runbooks) is on its own page: [Active-Active (Two Sites)](./deployment-active-active.md).

```
   Site A                              Site B
   Studio replicas ─┐            ┌─ Studio replicas
   Edges ───────────┤            ├─ Edges
                    ▼            ▼
   PostgreSQL primary ◄──sync──► PostgreSQL hot standby
                    (witness in a third location for automatic failover)
```

### Hybrid and on-premises edges

Because edges only dial out, an edge can run in a customer data centre, a partner network or a different cloud from Studio, with no inbound firewall rules on that side. The site needs outbound access to Studio's gRPC endpoint and to its model providers (or its self-hosted models). This is the usual shape for keeping inference traffic next to on-premises GPUs while administering centrally.

### With self-hosted models on Kubernetes

When the models are your own (vLLM, SGLang, TGI) on Kubernetes, the edge sits in front of the Gateway API Inference Extension: the edge decides whether a request may happen and what it costs, and the Inference Extension picks the model pod. See [Running Alongside the Kubernetes Inference Gateway](./deployment-kubernetes-inference-gateway.md).

## Security

- **TLS on the control link.** Studio serves gRPC with TLS by default (`GRPC_TLS_CERT_PATH`, `GRPC_TLS_KEY_PATH`), and edges require TLS unless `EDGE_ALLOW_INSECURE=true`. Since 2.4.0 the Helm chart serves gRPC with TLS by default, using a CA it generates and the bundled edge trusts (see [gRPC TLS](./deployment-helm-k8s.md#grpc-tls)); you can also terminate TLS for port 50051 at a load balancer that supports gRPC. Edges verify Studio's certificate against `EDGE_TLS_CA_PATH`, or the system trust store when it is unset: give edges outside the cluster the chart's CA, or use a publicly trusted certificate. `EDGE_SKIP_TLS_VERIFY` only works together with `EDGE_ALLOW_INSECURE=true`; never set either in production.
- **Edge identity.** An edge authenticates with an edge token bound to its namespace, or, in the default namespace only, with the shared `GRPC_AUTH_TOKEN`. Studio does not verify client certificates, so if you need mutual TLS between edges and Studio, provide it with a service mesh or at the load balancer.
- **Egress control.** Since 2.3 every node refuses LLM upstreams, guardrail providers and filter HTTP calls on internal addresses unless `LLM_UPSTREAM_BLOCK_INTERNAL=false`; name in-cluster model servers in `LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS`, and restrict external hosts with `LLM_UPSTREAM_ALLOWED_HOSTS`. Each edge applies its own setting. The policy does not cover every outbound client (see [Outbound network policy](./proxy.md#outbound-network-policy)), so add network policy too.
- **Plugins.** Gateway plugins run as local subprocesses on each edge. With `oci://` plugins, each edge pulls from the registry on start; restrict registries with `OCI_PLUGINS_ALLOWED_REGISTRIES`.
- **Studio exposure.** Only Studio's `:8080` (UI and API) and `:50051` (edges) need to be reachable, and `:50051` only from the networks your edges run in.

## Observability

Every node exposes Prometheus metrics at `METRICS_PATH` (default `/metrics`) on its main port, once `METRICS_AUTH_TOKEN` is set or `METRICS_ALLOW_UNAUTHENTICATED=true`. Metrics follow the OpenTelemetry GenAI conventions, plus governance metrics. Set `ENABLE_TRACING=true` and `TRACING_ENDPOINT` to export traces over OTLP. See [Observability](./observability.md).

Watch at least:

| Signal | Where | Why |
|---|---|---|
| Edge CPU against 70% of the node | infrastructure metrics | The capacity limit, streaming and non-streaming |
| `gen_ai_server_time_to_first_token_seconds` and request duration, by edge | edge metrics | What users feel; mostly the provider |
| Gateway overhead (`Server-Timing`, enabled with `GATEWAY_SERVER_TIMING=true`) | response headers, sampled | Should stay near 1 ms p99 below the knee |
| Edge sync status (In Sync / Pending / Stale / Disconnected) | Studio → Edge Gateways, or `GET /api/v1/sync/status` | An edge that has stopped receiving configuration or heartbeating |
| Edge data volume usage, `microgateway_sqlite_db_bytes` | infrastructure and edge metrics | Local database growth (see [Node shape](#node-shape)) |
| `microgateway_overload_shedding`, `microgateway_overload_rejected_memory_total` | edge metrics | The edge is refusing requests to protect its memory: add capacity |
| `microgateway_analytics_writer_events_dropped_total` | edge metrics | Local analytics rows dropped because the writer's queue was full (0 throughout the benchmark) |
| PostgreSQL storage and analytics table sizes | database metrics | Analytics growth; set a [retention period](./data-retention.md) |
| `aistudio_policy_blocks_total` | edge metrics | Budget, filter and access blocks |

## Deployment checklist

**Control plane**

- [ ] Studio: one instance with an optional cold standby, or (from 2.3) several replicas; `GATEWAY_MODE=control`
- [ ] One instance: `Recreate` upgrades and a persistent `data/` volume; a cold standby, if used, with the same version, configuration, secrets and `data/` contents, stopped, and a documented failover that stops the hot instance first and switches the UI and gRPC endpoints
- [ ] Several replicas: PostgreSQL, the same secrets and `CSRF_KEY` on every replica, sticky sessions for the UI, `/ready` health checks, rolling upgrades (see [Several replicas](#several-replicas-from-2-3))
- [ ] Two sites: synchronous replication between them, a witness in a third location (or a documented manual promotion), `CLUSTER_NODE_LABEL` per site, `CONTROL_ENDPOINTS` on edges with the own site first (see [Active-Active](./deployment-active-active.md))
- [ ] PostgreSQL 14+, managed or replicated, with automatic failover and backups; `DATABASE_URL` naming every node with `target_session_attrs=read-write`, and `DATABASE_READY_GRACE` longer than the failover's promotion time
- [ ] `TYK_AI_SECRET_KEY`, `MICROGATEWAY_ENCRYPTION_KEY` (32 characters), `GRPC_AUTH_TOKEN` and `TYK_AI_LICENSE` stored in a secret manager and backed up
- [ ] gRPC `:50051` with TLS, reachable from edge networks only
- [ ] UI/API ingress with TLS
- [ ] Analytics retention plan for the database (see [Data Retention](./data-retention.md))
- [ ] `AI_STUDIO_OCI_CACHE_DIR` set if you use the plugin marketplace or OCI plugins

**Each edge pool (one per namespace)**

- [ ] `GATEWAY_MODE=edge`, `CONTROL_ENDPOINT`, `EDGE_NAMESPACE`, `EDGE_AUTH_TOKEN`, `ENCRYPTION_KEY`, `TYK_AI_LICENSE`; a unique `EDGE_ID` per node (the Helm chart uses the pod name)
- [ ] `PLUGINS_CONFIG_PATH` pointing at an analytics-pulse file that exists, with `interval_seconds` set; confirm with `grep 'startup path'`
- [ ] Nodes sized with the method above: at least 2, across zones, with 4 vCPU and a 4 GiB memory limit each or equivalent
- [ ] Node-local SQLite volume sized for `ANALYTICS_RETENTION_DAYS` (about 31 GB per day per 1,000 req/s), and monitoring on it
- [ ] Load balancer: `/ready` health checks, idle timeout above your longest stream, no SSE buffering, `/metrics` protected
- [ ] `minReplicas` covers normal peak; autoscaling for bursts only
- [ ] Decide on `EDGE_TOKEN_CACHE_STALE_GRACE` (availability during a Studio outage versus prompt revocation)
- [ ] Decide on `EDGE_START_FROM_LAST_KNOWN_GOOD` (edges that restart during a Studio outage start from their stored configuration, versus prompt removal and revocation); it needs edge databases on persistent volumes
- [ ] Body storage left off unless you need it, especially in residency-sensitive regions

## See also

- [Edge Gateways](./edge-gateways.md): managing edges, namespaces and configuration pushes
- [Kubernetes / Helm](./deployment-helm-k8s.md), [Docker Compose](./deployment-docker.md), [Bare Metal / VM](./deployment-packages.md): installing each component
- [Budget Control](./budgeting.md): how budgets are enforced across edges
- [Observability](./observability.md): metrics and tracing reference
- [AI Gateway](./proxy.md): endpoints and the request pipeline
