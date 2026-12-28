# Environment Variables Reference

Complete reference for all microgateway environment variables organized by functional area.

## Server Configuration

### HTTP Server Settings
| Variable | Default | Description |
|----------|---------|-------------|
| `PORT` | 8080 | HTTP server port |
| `HOST` | 0.0.0.0 | Server bind address |
| `READ_TIMEOUT` | 300s | How long a client may take to send its request. It does not cut off streams |
| `WRITE_TIMEOUT` | 300s | How long the gateway may take to send a response. On the LLM routes only the time spent sending to the client counts, not the wait for the vendor: a stream has this long for each piece it sends, a whole answer has it in all. There, `0` means 10 minutes, not unlimited. See [Time limits](../../../docs/site/docs/proxy.md#time-limits) |
| `IDLE_TIMEOUT` | 120s | HTTP idle timeout |
| `SHUTDOWN_TIMEOUT` | 30s | Graceful shutdown timeout |

### TLS Configuration
| Variable | Default | Description |
|----------|---------|-------------|
| `TLS_ENABLED` | false | Enable HTTPS |
| `TLS_CERT_PATH` | - | Path to TLS certificate file |
| `TLS_KEY_PATH` | - | Path to TLS private key file |

## Database Configuration

### Connection Settings
| Variable | Default | Description |
|----------|---------|-------------|
| `DATABASE_TYPE` | sqlite | Database type: sqlite or postgres |
| `DATABASE_DSN` | file:./data/microgateway.db | Database connection string |
| `DB_AUTO_MIGRATE` | true | Run migrations automatically on startup |
| `DB_LOG_LEVEL` | warn | Database logging level |

### Connection Pool Settings
| Variable | Default | Description |
|----------|---------|-------------|
| `DB_MAX_OPEN_CONNS` | 25 | Maximum open database connections |
| `DB_MAX_IDLE_CONNS` | 25 | Maximum idle database connections |
| `DB_CONN_MAX_LIFETIME` | 5m | Maximum connection lifetime (PostgreSQL only: SQLite connections are never recycled, since reopening them together only discarded their page caches) |

## Security Configuration

### Authentication and Encryption
| Variable | Default | Description |
|----------|---------|-------------|
| `JWT_SECRET` | change-me-in-production | No effect: tokens are random values, not JWTs. When it is not set, the gateway prints a warning at startup |
| `ENCRYPTION_KEY` | change-me-in-production | AES encryption key, exactly 32 characters; must match AI Studio's `MICROGATEWAY_ENCRYPTION_KEY`. Generate with `openssl rand -base64 24` |
| `BCRYPT_COST` | 10 | No effect on hashes. A value outside 4-31 stops the gateway from starting |
| `TOKEN_LENGTH` | 32 | Accepted, but has no effect. Tokens are 32 random bytes |
| `SESSION_TIMEOUT` | 24h | Accepted, but has no effect |

### Access Control
| Variable | Default | Description |
|----------|---------|-------------|
| `ENABLE_IP_WHITELIST` | false | Accepted, but has no effect: no request is checked against the allowed IPs of an App |

## Cache Configuration

### In-Memory Caching
| Variable | Default | Description |
|----------|---------|-------------|
| `CACHE_ENABLED` | true | Accepted, but has no effect |
| `CACHE_MAX_SIZE` | 1000 | Accepted, but has no effect. A value of 0 or less stops the gateway from starting |
| `CACHE_TTL` | 1h | Accepted, but has no effect |
| `CACHE_CLEANUP_INTERVAL` | 10m | Accepted, but has no effect |
| `CACHE_PERSIST_TO_DB` | false | Accepted, but has no effect |

## Gateway Configuration

### Request Processing
| Variable | Default | Description |
|----------|---------|-------------|
| `GATEWAY_TIMEOUT` | 5m | How long an LLM call that is not streamed may take. Streams have their own limits, below |
| `GATEWAY_STREAM_IDLE_TIMEOUT` | 5m | Ends a stream when the vendor has sent nothing for this long, also before its first byte. Must be more than 0 and not above `GATEWAY_STREAM_MAX_DURATION` |
| `GATEWAY_STREAM_MAX_DURATION` | 30m | Ends a stream that is still running after this long, all failover attempts together. Must be more than 0. To set it below 5 minutes, lower `GATEWAY_STREAM_IDLE_TIMEOUT` too, or the gateway does not start. See [Time limits](../../../docs/site/docs/proxy.md#time-limits) |
| `PROXY_MAX_REQUEST_BODY_BYTES` | 67108864 (64 MiB) | Largest request body, in bytes (a plain number). A larger one is refused with `413`. Some routes have lower limits of their own. See [Request limits](../../../docs/site/docs/proxy.md#request-limits-and-client-headers) |
| `GATEWAY_MAX_RESPONSE_SIZE` | 52428800 (50 MiB) | Most of one answer the gateway keeps in memory, in bytes (a plain number), counted after decompression. Larger answers still reach the client, unless the gateway has to hold them whole. See [Large answers](../../../docs/site/docs/proxy.md#large-answers) |
| `OVERLOAD_SHEDDING_ENABLED` | true | Refuse new proxy requests with `503` + `Retry-After: 1` (OpenAI-shaped error, code `overloaded`) while the gateway is overloaded, instead of risking an out-of-memory kill. Management, health, metrics and plugin endpoints are never refused |
| `OVERLOAD_MEMORY_LIMIT` | auto | Memory limit shedding is judged against (`2GiB`, `1536MiB`, bytes). Unset: `GOMEMLIMIT`, else the container's cgroup limit; with neither, only `MAX_INFLIGHT_REQUESTS` applies |
| `OVERLOAD_MEMORY_THRESHOLD` | 0.85 | Fraction of the limit at which shedding starts (Go heap goal + goroutine stacks); it stops 5 points below |
| `MAX_INFLIGHT_REQUESTS` | 0 | Optional cap on concurrent proxy requests (0 = none). Size it for long streaming calls, which each hold a slot for their whole duration |
| `GOGC` | adaptive, 100–400 (gateway default) | Go garbage-collector target. Unset, the gateway adapts it every second so the heap goal is about the live heap plus 256 MB: 400 for a small live heap (REST traffic), tapering towards 100 as it grows (thousands of streams in flight). At Go's default of 100 the small heap made the collector run ~20 times a second under load, costing ~1,000 req/s of capacity on 4 vCPU and causing p99 spikes; a fixed 400 doubled memory under heavy streaming. Set it to override (a fixed value is not adapted) |
| `GOMEMLIMIT` | 90% of the memory limit | Go soft memory limit. Unset and a memory limit known (`OVERLOAD_MEMORY_LIMIT` or the container's): the gateway sets 90% of it, so the larger heap never outgrows the container. Set it to override |

### Unified Endpoint
| Variable | Default | Description |
|----------|---------|-------------|
| `GATEWAY_UNIFIED_ROUTER_PATH` | /v1 | Base path of the unified OpenAI-compatible endpoint (`{base}/chat/completions`, `{base}/completions`, `{base}/models`); move it when embedding in a host that owns `/v1` |
| `GATEWAY_UNIFIED_ROUTER_DISABLED` | false | Remove the unified endpoint entirely; per-route endpoints (`/ai/`, `/llm/`, `/anthropic/`) are unaffected |

### Features
| Variable | Default | Description |
|----------|---------|-------------|
| `GATEWAY_ENABLE_FILTERS` | true | Accepted, but has no effect: filters always run |
| `GATEWAY_ENABLE_ANALYTICS` | true | Accepted, but has no effect. Use `ANALYTICS_ENABLED` |

### Identity
| Variable | Default | Description |
|----------|---------|-------------|
| `GATEWAY_ON_BEHALF_OF_HINT` | ignore | What happens to an `X-Tyk-User-Id` header that names a user the caller may not name: `ignore` (served, the name recorded as declared) or `reject` (`403`, code `on_behalf_of_not_permitted`). Any other value stops the start. Set the same value on every Microgateway |

## Analytics Configuration

### Data Collection
| Variable | Default | Description |
|----------|---------|-------------|
| `ANALYTICS_ENABLED` | true | Enable analytics collection |
| `ANALYTICS_BUFFER_SIZE` | 1000 | Analytics buffer size before flush |
| `ANALYTICS_FLUSH_INTERVAL` | 10s | Automatic buffer flush interval |
| `ANALYTICS_RETENTION_DAYS` | 7 with the analytics pulse, else 90 | Days to retain analytics data on the gateway; expired rows are deleted in chunks every 10 minutes, and every 250 ms while a backlog remains |
| `ANALYTICS_REALTIME` | false | Accepted, but has no effect |
| `ANALYTICS_STORE_REQUESTS` | false | Store request bodies on analytics events |
| `ANALYTICS_STORE_RESPONSES` | false | Store response bodies on analytics events |
| `ANALYTICS_MAX_BODY_SIZE` | 4096 | Maximum stored body size in bytes; `0` stores none |
| `ANALYTICS_WRITER_QUEUE_SIZE` | 50000 | Analytics rows waiting to be written; rows beyond it are dropped and counted |
| `ANALYTICS_WRITER_BATCH_SIZE` | 500 | Rows written per transaction |
| `ANALYTICS_WRITER_FLUSH_INTERVAL` | 100ms | Longest a row, or recorded budget usage, waits before it is written |

## Logging Configuration

### Log Settings
| Variable | Default | Description |
|----------|---------|-------------|
| `LOG_LEVEL` | info | Logging level: debug, info, warn, error |
| `LOG_FORMAT` | text | Log format: `json` (one JSON object per line) or `text` (console). The Docker image and the Compose files set `json` |

The gateway writes its log to stdout only.

## Monitoring Configuration

### Metrics and Observability
| Variable | Default | Description |
|----------|---------|-------------|
| `ENABLE_METRICS` | true | Enable Prometheus metrics |
| `METRICS_PATH` | /metrics | Prometheus metrics endpoint path |
| `ENABLE_TRACING` | false | Enable distributed tracing |
| `TRACING_ENDPOINT` | - | OpenTelemetry tracing endpoint |
| `ENABLE_PROFILING` | false | Serve Go pprof endpoints (`/debug/pprof/`, with mutex and block sampling) on `PROFILING_ADDR` |
| `PROFILING_ADDR` | 127.0.0.1:6060 | Listener for the pprof endpoints; bind wider only on a trusted network |

## Hub-and-Spoke Configuration

### Gateway Mode
| Variable | Default | Description |
|----------|---------|-------------|
| `GATEWAY_MODE` | standalone | Gateway mode: standalone, control (deprecated), edge |

> **Deprecated:** control mode (`GATEWAY_MODE=control`) is deprecated and will be removed in a future release. AI Studio is the supported control plane: run edge gateways (`GATEWAY_MODE=edge`) against AI Studio. A microgateway started in control mode logs a deprecation warning. In Enterprise builds it serves only the default namespace (`""`, `global` or `default`) and refuses edges in any other namespace, because AI Studio licenses namespaces.

### Control Mode Settings
| Variable | Default | Description |
|----------|---------|-------------|
| `GRPC_PORT` | 50051 | gRPC server port |
| `GRPC_HOST` | 0.0.0.0 | gRPC server bind address |
| `GRPC_TLS_ENABLED` | false | Enable gRPC TLS |
| `GRPC_TLS_CERT_PATH` | - | gRPC TLS certificate path |
| `GRPC_TLS_KEY_PATH` | - | gRPC TLS key path |
| `GRPC_AUTH_TOKEN` | - | gRPC authentication token |

### Edge Mode Settings
| Variable | Default | Description |
|----------|---------|-------------|
| `CONTROL_ENDPOINT` | - | Control instance gRPC endpoint |
| `CONTROL_ENDPOINTS` | - | Ordered, comma-separated list of control planes (`host:port`), the edge's own site first. The edge connects to the first that accepts it and moves to the next when its connection fails. Use this or `CONTROL_ENDPOINT`, not both |
| `EDGE_CONTROL_FAILBACK_INTERVAL` | 0 (off) | With `CONTROL_ENDPOINTS`: how often an edge that is not on its first endpoint tries to return to it |
| `EDGE_START_FROM_LAST_KNOWN_GOOD` | false | Let an edge that finds no control plane at start-up serve the configuration snapshot it last applied (stored encrypted in its database) instead of exiting. It then serves what it last knew: something removed or revoked on the control plane since keeps working until the edge reconnects. Needs a database that survives the restart |
| `EDGE_STARTUP_CONTROL_TIMEOUT` | 30s | With `EDGE_START_FROM_LAST_KNOWN_GOOD`: how long the edge keeps trying its control endpoints at start-up before it uses the stored snapshot |
| `EDGE_LAST_KNOWN_GOOD_MAX_AGE` | 72h | With `EDGE_START_FROM_LAST_KNOWN_GOOD`: the longest the edge may have been without a control plane (since its last accepted registration or acknowledged heartbeat) and still start from the stored snapshot; past it the edge exits. `0` means no limit |
| `EDGE_CREDENTIAL_SYNC` | on_demand | How the edge learns App keys. `on_demand`: it asks the control plane about a key it has not seen and caches the answer. `full` (Enterprise): it keeps the hashed list of every App key of its namespace in its database, synced on every registration and heartbeat, and validates from it, so keys work while no control plane answers. A Community edge given `full` validates on demand. Any other value stops start-up |
| `EDGE_CREDENTIAL_SYNC_MAX_AGE` | 24h | With `EDGE_CREDENTIAL_SYNC=full`: how long the synced list is trusted after the last successful sync; past it the edge validates on demand until a sync succeeds. With `full` and `on_demand`: how long identity provider tokens and SPIFFE IDs are accepted after a control plane last confirmed their bindings; past it they get `503`. Set it to at least twice the heartbeat interval. `0` means no limit |
| `EDGE_ID` | - | Unique edge instance identifier |
| `EDGE_NAMESPACE` | - | Edge namespace for configuration filtering |
| `EDGE_AUTH_TOKEN` | - | Authentication token for control connection |
| `EDGE_RECONNECT_INTERVAL` | 5s | First reconnection delay; doubles up to 30s. With `CONTROL_ENDPOINTS` it applies once per pass over the list, after every endpoint has failed |
| `EDGE_HEARTBEAT_INTERVAL` | 30s | Heartbeat interval |
| `EDGE_SYNC_TIMEOUT` | 10s | How long an edge's first start waits for the control plane's token binding table when token issuers are configured; when it expires the edge serves the table it stored (none: token clients are refused) |

### Edge TLS Settings
| Variable | Default | Description |
|----------|---------|-------------|
| `EDGE_TLS_ENABLED` | true | Enable TLS for control connection |
| `EDGE_TLS_CERT_PATH` | - | Client certificate path |
| `EDGE_TLS_KEY_PATH` | - | Client key path |
| `EDGE_TLS_CA_PATH` | - | CA certificate path (PEM) the control plane's certificate is checked against; unset uses the system roots |
| `EDGE_TLS_SERVER_NAME` | - | Name the control plane's certificate is checked against, when it differs from the host of the control endpoint. Unset, each endpoint of `CONTROL_ENDPOINTS` is checked against its own host; set, the name applies to all of them |
| `EDGE_SKIP_TLS_VERIFY` | false | Skip verification of the control plane's certificate. Development only: from 2.4.0 the edge refuses to start with it unless `EDGE_ALLOW_INSECURE=true` is also set. Give the edge the CA with `EDGE_TLS_CA_PATH` instead |
| `EDGE_ALLOW_INSECURE` | false | Development opt-in for an insecure control link: required with `EDGE_TLS_ENABLED=false` and, from 2.4.0, with `EDGE_SKIP_TLS_VERIFY=true`. Never set it in production |

## Plugin Configuration

### Plugin System
| Variable | Default | Description |
|----------|---------|-------------|
| `PLUGINS_CONFIG_PATH` | - | Plugin configuration file path |

### Plugin Sources and Signatures (OCI)
| Variable | Default | Description |
|----------|---------|-------------|
| `OCI_PLUGINS_REQUIRE_SIGNATURE` | true | Refuse OCI plugins without a valid signature. Enterprise Edition only: Community Edition does not verify signatures |
| `OCI_PLUGINS_PUBKEY_<n>` | - | Your own signing key, by content. `OCI_PLUGINS_PUBKEY_FILE_<name>` takes the path of a file |
| `OCI_PLUGINS_ALLOWED_REGISTRIES` | - | Comma-separated registries OCI plugins may come from. Not set: all are allowed |

## Configuration Examples

### Development Environment
```bash
# Development configuration
PORT=8080
DATABASE_TYPE=sqlite
DATABASE_DSN=file:./data/microgateway.db
ENCRYPTION_KEY=<exactly-32-characters>
LOG_LEVEL=debug
LOG_FORMAT=text
```

### Production Environment
```bash
# Production configuration
PORT=8080
HOST=0.0.0.0
TLS_ENABLED=true
TLS_CERT_PATH=/etc/ssl/certs/microgateway.crt
TLS_KEY_PATH=/etc/ssl/private/microgateway.key

DATABASE_TYPE=postgres
DATABASE_DSN=postgres://mgw_user:${DB_PASSWORD}@postgres:5432/microgateway?sslmode=require
DB_MAX_OPEN_CONNS=50
DB_AUTO_MIGRATE=true

ENCRYPTION_KEY=${ENCRYPTION_KEY}

ANALYTICS_ENABLED=true
ANALYTICS_BUFFER_SIZE=2000
ANALYTICS_RETENTION_DAYS=365

LOG_LEVEL=info
LOG_FORMAT=json
ENABLE_METRICS=true
```

### Hub-and-Spoke Control Instance
```bash
# Control instance configuration
GATEWAY_MODE=control
GRPC_PORT=50051
GRPC_AUTH_TOKEN=${GRPC_AUTH_TOKEN}
DATABASE_TYPE=postgres
DATABASE_DSN=postgres://control:${DB_PASSWORD}@postgres:5432/control_db?sslmode=require
```

### Hub-and-Spoke Edge Instance
```bash
# Edge instance configuration
GATEWAY_MODE=edge
CONTROL_ENDPOINT=control.company.com:50051
EDGE_ID=edge-${REGION}-${INSTANCE}
EDGE_NAMESPACE=${TENANT_NAMESPACE}
EDGE_AUTH_TOKEN=${GRPC_AUTH_TOKEN}
EDGE_RECONNECT_INTERVAL=5s
```

## Configuration Validation

### Required Variables
These variables must be set for production:
```bash
# Security (required)
# On an edge: the value of AI Studio's MICROGATEWAY_ENCRYPTION_KEY
ENCRYPTION_KEY=<exactly-32-characters>

# Hub-and-Spoke Security (required for hub-spoke deployments)
GRPC_AUTH_TOKEN=secure-random-token

# Plugin Security (optional). Both apply only to plugins created through this
# Microgateway's management API and have no effect on an edge. The allowlist
# only logs a warning.
PLUGIN_COMMAND_ALLOWLIST=/usr/bin,/usr/local/bin,python,docker
PLUGIN_BLOCK_INTERNAL_URLS=true

# Database (production)
DATABASE_TYPE=postgres
DATABASE_DSN=postgres://user:pass@host:port/db
```

### Security Validation
```bash
# Security configuration warnings
Warning: Using default JWT secret. Change this in production!
Warning: Using default encryption key. Change this in production!

# NEW: Plugin security warnings
⚠️  PLUGIN SECURITY WARNING: Plugin command uses absolute path outside standard directories
⚠️  PLUGIN SECURITY WARNING: Plugin command may target internal network address
ℹ️  PLUGIN INFO: No PLUGIN_COMMAND_ALLOWLIST configured

# Configuration validation
./microgateway --validate-config
```

## Environment-Specific Configuration

### Development Overrides
```bash
# Development-specific settings
LOG_LEVEL=debug
LOG_FORMAT=text
DB_AUTO_MIGRATE=true
ENABLE_PROFILING=true
```

### Production Hardening
```bash
# Production security settings
TLS_ENABLED=true
```

### High-Performance Settings
```bash
# High-performance configuration
DB_MAX_OPEN_CONNS=50
DB_MAX_IDLE_CONNS=50
ANALYTICS_BUFFER_SIZE=5000
ANALYTICS_FLUSH_INTERVAL=5s
```

## Configuration Sources

### Environment File (.env)
```bash
# Create .env file
PORT=8080
DATABASE_TYPE=postgres
DATABASE_DSN=postgres://user:password@localhost:5432/microgateway
ENCRYPTION_KEY=<exactly-32-characters>
LOG_LEVEL=info
```

### Docker Environment
```yaml
# docker-compose.yml
services:
  microgateway:
    environment:
      DATABASE_TYPE: postgres
      DATABASE_DSN: postgres://gateway:gateway123@postgres:5432/microgateway?sslmode=disable
      ENCRYPTION_KEY: ${ENCRYPTION_KEY}
      LOG_LEVEL: info
      ANALYTICS_ENABLED: "true"
```

### Kubernetes ConfigMap
```yaml
# ConfigMap for non-sensitive configuration
apiVersion: v1
kind: ConfigMap
metadata:
  name: microgateway-config
data:
  LOG_LEVEL: "info"
  ANALYTICS_ENABLED: "true"
  GATEWAY_TIMEOUT: "5m"

---
# Secret for sensitive configuration
apiVersion: v1
kind: Secret
metadata:
  name: microgateway-secrets
type: Opaque
stringData:
  ENCRYPTION_KEY: "<exactly-32-characters>"
  DATABASE_DSN: "postgres://user:pass@postgres:5432/microgateway"
```

## Configuration Patterns

### Environment-Based Configuration
```bash
# Use environment-specific files
.env.development
.env.staging  
.env.production

# Load based on environment
ENV_FILE=.env.${NODE_ENV:-development}
```

### Template-Based Configuration
```bash
# Configuration template with variable substitution
# .env.template
PORT=${PORT:-8080}
DATABASE_DSN=postgres://${DB_USER}:${DB_PASS}@${DB_HOST}:${DB_PORT}/${DB_NAME}
ENCRYPTION_KEY=${ENCRYPTION_KEY}
LOG_LEVEL=${LOG_LEVEL:-info}

# Generate actual configuration
envsubst < .env.template > .env
```

### Secret Management Integration
```bash
# Vault integration
export ENCRYPTION_KEY=$(vault kv get -field=encryption_key secret/microgateway)
export DATABASE_DSN=$(vault kv get -field=database_dsn secret/microgateway)

# AWS Secrets Manager
export ENCRYPTION_KEY=$(aws secretsmanager get-secret-value \
  --secret-id microgateway/encryption-key \
  --query SecretString --output text)
```

## Troubleshooting Configuration

### Common Configuration Errors
```bash
# Invalid duration format
Error: GATEWAY_TIMEOUT must be a valid duration (e.g., '30s', '1m')

# Invalid database type
Error: unsupported database type: mysql

# Missing TLS files
Error: TLS enabled but cert/key paths not provided

# Weak security configuration
Warning: Using default encryption key. Change this in production!
```

### Configuration Validation
```bash
# Test configuration without starting service
./microgateway --test-config

# Validate specific settings
./microgateway --validate-env

# Check configuration loading
LOG_LEVEL=debug ./microgateway | grep "configuration loaded"
```

### Environment Variable Debugging
```bash
# Show all microgateway environment variables
env | grep -E "(PORT|DATABASE|ENCRYPTION|LOG|ANALYTICS|GATEWAY|GRPC|EDGE)" | sort

# Test environment variable expansion
echo $DATABASE_DSN
echo $ENCRYPTION_KEY
```

## Configuration Best Practices

### Security
- Always change default secrets in production
- Use strong, randomly generated keys
- Enable TLS for production deployments
- Store secrets in external secret management systems
- Regular rotation of security credentials

### Performance
- Tune database connection pools for your workload
- Configure analytics buffers for your request volume
- Monitor configuration impact on performance

### Monitoring
- Enable metrics collection for observability
- Configure appropriate log levels
- Set up health and readiness checks
- Monitor configuration changes in production

### Deployment
- Use environment-specific configuration files
- Validate configuration before deployment
- Test configuration changes in staging first
- Maintain configuration documentation and change logs

---

Environment variables provide flexible configuration for all microgateway features. For database-specific settings, see [Database Configuration](database.md). For security settings, see [Security Configuration](security.md).
