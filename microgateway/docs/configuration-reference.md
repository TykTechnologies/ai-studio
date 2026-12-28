# Configuration Reference

Complete reference for all microgateway configuration options, environment variables, and settings.

## Table of Contents

1. [Gateway Modes](#gateway-modes)
2. [Core Configuration](#core-configuration)
3. [Database Configuration](#database-configuration)
4. [Hub-and-Spoke Configuration](#hub-and-spoke-configuration)
5. [Security Configuration](#security-configuration)
6. [Observability Configuration](#observability-configuration)
7. [Performance Configuration](#performance-configuration)
8. [Advanced Configuration](#advanced-configuration)

## Gateway Modes

| Variable | Values | Default | Description |
|----------|--------|---------|-------------|
| `GATEWAY_MODE` | `standalone`, `control` (deprecated), `edge` | `standalone` | Operational mode of the gateway |

> **Deprecated:** control mode (`GATEWAY_MODE=control`) is deprecated and will be removed in a future release. AI Studio is the supported control plane: run edge gateways (`GATEWAY_MODE=edge`) against AI Studio. A microgateway started in control mode logs a deprecation warning. In Enterprise builds it serves only the default namespace (`""`, `global` or `default`) and refuses edges in any other namespace, because AI Studio licenses namespaces.

### Mode Descriptions

- **`standalone`**: Traditional single-instance deployment with local database
- **`control`**: Central hub managing edge instances via gRPC
- **`edge`**: Lightweight instance receiving configuration from control

## Core Configuration

### Server Configuration

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `PORT` | int | `8080` | HTTP API server port |
| `HOST` | string | `0.0.0.0` | HTTP API server bind address |
| `READ_TIMEOUT` | duration | `300s` | How long a client may take to send its request. It does not cut off streams |
| `WRITE_TIMEOUT` | duration | `300s` | How long the gateway may take to send a response. On the LLM routes only the time spent sending to the client counts, not the wait for the vendor: a stream has this long for each piece it sends, a whole answer has it in all. There, `0` means 10 minutes, not unlimited. See [Time limits](../../docs/site/docs/proxy.md#time-limits) |
| `IDLE_TIMEOUT` | duration | `120s` | HTTP idle timeout |
| `SHUTDOWN_TIMEOUT` | duration | `30s` | Graceful shutdown timeout |

### TLS Configuration

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `TLS_ENABLED` | bool | `false` | Enable TLS for HTTP server |
| `TLS_CERT_PATH` | string | - | Path to TLS certificate file |
| `TLS_KEY_PATH` | string | - | Path to TLS private key file |

**Example:**
```bash
TLS_ENABLED=true
TLS_CERT_PATH=/etc/certs/server.crt
TLS_KEY_PATH=/etc/certs/server.key
```

### Gateway Configuration

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `GATEWAY_TIMEOUT` | duration | `5m` | How long an LLM call that is not streamed may take. Streams have their own limits, below |
| `GATEWAY_STREAM_IDLE_TIMEOUT` | duration | `5m` | Ends a stream when the vendor has sent nothing for this long, also before its first byte. Must be more than 0 and not above `GATEWAY_STREAM_MAX_DURATION` |
| `GATEWAY_STREAM_MAX_DURATION` | duration | `30m` | Ends a stream that is still running after this long, all failover attempts together. Must be more than 0. To set it below 5 minutes, lower `GATEWAY_STREAM_IDLE_TIMEOUT` too, or the gateway does not start. See [Time limits](../../docs/site/docs/proxy.md#time-limits) |
| `PROXY_MAX_REQUEST_BODY_BYTES` | bytes | `67108864` (64 MiB) | Largest request body, in bytes (a plain number). A larger one is refused with `413`. Some routes have lower limits of their own. See [Request limits](../../docs/site/docs/proxy.md#request-limits-and-client-headers) |
| `GATEWAY_MAX_RESPONSE_SIZE` | bytes | `52428800` (50 MiB) | Most of one answer the gateway keeps in memory, in bytes (a plain number), counted after decompression. Larger answers still reach the client, unless the gateway has to hold them whole. See [Large answers](../../docs/site/docs/proxy.md#large-answers) |
| `OVERLOAD_SHEDDING_ENABLED` | bool | `true` | Refuse new proxy requests with `503` + `Retry-After: 1` (OpenAI-shaped error, code `overloaded`) while the gateway is overloaded, instead of risking an out-of-memory kill. Management, health, metrics and plugin endpoints are never refused |
| `OVERLOAD_MEMORY_LIMIT` | size | `auto` | Memory limit shedding is judged against (`2GiB`, `1536MiB`, bytes). Unset: `GOMEMLIMIT`, else the container's cgroup limit; with neither, only `MAX_INFLIGHT_REQUESTS` applies |
| `OVERLOAD_MEMORY_THRESHOLD` | float | `0.85` | Fraction of the limit at which shedding starts (Go heap goal + goroutine stacks); it stops 5 points below |
| `MAX_INFLIGHT_REQUESTS` | int | `0` | Optional cap on concurrent proxy requests (0 = none). Size it for long streaming calls, which each hold a slot for their whole duration |
| `GOGC` | int | adaptive, 100–400 (gateway default) | Go garbage-collector target. Unset, the gateway adapts it every second so the heap goal is about the live heap plus 256 MB: 400 for a small live heap (REST traffic), tapering towards 100 as it grows (thousands of streams in flight). At Go's default of 100 the small heap made the collector run ~20 times a second under load, costing ~1,000 req/s of capacity on 4 vCPU and causing p99 spikes; a fixed 400 doubled memory under heavy streaming. Set it to override (a fixed value is not adapted) |
| `GOMEMLIMIT` | size | 90% of the memory limit | Go soft memory limit. Unset and a memory limit known (`OVERLOAD_MEMORY_LIMIT` or the container's): the gateway sets 90% of it, so the larger heap never outgrows the container. Set it to override |
| `GATEWAY_ENABLE_FILTERS` | bool | `true` | Enable filter processing |
| `GATEWAY_ENABLE_ANALYTICS` | bool | `true` | Enable analytics collection |
| `GATEWAY_UNIFIED_ROUTER_PATH` | string | `/v1` | Base path of the unified OpenAI-compatible endpoint (`{base}/chat/completions`, `{base}/completions`, `{base}/models`) |
| `GATEWAY_UNIFIED_ROUTER_DISABLED` | bool | `false` | Remove the unified endpoint entirely (per-route endpoints unaffected) |
| `GATEWAY_ON_BEHALF_OF_HINT` | string | `ignore` | What happens to an `X-Tyk-User-Id` header that names a user the caller may not name: `ignore` (served, the name recorded as declared) or `reject` (`403`, code `on_behalf_of_not_permitted`). Any other value stops the start. Set the same value on every Microgateway |
| `AI_STUDIO_VERTEX_ADC` | bool | `false` | Let a Gemini Platform (Vertex) LLM with an empty API key authenticate with this edge's own Google credentials (Application Default Credentials: `GOOGLE_APPLICATION_CREDENTIALS`, gcloud credentials, or the GCP metadata server for GKE Workload Identity and Cloud Run). Same name as on AI Studio. Each edge then needs its own GCP identity with access to Vertex AI. Off: key-less Vertex LLMs are refused. An LLM's own credential JSON always takes precedence. It is also required for every Workload Identity Federation credential (`external_account`, or an `impersonated_service_account` whose source is one), whatever its `credential_source`. Without it they are refused, so set it on AI Studio and on every edge that serves such an LLM. The startup log reports, at info level, whether the setting is on and the credentials resolved (a warning when it is on and they did not) |

## Database Configuration

### Database Connection

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `DATABASE_TYPE` | string | `sqlite` | Database type (`sqlite` or `postgres`) |
| `DATABASE_DSN` | string | `file:./data/microgateway.db` | Database connection string |
| `DB_MAX_OPEN_CONNS` | int | `25` | Maximum open database connections |
| `DB_MAX_IDLE_CONNS` | int | `25` | Maximum idle database connections |
| `DB_CONN_MAX_LIFETIME` | duration | `5m` | Maximum connection lifetime (PostgreSQL only: SQLite connections are never recycled, since reopening them together only discarded their page caches) |
| `DB_AUTO_MIGRATE` | bool | `true` | Automatically run database migrations |
| `DB_LOG_LEVEL` | string | `warn` | Database logging level |

### SQLite Configuration

```bash
# File-based SQLite
DATABASE_TYPE=sqlite
DATABASE_DSN="file:./data/microgateway.db?mode=rwc"

# In-memory SQLite (testing only)
DATABASE_DSN="file::memory:?cache=shared"
```

### PostgreSQL Configuration

```bash
# Basic PostgreSQL connection
DATABASE_TYPE=postgres
DATABASE_DSN="postgres://username:password@localhost:5432/microgateway"

# PostgreSQL with SSL
DATABASE_DSN="postgres://username:password@localhost:5432/microgateway?sslmode=require"

# PostgreSQL with custom options
DATABASE_DSN="postgres://username:password@localhost:5432/microgateway?sslmode=require&connect_timeout=10"
```

### Connection Pool Optimization

| Use Case | Max Open | Max Idle | Lifetime |
|----------|----------|----------|----------|
| Development | 10 | 5 | 1m |
| Production (Low) | 25 | 10 | 5m |
| Production (High) | 100 | 25 | 10m |

## Hub-and-Spoke Configuration

### Control Instance Configuration

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `GRPC_PORT` | int | `50051` | gRPC server port |
| `GRPC_HOST` | string | `0.0.0.0` | gRPC server bind address |
| `GRPC_TLS_ENABLED` | bool | `false` | Enable TLS for gRPC server |
| `GRPC_TLS_CERT_PATH` | string | - | Path to gRPC TLS certificate |
| `GRPC_TLS_KEY_PATH` | string | - | Path to gRPC TLS private key |
| `GRPC_AUTH_TOKEN` | string | - | Current authentication token for edges |
| `GRPC_AUTH_TOKEN_NEXT` | string | - | Next authentication token (for zero-downtime rotation) |

### Edge Instance Configuration

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `CONTROL_ENDPOINT` | string | - | Control instance gRPC endpoint |
| `CONTROL_ENDPOINTS` | list | - | Ordered, comma-separated list of control planes (`host:port`), the edge's own site first. The edge connects to the first that accepts it; when its connection fails it tries the others at once, and backs off only after all have failed. Use this or `CONTROL_ENDPOINT`, not both |
| `EDGE_CONTROL_FAILBACK_INTERVAL` | duration | `0` (off) | With `CONTROL_ENDPOINTS`: how often an edge that is not on its first endpoint tries to return to it. Off, it stays until its connection ends |
| `EDGE_START_FROM_LAST_KNOWN_GOOD` | bool | `false` | Start from the configuration snapshot the edge last applied (stored encrypted in its database) when no control plane answers at start-up, instead of exiting. The edge exits as before if nothing is stored, the snapshot is for another `EDGE_NAMESPACE`, it does not decrypt with `ENCRYPTION_KEY`, the edge has been without a control plane longer than `EDGE_LAST_KNOWN_GOOD_MAX_AGE`, or the snapshot's time is in the future by the edge's clock (correct the clock, or connect to a control plane once) |
| `EDGE_STARTUP_CONTROL_TIMEOUT` | duration | `30s` | With `EDGE_START_FROM_LAST_KNOWN_GOOD`: how long the edge keeps trying its control endpoints at start-up before it uses the stored snapshot |
| `EDGE_LAST_KNOWN_GOOD_MAX_AGE` | duration | `72h` | With `EDGE_START_FROM_LAST_KNOWN_GOOD`: the longest the edge may have been without a control plane and still start from the stored snapshot. `0` means no limit |
| `EDGE_CREDENTIAL_SYNC` | string | `on_demand` | `on_demand` or `full` (Enterprise): with `full` the edge keeps the hashed list of its namespace's App keys and validates from it, so keys work while no control plane answers. Personal project keys (Enterprise) also need `full`: an `on_demand` edge refuses them with 403 `personal_keys_unavailable`. See the edge gateways guide, "Full credential sync" |
| `EDGE_CREDENTIAL_SYNC_MAX_AGE` | duration | `24h` | With `full`: how long the synced list is trusted without a successful sync; past it the edge validates on demand. With `full` and `on_demand`: how long identity provider tokens and SPIFFE IDs are accepted after a control plane last confirmed their bindings; past it they get `503`. Set it to at least twice the heartbeat interval. `0` means no limit |
| `EDGE_ID` | string | auto-generated | Unique identifier for this edge |
| `EDGE_NAMESPACE` | string | `""` | Namespace for configuration filtering |
| `EDGE_RECONNECT_INTERVAL` | duration | `5s` | First reconnection delay; doubles per failed attempt up to 30s (or this value, if longer). With `CONTROL_ENDPOINTS`, an attempt is one pass over the list |
| `EDGE_HEARTBEAT_INTERVAL` | duration | `30s` | Heartbeat frequency to control |
| `EDGE_SYNC_TIMEOUT` | duration | `10s` | How long an edge's first start waits for the control plane's token binding table when token issuers are configured; when it expires the edge serves the table it stored (none: token clients are refused) |

### Edge Authentication Configuration

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `EDGE_AUTH_TOKEN` | string | - | Authentication token |
| `EDGE_TLS_ENABLED` | bool | `false` | Enable TLS for edge connection |
| `EDGE_TLS_CERT_PATH` | string | - | Client certificate path |
| `EDGE_TLS_KEY_PATH` | string | - | Client private key path |
| `EDGE_TLS_CA_PATH` | string | - | CA certificate path (PEM) the control plane's certificate is checked against; unset uses the system roots |
| `EDGE_TLS_SERVER_NAME` | string | - | Name the control plane's certificate is checked against, when it differs from the host of the control endpoint. Unset, each endpoint of `CONTROL_ENDPOINTS` is checked against its own host; set, the name applies to all of them |
| `EDGE_SKIP_TLS_VERIFY` | bool | `false` | Skip verification of the control plane's certificate. Development only: from 2.4.0 the edge refuses to start with it unless `EDGE_ALLOW_INSECURE=true` is also set. Give the edge the CA with `EDGE_TLS_CA_PATH` instead |
| `EDGE_ALLOW_INSECURE` | bool | `false` | Development opt-in for an insecure control link: required with `EDGE_TLS_ENABLED=false` and, from 2.4.0, with `EDGE_SKIP_TLS_VERIFY=true`. Never set it in production |

### Namespace Configuration Examples

```bash
# Global namespace (sees all global configs)
EDGE_NAMESPACE=""

# Production namespace
EDGE_NAMESPACE="production"

# Multi-tenant namespace
EDGE_NAMESPACE="tenant-acme"

# Hierarchical namespace
EDGE_NAMESPACE="acme-production-us-west"
```

### Token Rotation Configuration

The microgateway supports zero-downtime token rotation using dual-token mode:

```bash
# Step 1: Enable dual-token mode on control instance
GRPC_AUTH_TOKEN="current-secure-token"
GRPC_AUTH_TOKEN_NEXT="new-secure-token"
# Control server now accepts both tokens

# Step 2: Update edge instances with new token
EDGE_AUTH_TOKEN="new-secure-token"
# Edges reconnect with new token

# Step 3: Complete rotation (after all edges updated)
GRPC_AUTH_TOKEN="new-secure-token"
# Remove GRPC_AUTH_TOKEN_NEXT
# Control server now only accepts new token
```

**Rotation Benefits:**
- ✅ Zero downtime during token updates
- ✅ Works with hundreds of edge instances
- ✅ Kubernetes-compatible with secrets
- ✅ Automatic rollback if needed

## Security Configuration

### Authentication and Authorization

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `JWT_SECRET` | string | `change-me-in-production` | JWT signing secret |
| `ENCRYPTION_KEY` | string | `change-me-in-production` | Encryption key, exactly 32 characters; must match AI Studio's `MICROGATEWAY_ENCRYPTION_KEY`. Generate with `openssl rand -base64 24` |
| `BCRYPT_COST` | int | `12` | BCrypt hashing cost (4-31) |
| `SESSION_TIMEOUT` | duration | `24h` | Session timeout duration |
| `TOKEN_EXPIRY` | duration | `720h` | API token default expiry |

### Security Headers

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `SECURITY_ENABLE_HSTS` | bool | `true` | Enable HTTP Strict Transport Security |
| `SECURITY_ENABLE_CSP` | bool | `true` | Enable Content Security Policy |
| `SECURITY_ENABLE_CSRF` | bool | `true` | Enable CSRF protection |
| `SECURITY_CORS_ORIGINS` | string | `*` | Allowed CORS origins |

## Observability Configuration

### Logging

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `LOG_LEVEL` | string | `info` | Logging level (`trace`, `debug`, `info`, `warn`, `error`) |
| `LOG_FORMAT` | string | `text` | Log format: `json` (one JSON object per line) or `text` (console). The Docker image and the Compose files set `json` |
| `LOG_OUTPUT` | string | `stdout` | Log output destination |
| `LOG_FILE_PATH` | string | - | Path to log file (if `LOG_OUTPUT=file`) |
| `LOG_MAX_SIZE` | int | `100` | Maximum log file size in MB |
| `LOG_MAX_BACKUPS` | int | `3` | Maximum number of log file backups |
| `LOG_MAX_AGE` | int | `28` | Maximum age of log files in days |

### Metrics

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `METRICS_ENABLED` | bool | `true` | Enable Prometheus metrics |
| `METRICS_PATH` | string | `/metrics` | Metrics endpoint path |
| `METRICS_PORT` | int | `8080` | Metrics server port (0 = same as main) |
| `METRICS_NAMESPACE` | string | `microgateway` | Metrics namespace |

### Tracing

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `TRACING_ENABLED` | bool | `false` | Enable distributed tracing |
| `TRACING_ENDPOINT` | string | - | Jaeger/OTLP endpoint |
| `TRACING_SERVICE_NAME` | string | `microgateway` | Service name for tracing |
| `TRACING_SAMPLE_RATE` | float | `0.1` | Trace sampling rate (0.0-1.0) |

## Performance Configuration

### Caching

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `CACHE_ENABLED` | bool | `true` | Enable response caching |
| `CACHE_MAX_SIZE` | int | `1000` | Maximum cache entries |
| `CACHE_TTL` | duration | `1h` | Cache time-to-live |
| `CACHE_CLEANUP_INTERVAL` | duration | `10m` | Cache cleanup interval |
| `CACHE_PERSIST_TO_DB` | bool | `false` | Persist cache to database |

### Analytics

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `ANALYTICS_ENABLED` | bool | `true` | Enable analytics collection |
| `ANALYTICS_BUFFER_SIZE` | int | `1000` | Analytics buffer size |
| `ANALYTICS_FLUSH_INTERVAL` | duration | `10s` | Analytics flush interval |
| `ANALYTICS_RETENTION_DAYS` | int | `7` with the analytics pulse, else `90` | Days of analytics rows kept on the gateway. Expired rows are deleted in chunks of 5,000: every 10 minutes, and every 250 ms while a backlog remains. An edge whose analytics pulse sends every row to the control plane keeps 7 days by default |
| `ANALYTICS_REALTIME` | bool | `false` | Enable real-time analytics |
| `ANALYTICS_STORE_REQUESTS` | bool | `false` | Store request bodies on analytics events. The pulse can only forward bodies stored here, so this also gates `include_request_response_data` |
| `ANALYTICS_STORE_RESPONSES` | bool | `false` | Store response bodies on analytics events (same pulse rule as requests) |
| `ANALYTICS_MAX_BODY_SIZE` | int | `4096` | Maximum stored body size in bytes; `0` stores none |
| `ANALYTICS_WRITER_QUEUE_SIZE` | int | `50000` | Analytics rows waiting to be written. When the queue is full, rows are dropped and counted in `microgateway_analytics_writer_events_dropped_total`. The analytics pulse and budget accounting are unaffected |
| `ANALYTICS_WRITER_BATCH_SIZE` | int | `500` | Rows written per transaction |
| `ANALYTICS_WRITER_FLUSH_INTERVAL` | duration | `100ms` | Longest a row, or recorded budget usage, waits before it is written |

### Connection Management

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `HTTP_MAX_IDLE_CONNS` | int | `100` | Maximum idle HTTP connections |
| `HTTP_MAX_IDLE_CONNS_PER_HOST` | int | `10` | Maximum idle connections per host |
| `HTTP_IDLE_CONN_TIMEOUT` | duration | `90s` | Idle connection timeout |
| `HTTP_KEEPALIVE_TIMEOUT` | duration | `30s` | Keep-alive timeout |

## Advanced Configuration

### Plugin Configuration

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `PLUGINS_CONFIG_PATH` | string | - | Path to plugin configuration file |
| `PLUGINS_CONFIG_SERVICE_URL` | string | - | Plugin config service URL |
| `PLUGINS_CONFIG_SERVICE_TOKEN` | string | - | Plugin config service token |
| `PLUGINS_CONFIG_POLL_INTERVAL` | duration | `30s` | Plugin config poll interval |

### Feature Flags

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `FEATURE_ASYNC_PROCESSING` | bool | `true` | Enable async request processing |
| `FEATURE_RESPONSE_STREAMING` | bool | `true` | Enable response streaming |
| `FEATURE_REQUEST_VALIDATION` | bool | `true` | Enable request validation |
| `FEATURE_CIRCUIT_BREAKER` | bool | `false` | Enable circuit breaker |

### Development Configuration

| Variable | Type | Default | Description |
|----------|------|---------|-------------|
| `DEV_MODE` | bool | `false` | Enable development mode |
| `DEBUG_ENDPOINTS` | bool | `false` | Enable debug endpoints |
| `PROFILE_ENABLED` | bool | `false` | Enable profiling endpoints |
| `RELOAD_CONFIG` | bool | `false` | Enable config hot reload |

## Configuration Files

### Environment File (.env)

```bash
# .env file example
GATEWAY_MODE=control
DATABASE_TYPE=postgres
DATABASE_DSN=postgres://mgw:password@localhost:5432/microgateway
GRPC_PORT=50051
GRPC_AUTH_TOKEN=secure-token-here
LOG_LEVEL=info
LOG_FORMAT=json
```

### YAML Configuration (Optional)

```yaml
# microgateway.yaml
server:
  port: 8080
  host: "0.0.0.0"
  tls:
    enabled: false

database:
  type: postgres
  dsn: postgres://mgw:password@localhost:5432/microgateway
  max_open_conns: 25
  max_idle_conns: 10

hub_spoke:
  mode: control
  grpc:
    port: 50051
    auth_token: secure-token

logging:
  level: info
  format: json
```

## Configuration Validation

### Required Variables by Mode

**Standalone Mode:**
- `DATABASE_DSN` (if not using default SQLite)

**Control Mode:**
- `DATABASE_DSN`
- `GRPC_AUTH_TOKEN` (recommended)

**Edge Mode:**
- `CONTROL_ENDPOINT` or `CONTROL_ENDPOINTS` (one of them is required)
- `EDGE_ID` (recommended)
- `EDGE_AUTH_TOKEN` (if control requires)

### Configuration Validation Commands

```bash
# Validate configuration
./microgateway -validate-config

# Check specific configuration section
./microgateway -validate-config -section=database

# Dry-run with configuration
./microgateway -dry-run
```

### Common Configuration Patterns

**Development Environment:**
```bash
GATEWAY_MODE=standalone
DATABASE_TYPE=sqlite
DATABASE_DSN="file:./dev.db"
LOG_LEVEL=debug
DEV_MODE=true
```

**Production Control Instance:**
```bash
GATEWAY_MODE=control
DATABASE_TYPE=postgres
DATABASE_DSN="postgres://mgw:${DB_PASSWORD}@postgres:5432/microgateway"
GRPC_TLS_ENABLED=true
GRPC_TLS_CERT_PATH=/etc/certs/server.crt
GRPC_TLS_KEY_PATH=/etc/certs/server.key
GRPC_AUTH_TOKEN=${GRPC_AUTH_TOKEN}
LOG_LEVEL=info
LOG_FORMAT=json
METRICS_ENABLED=true
```

**Production Edge Instance:**
```bash
GATEWAY_MODE=edge
CONTROL_ENDPOINT=control.internal:50051
EDGE_NAMESPACE=production
EDGE_TLS_ENABLED=true
EDGE_AUTH_TOKEN=${EDGE_AUTH_TOKEN}
LOG_LEVEL=info
LOG_FORMAT=json
CACHE_ENABLED=true
```

## Configuration Security

### Sensitive Variables

These variables should be stored securely and not committed to version control:

- `DATABASE_DSN` (contains password)
- `GRPC_AUTH_TOKEN`
- `EDGE_AUTH_TOKEN`
- `JWT_SECRET`
- `ENCRYPTION_KEY`
- API keys in LLM configurations

### Best Practices

1. **Use environment variables** for sensitive data
2. **Use secret management systems** (Kubernetes Secrets, AWS Secrets Manager)
3. **Rotate credentials regularly**
4. **Use strong, unique tokens**
5. **Enable TLS in production**
6. **Validate configuration before deployment**

### Example Secret Management

```bash
# Kubernetes Secrets
kubectl create secret generic microgateway-secrets \
  --from-literal=database-dsn="postgres://..." \
  --from-literal=grpc-auth-token="secure-token" \
  --from-literal=jwt-secret="jwt-secret"

# Docker Secrets
echo "secure-token" | docker secret create grpc_auth_token -

# AWS Secrets Manager
aws secretsmanager create-secret \
  --name microgateway/grpc-token \
  --secret-string "secure-token"
```

This configuration reference provides complete documentation for all microgateway settings. For deployment-specific examples, see the [Deployment Guide](./hub-spoke-deployment.md).