---
title: "Observability"
weight: 8
---

# Observability

The AI Gateway exports Prometheus metrics following the
[OpenTelemetry GenAI semantic conventions](https://opentelemetry.io/docs/specs/semconv/gen-ai/)
and OpenTelemetry distributed traces. Both work identically in the embedded
gateway inside AI Studio and in the standalone Microgateway, because they share
one proxy implementation.

> This is about the **gateway data path**. Anonymised product usage statistics
> are a separate system — see [Telemetry](./telemetry.md) — and per-app cost
> reporting in the dashboard comes from [Analytics](./analytics.md), which reads
> the database rather than these metrics.

## Enabling the metrics endpoint

`/metrics` is **secure by default**. Unless you set an auth token or explicitly
allow unauthenticated access, the route is not registered at all — a Prometheus
target pointed at it will 404 indefinitely.

```bash
ENABLE_METRICS=true
METRICS_PATH=/metrics

# Pick one:
METRICS_ALLOW_UNAUTHENTICATED=true    # in-cluster scraping
METRICS_AUTH_TOKEN=<token>            # requires "Authorization: Bearer <token>"
```

In Helm, this is `microgateway.metrics.*`. The chart will refuse to render a
ServiceMonitor unless one of the two is configured, rather than shipping a
monitor that silently scrapes nothing:

```yaml
microgateway:
  metrics:
    enabled: true
    allowUnauthenticated: true
    serviceMonitor:
      enabled: true
      interval: 30s
```

To scrape with a token instead, leave `allowUnauthenticated: false` and point
`bearerTokenSecret` at a Secret holding a value matching `METRICS_AUTH_TOKEN`:

```yaml
microgateway:
  metrics:
    bearerTokenSecret:
      name: microgateway-metrics
      key: token
```

## What is exported

### GenAI metrics

Labelled with `gen_ai_provider_name`, `gen_ai_request_model`,
`gen_ai_operation_name`, `gen_ai_token_type`, and `error_type` on failures only.

| Metric | Description |
|---|---|
| `gen_ai_server_request_duration_seconds` | End-to-end request latency |
| `gen_ai_server_time_to_first_token_seconds` | Streaming responsiveness |
| `gen_ai_server_time_per_output_token_seconds` | Streaming throughput |
| `gen_ai_client_token_usage` | Input and output tokens per request |
| `gen_ai_client_operation_duration_seconds` | Tool execution duration |

The two streaming metrics are emitted for streaming requests only — a
non-streaming request records duration and tokens but no first-token or
per-token latency.

Vendors are reported under their registered convention values, so dashboards
built against other gateways line up:

| Configured vendor | Reported as |
|---|---|
| `bedrock` | `aws.bedrock` |
| `vertex` | `gcp.vertex_ai` |
| `google_ai` | `gcp.gemini` |
| `openai`, `anthropic`, `ollama`, `huggingface` | unchanged |

Token types follow the conventions' `input` / `output`. Prompt-cache reads and
writes have no convention value and appear as `cache_read` / `cache_write`.

### Governance metrics

These describe policy rather than inference, have no counterpart in the
conventions, and keep their own names:

| Metric | Labels | Description |
|---|---|---|
| `aistudio_llm_requests_total` | `app_id`, `vendor`, `model`, `status_code` | Proxied requests |
| `aistudio_llm_cost_total` | `vendor`, `model`, `app_id` | Cumulative cost |
| `aistudio_llm_inflight_requests` | `vendor` | Requests in flight |
| `aistudio_policy_blocks_total` | `rule_name`, `block_type` | Blocked requests. `block_type` is `budget` (spend limit), `rate_limit` (a [rate limit](rate-limiting.md) rule, Microgateways), `firewall` (request filter) or `filter` (response or tool filter) |
| `aistudio_compliance_events_total` | `event_type`, `severity`, `filter_name` | Raised by filter scripts |
| `aistudio_tool_calls_total` | `tool_name`, `app_id` | Tool / MCP invocations |
| `aistudio_decision_questions_total` | `vendor`, `model`, `outcome` | Questions put to [decision models](./decision-models.md); `outcome` is `answered` or `refused` |
| `aistudio_native_requests_total` | `vendor`, `operation`, `status_code` | [Native API operations](./proxy.md#message-batches-and-other-native-api-operations) such as `anthropic.message_batches.create` |
| `aistudio_native_request_duration_seconds` | `vendor`, `operation`, `status_code` | Native API operation latency (histogram; results downloads can run for minutes) |
| `aistudio_native_results_bytes_total` | `vendor`, `operation` | Bytes of batch results files streamed to clients |
| `aistudio_native_reconcile_outcomes_total` | `vendor`, `resource_type`, `outcome` | Batches the background reconciler looked at; `outcome` is `accounted`, `settled`, `not_ended`, `unaccountable`, `lost` or `failed` |
| `aistudio_db_write_retries_total` | `outcome` | Database statements tried again during a failover; `outcome` of the wait is `succeeded`, `gave_up` (answered `503`), `cancelled` or `failed` |
| `aistudio_db_write_hold_seconds` | `outcome` | Time a statement waited for a writable database (histogram) |
| `aistudio_db_writes_held` | | Statements waiting for a writable database now (at most 512) |
| `aistudio_db_unavailable_responses_total` | | Admin API `500`s answered as `503 database_unavailable` because the database was unavailable while the request ran |
| `aistudio_guardrail_latency_seconds` | `provider`, `outcome`, `action`, `segment_kind` | [Guardrail](./guardrails.md#compliance-events-and-metrics) provider call latency (histogram) |
| `aistudio_guardrail_errors_total` | `provider`, `fail_mode` | Guardrail provider failures and how they were handled |
| `aistudio_guardrail_segments_total` | `provider`, `segment_kind`, `result` | Request segments a guardrail screened: `scanned`, `cached` or `unscanned` |
| `aistudio_guardrail_cache_total` | `provider`, `outcome` | Guardrail verdict cache lookups (`hit`, `miss`) |
| `aistudio_guardrail_calls_abandoned_total` | `provider` | Guardrail provider calls given up on after their timeout because the provider did not return |
| `aistudio_guardrail_templates_total` | `provider`, `result` | Messages tried against an App's trusted prompt templates: `hit`, `miss`, `mimicry`, `over_cap`, `backstop_only` |
| `aistudio_guardrail_template_exempt_share` | `provider` | Histogram of the share of a matched message left unscored by its template |

### Database metrics

With PostgreSQL, each replica reports what its database can do, from the
same check every 5 seconds that `/ready` answers from (see
[Readiness during a failover](./configuration.md#postgres-with-a-standby-failover)). With SQLite neither
series is reported.

| Metric | Labels | Description |
|---|---|---|
| `aistudio_db_writable` | none | Gauge: 1 while this replica's database takes writes, 0 while it is read-only or unreachable |
| `aistudio_db_failovers_total` | none | Times this replica saw the writable server change (another node, or a promotion behind the same address) since it started |

For what else to watch in a two-site deployment (edges' control endpoints,
last-known-good, replication) see
[Monitoring](./deployment-active-active.md#monitoring) on the Active-Active page.

Alert on `aistudio_db_writable == 0` lasting longer than your failover
manager's promotion time: a replica that stays on a read-only or unreachable
database fails every write. `/ready` (`"database"` in its body),
`/ready?require=write` and the cluster status
(`GET /api/v1/cluster/status`, which warns while the database is read-only)
say the same.

### Migrating existing dashboards

Three metrics were renamed to their convention equivalents. The old names are
still emitted by default, so nothing breaks on upgrade:

| Old | New |
|---|---|
| `aistudio_llm_request_duration_seconds` | `gen_ai_server_request_duration_seconds` |
| `aistudio_llm_tokens_total` | `gen_ai_client_token_usage` |
| `aistudio_tool_execution_duration_seconds` | `gen_ai_client_operation_duration_seconds` |

Note the token metric changed shape as well as name: the conventions define it as
a histogram, so use `gen_ai_client_token_usage_sum` where you previously used the
counter. Once your dashboards are migrated, set `METRICS_LEGACY_NAMES=false`
(`microgateway.metrics.legacyNames: false`) to stop emitting the old series.

> The GenAI conventions are still marked *Development* upstream, not Stable.
> These names may shift in future releases; that is why the legacy series is kept
> available rather than removed outright.

## Example queries

```promql
# P95 latency by model
histogram_quantile(0.95,
  sum by (le, gen_ai_request_model) (rate(gen_ai_server_request_duration_seconds_bucket[5m])))

# P95 time to first token — the number users actually feel
histogram_quantile(0.95,
  sum by (le) (rate(gen_ai_server_time_to_first_token_seconds_bucket[5m])))

# Output tokens per second by provider
sum by (gen_ai_provider_name) (
  rate(gen_ai_client_token_usage_sum{gen_ai_token_type="output"}[5m]))

# Error rate
sum(rate(gen_ai_server_request_duration_seconds_count{error_type!=""}[5m]))
  / sum(rate(gen_ai_server_request_duration_seconds_count[5m]))

# Spend per hour by app
sum by (app_id) (rate(aistudio_llm_cost_total[1h]))

# Share of requests refused by policy
sum(rate(aistudio_policy_blocks_total[5m])) / sum(rate(aistudio_llm_requests_total[5m]))
```

## Tracing

Span export is disabled by default. To enable it:

```bash
ENABLE_TRACING=true
TRACING_ENDPOINT=otel-collector.observability:4317
```

A bare `host:port` is dialled without TLS; give an `https://` URL to use TLS.
In Helm:

```yaml
microgateway:
  tracing:
    enabled: true
    endpoint: "otel-collector.observability:4317"
```

Each proxy hop produces one span named `{operation} {model}` (for example
`chat gpt-4o`), carrying the same `gen_ai.*` attributes as the metrics, with the
status set to error and `http.response.status_code` recorded on failures.

### Trace propagation

The gateway **joins the caller's trace** rather than starting a new one: an
inbound `traceparent` is extracted and the upstream request carries it onward. A
request therefore stays on a single trace from your ingress, through Tyk, to the
model server.

This works **whether or not tracing is enabled**. The W3C propagator is installed
unconditionally, so enabling tracing changes whether the gateway *records* spans,
not whether it *propagates* them. If you already trace either side of the
gateway, you get an unbroken trace without turning anything on here.

## Per-request gateway timing (Server-Timing)

To see how much of a single request's latency the gateway itself added, set
`GATEWAY_SERVER_TIMING=true` on the Microgateway (or on Studio for its embedded
gateway). LLM responses then carry a standard `Server-Timing` header, which
browser developer tools and most HTTP clients display:

```text
Server-Timing: gw-pre;dur=0.812, upstream-ttfb;dur=287.340, elapsed;dur=288.402, conn;desc="reused"
```

Streaming responses also carry a `Server-Timing` trailer after the last chunk,
with the complete breakdown:

| Metric | Meaning |
|---|---|
| `gw-pre` | Request received to upstream request sent (authentication, policy, request handling) |
| `upstream-ttfb` | Upstream request sent to upstream response headers |
| `upstream` | Upstream request sent to upstream body fully read |
| `gw` | All gateway time outside the upstream call: `total - upstream` |
| `gw-ttfb` | The gateway's share of time to the first body byte |
| `total` | Request received to response complete (trailer only) |
| `elapsed` | Request received to response headers written (header only) |
| `conn` | `reused` or `new`: whether the upstream connection came from the pool |

For the OpenAI-compatible endpoints (`/ai/...` and the unified `/v1` endpoint),
`upstream` is the vendor call itself, not the gateway's internal second hop, so
`gw-pre` includes that hop.

The header is off by default: it reveals internal timing to every client. Turn
it on for benchmarking or diagnosis. The benchmark suite in
`benchmarks/gateway/` uses it to split gateway overhead from vendor latency on
every request.

## Kubernetes

The Helm chart ships the pieces needed for a standard monitoring stack:

```yaml
microgateway:
  metrics:
    enabled: true
    allowUnauthenticated: true
    serviceMonitor:
      enabled: true
      interval: 30s
      labels:
        release: kube-prometheus-stack   # match your Prometheus selector
  tracing:
    enabled: true
    endpoint: "otel-collector.observability:4317"
```

When running more than one replica, each pod registers with the control plane
under its own edge identity derived from the pod name, so metrics and analytics
are attributed per replica. See
[Kubernetes / Helm Deployment](./deployment-helm-k8s.md).

## See also

- [Active-Active (Two Sites)](./deployment-active-active.md#monitoring) — what to watch in a two-site deployment
- [Kubernetes / Helm Deployment](./deployment-helm-k8s.md)
- [Running Alongside the Kubernetes Inference Gateway](./deployment-kubernetes-inference-gateway.md)
- [Analytics](./analytics.md) — dashboard reporting, sourced from the database
- [Telemetry](./telemetry.md) — anonymised product usage statistics
