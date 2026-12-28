# Monitoring Configuration

The microgateway provides comprehensive monitoring capabilities including Prometheus metrics, health checks, and observability features.

## Overview

Monitoring configuration features:
- **Prometheus Metrics**: Standard metrics for monitoring systems
- **Health Checks**: Kubernetes-ready health and readiness probes
- **Structured Logging**: JSON-formatted logs for log aggregation
- **Distributed Tracing**: OpenTelemetry integration for request tracing
- **Performance Profiling**: Go pprof endpoints for performance analysis

## Prometheus Metrics

### Metrics Configuration
```bash
# Enable Prometheus metrics. The endpoint is secure by default: unless a token
# is set or unauthenticated access is explicitly allowed, the route is not
# registered at all.
ENABLE_METRICS=true
METRICS_PATH=/metrics
METRICS_AUTH_TOKEN=            # requires "Authorization: Bearer <token>"
METRICS_ALLOW_UNAUTHENTICATED=false   # set true for in-cluster scraping

# Emit the pre-conventions aistudio_* series alongside the gen_ai.* ones.
# Set to false once dashboards have migrated.
METRICS_LEGACY_NAMES=true
```

Metrics are served on the main HTTP port (`PORT`, default 8080). There is no
separate metrics listener, and no namespace/subsystem configuration — metric
names are fixed.

### Available Metrics

```bash
curl -s http://localhost:8080/metrics
```

#### OpenTelemetry GenAI metrics

These follow the [OpenTelemetry GenAI semantic conventions](https://opentelemetry.io/docs/specs/semconv/gen-ai/).
Attributes are `gen_ai_provider_name`, `gen_ai_request_model`,
`gen_ai_operation_name`, `gen_ai_token_type`, and `error_type` on failures.

| Metric | Type | Description |
|---|---|---|
| `gen_ai_server_request_duration_seconds` | histogram | End-to-end request latency |
| `gen_ai_server_time_to_first_token_seconds` | histogram | Streaming: time to the first chunk |
| `gen_ai_server_time_per_output_token_seconds` | histogram | Streaming: mean inter-token latency |
| `gen_ai_client_token_usage` | histogram | Tokens per request, by `gen_ai_token_type` |
| `gen_ai_client_operation_duration_seconds` | histogram | Tool execution duration |

> The GenAI conventions are still marked *Development* upstream, not Stable, so
> these names may change.

#### AI Studio metrics

These have no counterpart in the conventions and keep their own names.

| Metric | Type | Labels | Description |
|---|---|---|---|
| `aistudio_llm_requests_total` | counter | `app_id`, `vendor`, `model`, `status_code` | Proxied LLM requests |
| `aistudio_llm_cost_total` | counter | `vendor`, `model`, `app_id` | Cumulative cost |
| `aistudio_llm_inflight_requests` | gauge | `vendor` | Requests currently in flight |
| `aistudio_policy_blocks_total` | counter | `rule_name`, `block_type` | Requests blocked by budget, firewall or filter |
| `aistudio_compliance_events_total` | counter | `event_type`, `severity`, `filter_name` | Events raised by filter scripts |
| `aistudio_tool_calls_total` | counter | `tool_name`, `app_id` | Tool / MCP invocations |

#### Legacy metrics

Emitted alongside the GenAI ones while `METRICS_LEGACY_NAMES=true` (the default),
and removed from the output when it is `false`:

| Legacy metric | Replaced by |
|---|---|
| `aistudio_llm_request_duration_seconds` | `gen_ai_server_request_duration_seconds` |
| `aistudio_llm_tokens_total` | `gen_ai_client_token_usage` |
| `aistudio_tool_execution_duration_seconds` | `gen_ai_client_operation_duration_seconds` |

## Health Checks

### Health Endpoints
```bash
# Basic health check
GET /health
# Returns: {"status": "ok", "service": "microgateway"}

# Readiness check with dependency validation
GET /ready
# Returns: {"status": "ready", "service": "microgateway"}
```

### Kubernetes Health Checks
```yaml
# Kubernetes probe configuration
livenessProbe:
  httpGet:
    path: /health
    port: 8080
  initialDelaySeconds: 10
  periodSeconds: 10
  timeoutSeconds: 5
  failureThreshold: 3

readinessProbe:
  httpGet:
    path: /ready
    port: 8080
  initialDelaySeconds: 5
  periodSeconds: 5
  timeoutSeconds: 5
  failureThreshold: 3
```

### Custom Health Checks
```bash
# Database health check
# Included in /ready endpoint
# Tests database connectivity and query performance

# Cache health check
# Validates cache functionality and memory usage

# Plugin health check
# Verifies plugin processes are responsive
```

## Logging Configuration

### Structured Logging
```bash
# Logging configuration
LOG_LEVEL=info              # debug, info, warn, error
LOG_FORMAT=json             # json, text (default text)
```

The gateway writes its log to stdout only.

### Log Levels
```bash
# Debug logging (development)
LOG_LEVEL=debug
# Includes: Request/response details, cache operations, database queries

# Info logging (production)
LOG_LEVEL=info
# Includes: Service events, configuration changes, errors

# Warning logging (minimal)
LOG_LEVEL=warn
# Includes: Warnings and errors only

# Error logging (critical only)
LOG_LEVEL=error
# Includes: Errors only
```

### Log Formatting
```bash
# JSON format (production)
LOG_FORMAT=json
# Structured logging for log aggregation systems

# Text format (development)
LOG_FORMAT=text
# Human-readable logging for development

# Example JSON log line (trace_id and span_id appear on lines logged
# for a traced request):
{"level":"error","time":"2026-12-07T05:48:36.089909174Z","trace_id":"4bf92f3577b34da6a3ce929d0e0e4736","span_id":"00f067aa0ba902b7","message":"Upstream URL blocked by SSRF policy: upstream host \"172.20.0.251\" is an internal address — blocked by LLM_UPSTREAM_BLOCK_INTERNAL"}
```

`LOG_FORMAT` defaults to `text`. In `json` mode every line from the Microgateway's logger is one JSON object with `level`, `time` (RFC 3339 with nanoseconds) and `message`, including lines logged while configuration loads and lines from the AI Studio packages it runs, such as the proxy. Some lines from the database, licensing and request error paths still print as plain text.

## Distributed Tracing

### OpenTelemetry Configuration
```bash
# Enable distributed tracing
ENABLE_TRACING=true
TRACING_ENDPOINT=http://otel-collector:4317   # OTLP over gRPC

# Service name and sampling (default: all traces)
OTEL_SERVICE_NAME=microgateway
OTEL_TRACES_SAMPLER=parentbased_traceidratio
OTEL_TRACES_SAMPLER_ARG=0.1                   # About a tenth of the traces
```

For the other `OTEL_*` variables, see [Observability](../../../docs/site/docs/observability.md).

### Trace Context Propagation
```bash
# Trace headers
# - traceparent: W3C trace context
# - tracestate: Vendor-specific trace state
# - X-Request-ID: Custom request correlation
```

## Performance Profiling

### pprof Configuration
```bash
# Enable Go pprof endpoints, served on their own listener (not the API port)
ENABLE_PROFILING=true
PROFILING_ADDR=127.0.0.1:6060   # default; bind wider only on a trusted network

# Available profiling endpoints:
# - /debug/pprof/profile (CPU profile)
# - /debug/pprof/heap (memory profile)
# - /debug/pprof/goroutine (goroutine profile)
# - /debug/pprof/block (blocking profile)
# - /debug/pprof/mutex (mutex profile)
```

### Profiling Usage
```bash
# CPU profiling
go tool pprof http://localhost:6060/debug/pprof/profile?seconds=30

# Memory profiling
go tool pprof http://localhost:6060/debug/pprof/heap

# Goroutine analysis
go tool pprof http://localhost:6060/debug/pprof/goroutine

# Generate profiling report
go tool pprof -http=:8081 http://localhost:6060/debug/pprof/profile

# Where goroutines wait on locks and channels
go tool pprof http://localhost:6060/debug/pprof/mutex
go tool pprof http://localhost:6060/debug/pprof/block
```

## Monitoring Integration

### Prometheus Configuration
```yaml
# prometheus.yml
global:
  scrape_interval: 15s

scrape_configs:
  - job_name: 'microgateway'
    static_configs:
      - targets: ['microgateway:8080']
    scrape_interval: 10s
    metrics_path: /metrics
    scheme: https
    tls_config:
      ca_file: /etc/prometheus/ca.crt
```

### Grafana Dashboards
```json
{
  "dashboard": {
    "title": "Microgateway Monitoring",
    "panels": [
      {
        "title": "Request Rate",
        "targets": [
          {
            "expr": "sum(rate(aistudio_llm_requests_total[5m]))",
            "legendFormat": "{{method}} {{endpoint}}"
          }
        ]
      },
      {
        "title": "Response Latency",
        "targets": [
          {
            "expr": "histogram_quantile(0.95, sum by (le) (rate(gen_ai_server_request_duration_seconds_bucket[5m])))",
            "legendFormat": "95th percentile"
          }
        ]
      },
      {
        "title": "Error Rate",
        "targets": [
          {
            "expr": "sum(rate(aistudio_llm_requests_total{status_code=~\"4..|5..\"}[5m])) / sum(rate(aistudio_llm_requests_total[5m]))",
            "legendFormat": "Error Rate"
          }
        ]
      }
    ]
  }
}
```

### Alertmanager Rules
```yaml
# alerting-rules.yml
groups:
  - name: microgateway
    rules:
      - alert: HighLatency
        expr: histogram_quantile(0.95, sum by (le) (rate(gen_ai_server_request_duration_seconds_bucket[5m]))) > 5
        for: 2m
        labels:
          severity: warning
        annotations:
          summary: "High request latency detected"
          
      - alert: HighErrorRate
        expr: sum(rate(aistudio_llm_requests_total{status_code=~"5.."}[5m])) / sum(rate(aistudio_llm_requests_total[5m])) > 0.05
        for: 1m
        labels:
          severity: critical
        annotations:
          summary: "High error rate detected"
          
      - alert: HighPolicyBlockRate
        expr: sum(rate(aistudio_policy_blocks_total[5m])) / sum(rate(aistudio_llm_requests_total[5m])) > 0.1
        for: 5m
        labels:
          severity: warning
        annotations:
          summary: "More than 10% of requests are being blocked by budget or filter policy"

      - alert: SlowTimeToFirstToken
        expr: histogram_quantile(0.95, sum by (le) (rate(gen_ai_server_time_to_first_token_seconds_bucket[5m]))) > 5
        for: 5m
        labels:
          severity: warning
        annotations:
          summary: "P95 time to first token above 5s"
```

## Log Aggregation

### ELK Stack Integration
```yaml
# Logstash configuration
input {
  file {
    path => "/var/log/microgateway/*.log"
    codec => "json"
    type => "microgateway"
  }
}

filter {
  if [type] == "microgateway" {
    mutate {
      add_tag => ["microgateway", "ai-gateway"]
    }
    
    # Parse request_id for correlation
    if [request_id] {
      mutate {
        add_field => { "trace_id" => "%{request_id}" }
      }
    }
  }
}

output {
  elasticsearch {
    hosts => ["elasticsearch:9200"]
    index => "microgateway-logs-%{+YYYY.MM.dd}"
    template_name => "microgateway"
  }
}
```

### Fluentd Integration
```yaml
# fluent.conf
<source>
  @type tail
  path /var/log/microgateway/*.log
  pos_file /var/log/fluentd/microgateway.log.pos
  tag microgateway.*
  format json
  time_key timestamp
  time_format %Y-%m-%dT%H:%M:%S.%LZ
</source>

<match microgateway.**>
  @type elasticsearch
  host elasticsearch
  port 9200
  index_name microgateway-logs
  type_name _doc
  
  <buffer>
    @type file
    path /var/log/fluentd/microgateway.buffer
    flush_interval 10s
  </buffer>
</match>
```

## Monitoring Dashboards

### Service Overview Dashboard
```bash
# Key service metrics
# - Request rate (requests/second)
# - Response latency (percentiles)
# - Error rate (percentage)
# - Active connections
# - Memory and CPU usage
# - Cache hit ratio

# Example Grafana panel queries:
# Request rate: sum(rate(aistudio_llm_requests_total[5m]))
# P95 latency: histogram_quantile(0.95, sum by (le) (rate(gen_ai_server_request_duration_seconds_bucket[5m])))
# Error rate: sum(rate(aistudio_llm_requests_total{status_code=~"5.."}[5m]))
```

### Business Metrics Dashboard
```bash
# Business intelligence metrics
# - Cost per hour/day/month
# - Token usage trends
# - Application usage patterns
# - LLM provider distribution
# - Geographic usage distribution

# Example queries:
# Cost rate: sum(rate(aistudio_llm_cost_total[1h]))
# Token usage: sum(rate(gen_ai_client_token_usage_sum[5m]))
# App distribution: sum by (app_id) (aistudio_llm_requests_total)
```

### Infrastructure Dashboard
```bash
# Infrastructure metrics
# - Database connection pool usage
# - Cache performance
# - Plugin execution statistics
# - Network connections
# - Disk usage

# Example queries:
# In-flight requests:  sum by (vendor) (aistudio_llm_inflight_requests)
# Policy blocks:       sum by (block_type) (rate(aistudio_policy_blocks_total[5m]))
# Compliance events:   sum by (severity) (rate(aistudio_compliance_events_total[5m]))
# Tool latency (p95):  histogram_quantile(0.95, sum by (le) (rate(gen_ai_client_operation_duration_seconds_bucket[5m])))
#
# Note: there are no database-connection, cache or plugin-execution metrics
# today. Use the /health/detailed endpoint for database and plugin status.
```

## Log Monitoring

### Log Analysis
```bash
# Log analysis queries
# Error analysis
jq 'select(.level == "error")' /var/log/microgateway/microgateway.log

# Performance analysis
jq 'select(.latency_ms > 5000)' /var/log/microgateway/microgateway.log

# Request pattern analysis
jq '.endpoint' /var/log/microgateway/microgateway.log | sort | uniq -c

# Authentication analysis
jq 'select(.message | contains("auth"))' /var/log/microgateway/microgateway.log
```

## Monitoring Security

### Metrics Security
```bash
# Secure metrics endpoint
METRICS_AUTH_TOKEN=${METRICS_AUTH_TOKEN}

# Access metrics securely
curl -H "Authorization: Bearer $METRICS_AUTH_TOKEN" \
  http://localhost:8080/metrics
```

Metrics have no TLS setting of their own. They are served on the main port, so `TLS_ENABLED` applies to them too.

## Monitoring Best Practices

### Metric Collection
- Collect metrics at appropriate intervals (10-60 seconds)
- Use histograms for latency and size measurements
- Use counters for event counting
- Use gauges for current state measurements
- Avoid high-cardinality labels

### Dashboard Design
- Focus on key business and technical metrics
- Use appropriate time ranges for different metrics
- Include both current state and trend information
- Group related metrics together
- Provide drill-down capabilities

### Alerting Strategy
- Set appropriate thresholds based on baseline performance
- Use multiple severity levels (info, warning, critical)
- Implement escalation procedures
- Avoid alert fatigue with proper tuning
- Include actionable information in alert messages

### Log Management
- Use structured logging for better analysis
- Implement log retention policies
- Monitor log volume and storage usage
- Use log sampling for high-volume systems
- Implement log-based alerting for critical errors

## Monitoring Tools Integration

### Prometheus + Grafana
```bash
# Complete monitoring stack
# Prometheus: Metrics collection and storage
# Grafana: Visualization and dashboards
# Alertmanager: Alert routing and notification

# Docker Compose monitoring stack
version: '3.8'
services:
  prometheus:
    image: prom/prometheus
    ports: ["9090:9090"]
    command: ["--config.file=/etc/prometheus/prometheus.yml"]
    
  grafana:
    image: grafana/grafana
    ports: ["3000:3000"]
    environment:
      GF_SECURITY_ADMIN_PASSWORD: admin
      
  alertmanager:
    image: prom/alertmanager
    ports: ["9093:9093"]
```

## Troubleshooting Monitoring

### Metrics Issues
```bash
# Check metrics endpoint
curl http://localhost:8080/metrics

# Validate metric format
curl -s http://localhost:8080/metrics | promtool check metrics

# Debug metrics collection
LOG_LEVEL=debug
```

### Health Check Issues
```bash
# Test health endpoints
curl http://localhost:8080/health
curl http://localhost:8080/ready

# Debug health check failures
LOG_LEVEL=debug
```

### Tracing Issues
```bash
# Check tracing configuration
echo $TRACING_ENDPOINT

# Test trace export
curl -X POST $TRACING_ENDPOINT/api/traces \
  -H "Content-Type: application/json" \
  -d '{"test": "trace"}'

# Debug trace collection
LOG_LEVEL=debug
```

---

Monitoring configuration ensures visibility into microgateway performance and health. For performance optimization, see [Performance Tuning](performance.md). For security monitoring, see [Security Configuration](security.md).
