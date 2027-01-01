---
title: "Observability"
weight: 8
---

# Observability

The AI Gateway exports metrics following the
[OpenTelemetry GenAI semantic conventions](https://opentelemetry.io/docs/specs/semconv/gen-ai/)
and OpenTelemetry distributed traces. Metrics can be scraped by Prometheus,
pushed to an OpenTelemetry collector over OTLP, or both; traces are pushed over
OTLP. Both work identically in the embedded gateway inside AI Studio and in the
standalone Microgateway, because they share one proxy implementation, and both
are configured with the standard `OTEL_*` environment variables (see
[Exporting over OTLP](#exporting-over-otlp)).

> This is about the **gateway data path**. Anonymised product usage statistics
> are a separate system — see [Telemetry](./telemetry.md) — and per-app cost
> reporting in the dashboard comes from [Analytics](./analytics.md), which reads
> the database rather than these metrics.

## Enabling the metrics endpoint

To push metrics to an OpenTelemetry collector instead of (or as well as)
being scraped, see [Exporting over OTLP](#exporting-over-otlp).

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
| `gen_ai_server_time_to_first_token_seconds` | Streaming: from receiving the request to sending the caller the first chunk that carries output |
| `gen_ai_server_time_per_output_token_seconds` | Streaming throughput after the first token |
| `gen_ai_client_inference_time_to_first_chunk_seconds` | Streaming: from sending the request to the provider to receiving its first chunk that carries output |
| `gen_ai_client_inference_duration_seconds` | From sending the request to the provider to the end of its response; `error_type` on failures |
| `gen_ai_client_token_usage` | Input and output tokens per request |
| `gen_ai_client_operation_duration_seconds` | Tool execution duration |

`gen_ai_client_inference_duration_seconds` is recorded for streaming and
non-streaming requests. The other streaming metrics are emitted for
streaming requests only: a non-streaming request records durations and
tokens but no first-token or per-token latency.

#### What counts as the first token

A chunk counts as a token when it carries new output: text, a refusal,
reasoning (including opaque or redacted reasoning), audio, an image, or a
tool call's name or arguments. Start, role-only, usage-only, signature-only,
keep-alive and end events do not count. So the first token is usually
later than the first byte of the stream: a vendor that sends a start event
straight away and the first text a second later reports about a second.

The two sides are measured separately. The caller side
(`gen_ai_server_time_to_first_token_seconds`) is taken when the gateway
writes the chunk to the caller, from when the gateway received the request,
so it includes the gateway's own work and any time a response filter or a
tool-call hold kept the chunk back. The provider side
(`gen_ai_client_inference_time_to_first_chunk_seconds`) is taken when the
chunk arrives from the vendor, from when the gateway sent the request.
On the `/ai/` and `/anthropic/` endpoints and the Bedrock bridge, which
reach the vendor through the gateway itself, the caller side is recorded
once, for the hop that writes to the caller.

Time per output token follows the conventions:
(request duration − time to first token) / (output tokens − 1). It is not
recorded for a stream with fewer than two output tokens.

`gen_ai_request_model` on `gen_ai_server_time_to_first_token_seconds`,
`aistudio_llm_time_to_first_answer_token_seconds`,
`gen_ai_client_inference_time_to_first_chunk_seconds` and
`gen_ai_client_inference_duration_seconds` is the model the gateway asked
the LLM for, after any model router mapping. On
`gen_ai_server_time_per_output_token_seconds` it is the model the vendor
reported, and on `gen_ai_server_request_duration_seconds` it is the LLM's
configured name.

Streaming requests to the vendor do not carry the caller's
`Accept-Encoding`, so the gateway can read the stream as it arrives. A
streaming caller gets an uncompressed stream. Non-streaming requests are
unchanged.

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
| `aistudio_llm_time_to_first_answer_token_seconds` | `gen_ai_provider_name`, `gen_ai_request_model`, `gen_ai_operation_name` | Streaming: like `gen_ai_server_time_to_first_token_seconds`, but to the first chunk of the answer, reasoning left out. The conventions have no reasoning split |
| `aistudio_llm_estimated_usage_total` | `vendor`, `reason` | Exchanges charged from estimated tokens because the vendor's usage never arrived; `reason` is `blocked`, `upstream_error`, `timeout` (a gateway [time limit](./proxy.md#time-limits)), `client_gone`, `too_large` (over the [size limit](./proxy.md#large-answers)) or `no_usage` (the stream ended but reported no usage, such as an OpenAI stream without `stream_options.include_usage`). See [Streams cut short](./budgeting.md#streams-cut-short) |
| `aistudio_llm_unpriced_usage_total` | `vendor`, `llm` | Exchanges with tokens recorded at zero cost because the model has no price; `llm` is the LLM's name. See [Models without a price](./budgeting.md#models-without-a-price) |
| `aistudio_policy_blocks_total` | `rule_name`, `block_type` | Blocked requests. `block_type` is `budget` (spend limit), `rate_limit` (a [rate limit](rate-limiting.md) rule, Microgateways), `firewall` (request filter) or `filter` (response or tool filter) |
| `aistudio_compliance_events_total` | `event_type`, `severity`, `filter_name` | Raised by filter scripts |
| `aistudio_tool_calls_total` | `tool_name`, `app_id` | Tool / MCP invocations |
| `aistudio_agent_tokens_total` | `agent_type`, `request_class`, `vendor`, `type` | Tokens of calls with a known agent type. See [Agent token metric](#agent-token-metric) |
| `aistudio_agent_sessions_not_recorded_total` | | [Coding sessions](./coding-agents.md#coding-sessions) that could not be stored. The usage of their calls is recorded |
| `aistudio_agent_headers_invalid_total` | `agent_type`, `header` | Session headers of a recognized coding agent that were malformed and ignored, and unusable [`X-Tyk-Vcs-*` headers](./coding-agent-repository-cost.md#send-the-repository) of any client |
| `aistudio_agent_types_not_listed_total` | | Unknown agent types left out of the [catalog](./coding-agents.md#agent-types) because the discovered list was full |
| `aistudio_agent_type_calls_dropped_total` | | Calls not counted in the agent type catalog because too many different types came at once. Their usage is recorded |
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

#### Agent token metric

`aistudio_agent_tokens_total` counts the tokens of calls with an agent type, from [any source](./coding-agents.md#which-agent-type-wins), so the type is not always verified:

- `agent_type` is `claude_code`, `codex`, `opencode`, `goose` or `generic`. Every other type, such as a registered support bot, is `other`.
- `request_class` is `main`, `subagent`, `compaction`, `auxiliary` or `unknown`.
- `type` is `prompt`, `completion`, `cache_read` or `cache_write`.

It has no App or model label. For tokens per model, use `gen_ai_client_token_usage`; for cost per agent type, use [analytics](./analytics.md). Calls made by a guardrail judge are not counted. Apart from `aistudio_agent_headers_invalid_total`, no other metric has agent labels.

The OpenTelemetry SDK keeps 2,000 series per metric and puts the rest in one overflow series. This metric has at most 120 series per vendor, so 16 vendors always fit.

### Context ledger metrics

These describe the [context ledger](./context-ledger.md) (Enterprise). The Microgateways export the first group, AI Studio the second.

| Metric | Labels | Description |
|---|---|---|
| `aistudio_ledger_calls_total` | `outcome` | Coding agent calls handed to the ledger: `recorded`, `not_covered`, `too_large`, `queue_full`, `sink_full` or `error`. `not_delivered` counts recorded calls that were given up before AI Studio had them |
| `aistudio_ledger_classifier_blocks_total` | `outcome` | Blocks the ledger's classifier model could be asked about, by what became of them |
| `aistudio_ledger_classifier_call_duration_seconds` | `outcome` | Calls to the classifier model (histogram): `answered`, `timeout` or `error` |
| `aistudio_ledger_classifier_cost_total` | `currency` | Estimated cost of these calls, in units of the currency. `aistudio_llm_cost_total` includes it |
| `aistudio_ledger_classifier_queue_depth` | | Calls to the classifier model that wait |

| Metric | Labels | Description |
|---|---|---|
| `aistudio_ledger_rollup_lag_seconds` | | Age of the oldest change that is not in the ledger's figures yet. A few minutes are normal. Only the leading replica reports it, the others report 0 |
| `aistudio_ledger_sessions_over_limit_total` | | Sessions too large to be broken down in full |
| `aistudio_ledger_sessions_given_up_total` | | Sessions whose figures could not be calculated before their detailed records expired |
| `aistudio_ledger_rule_failures_total` | `rule`, `reason` | Insight rules that failed or took too long. Their insights are missing for that session. If the insights could not be saved, the rule is `all` and the reason `store` |
| `aistudio_ledger_calls_unarchived_total` | | Calls that arrived after their day was archived, so they are not in the archive |
| `aistudio_partitions_created_total`, `aistudio_partitions_dropped_total` | `table` | Partitions of the ledger's tables that AI Studio created and dropped (PostgreSQL) |
| `aistudio_partition_failures_total` | `table`, `step` | Failed steps of that upkeep: `inspect`, `create`, `retention`, `pre_drop` or `drop`. Each is tried again after 10 minutes |

### Retention metrics

These describe how AI Studio [deletes old records](./data-retention.md). Only the leading replica reports them. `dataset` is `llm_chat_records`, `proxy_logs` or `compliance_events`.

| Metric | Labels | Description |
|---|---|---|
| `aistudio_retention_rows_removed_total` | `dataset`, `method` | Deleted records. `method` is `batch`, or `late` for chat records that arrived after their day was added up |
| `aistudio_retention_run_seconds` | `dataset`, `method`, `outcome` | Duration of the runs that had something to do (histogram). `outcome` is `done`, `stopped` or `failed` |
| `aistudio_retention_failures_total` | `dataset` | Failed runs. Each is tried again within ten minutes. With the dataset `all`, nothing was deleted at all: the whole pass failed, or a clock may be wrong. A wait because of the clock counts once |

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

`gen_ai_server_time_to_first_token_seconds` used to be taken at the first
read of the vendor's stream, which was often a start or role event. It is
now taken at the first chunk that carries output, as
[described above](#what-counts-as-the-first-token), so its values read
higher than before for the same traffic. Its `gen_ai_request_model` is now
the model the gateway asked the LLM for (after any model router mapping),
not the LLM's configured name. `gen_ai_server_time_per_output_token_seconds`
values change too: they are now measured from the caller's first output
chunk, and divided by output tokens − 1 as the conventions define. Check
alert thresholds on both after the upgrade. For the old first-byte view, use
`aistudio.upstream.time_to_first_byte` on the vendor call span.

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

# P95 time to first chunk at the provider, by model (gateway time left out)
histogram_quantile(0.95,
  sum by (le, gen_ai_request_model) (rate(gen_ai_client_inference_time_to_first_chunk_seconds_bucket[5m])))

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

## Exporting over OTLP

AI Studio and the Microgateway export traces and metrics to any
OpenTelemetry collector or OTLP backend, configured with the standard
[OpenTelemetry environment variables](https://opentelemetry.io/docs/specs/otel/configuration/sdk-environment-variables/).
Export is off by default. Each plane reads its own environment, so you can
send Studio and your edge gateways to different places.

::: warning The generic endpoint turns on traces AND metrics
Setting `OTEL_EXPORTER_OTLP_ENDPOINT` turns on **both** signals, as in every
OpenTelemetry SDK. If you set it for traces only, metrics are pushed to the
same collector too. To export one signal, use its own endpoint variable, or
switch the other off with `OTEL_TRACES_EXPORTER=none` /
`OTEL_METRICS_EXPORTER=none`.
:::

| You set | Traces | Metrics |
|---|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | on | **on** |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | on | off |
| `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` | off | on |
| `ENABLE_TRACING=true` + `TRACING_ENDPOINT` (legacy) | on | off |
| `OTEL_TRACES_EXPORTER=none` | off | unchanged |
| `OTEL_METRICS_EXPORTER=none` | unchanged | off |
| `OTEL_SDK_DISABLED=true` | off | off |

A signal-specific endpoint wins over the generic one for its signal.

### Quick start

Traces and metrics to one collector over gRPC:

```bash
OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector.observability:4317
```

The same over OTLP/HTTP. With the generic endpoint, each signal's path
(`/v1/traces`, `/v1/metrics`) is appended for you:

```bash
OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector.observability:4318
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
```

Traces only (metrics stay on the Prometheus endpoint):

```bash
OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=http://otel-collector.observability:4317
```

Metrics pushed from an edge gateway that no Prometheus scrapes:

```bash
OTEL_EXPORTER_OTLP_METRICS_ENDPOINT=http://otel-collector.observability:4318/v1/metrics
OTEL_EXPORTER_OTLP_METRICS_PROTOCOL=http/protobuf
ENABLE_METRICS=false        # no /metrics route; push continues
```

A signal-specific URL is used exactly as given, so over OTLP/HTTP it must
include the path (`/v1/traces` or `/v1/metrics`).

### Configuration reference

| Variable | Default | Purpose |
|---|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | — | Collector for traces **and** metrics. Must be an `http://` or `https://` URL |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | — | Collector for traces only (full URL) |
| `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` | — | Collector for metrics only (full URL) |
| `OTEL_EXPORTER_OTLP_PROTOCOL`, `OTEL_EXPORTER_OTLP_[TRACES_\|METRICS_]PROTOCOL` | `grpc` | `grpc` or `http/protobuf`. Other values (such as `http/json`) are refused and that signal stays off |
| `OTEL_EXPORTER_OTLP_[TRACES_\|METRICS_]HEADERS` | — | Headers as `key=value` pairs, comma separated, values percent-encoded. Credential headers need TLS (see below) |
| `OTEL_EXPORTER_OTLP_[TRACES_\|METRICS_]INSECURE`, `..._CERTIFICATE`, `..._CLIENT_CERTIFICATE`, `..._CLIENT_KEY`, `..._TIMEOUT`, `..._COMPRESSION` | SDK defaults | Read by the OpenTelemetry SDK |
| `OTEL_TRACES_EXPORTER` | `otlp` | `none` turns trace export off |
| `OTEL_METRICS_EXPORTER` | `otlp` | `none` turns metrics push off |
| `OTEL_SDK_DISABLED` | `false` | `true` turns all OTLP export off |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | parent-based, always on | For example `parentbased_traceidratio` and `0.1` keep about a tenth of the traces that start at the gateway, and always follow an inbound `traceparent`'s sampled flag |
| `OTEL_METRIC_EXPORT_INTERVAL` | `60000` | Metrics push interval in milliseconds |
| `OTEL_SERVICE_NAME`, `OTEL_RESOURCE_ATTRIBUTES` | — | Override or extend the [resource](#resource-attributes) |
| `TYK_OTEL_ALLOW_INSECURE_CREDENTIALS` | `false` | Let credential headers go over cleartext (logged as a warning) |
| `ENABLE_METRICS` | `true` | Serve the Prometheus `/metrics` endpoint. Studio also reads `METRICS_ENABLED`, which wins if both are set. Push does not depend on it |
| `ENABLE_TRACING`, `TRACING_ENDPOINT` | `false`, — | Legacy trace export (see below) |

On Studio, these may be set in the process environment or in the file passed
with `-env`; a variable already set in the process environment wins.

**Endpoints must be URLs.** An `OTEL_EXPORTER_OTLP_*ENDPOINT` without a scheme
(`otel-collector:4317`) is refused at startup with an error naming the
variable (for example
`Tracing disabled: OTEL_EXPORTER_OTLP_ENDPOINT must be an http:// or https:// URL`),
and that signal stays off. Use `http://` for a collector without TLS and
`https://` for one with TLS. Credentials in an endpoint URL are refused too.

**Credentials never go in clear.** Credential headers in
`OTEL_EXPORTER_OTLP_*HEADERS` (`Authorization`, API keys, tokens and similar)
are refused over an `http://` endpoint or with
`OTEL_EXPORTER_OTLP_INSECURE=true`, unless
`TYK_OTEL_ALLOW_INSECURE_CREDENTIALS=true`. Errors and warnings name the
variable, never a value.

**Configuration errors never stop the process.** An invalid setting is logged
at startup (`Tracing disabled: ...`, `OTLP metrics push disabled: ...`), and
the node runs without that signal.

### Legacy `ENABLE_TRACING` and `TRACING_ENDPOINT`

The settings from earlier releases keep working unchanged:

```bash
ENABLE_TRACING=true
TRACING_ENDPOINT=otel-collector.observability:4317
```

- `TRACING_ENDPOINT` is always OTLP over **gRPC**, whatever
  `OTEL_EXPORTER_OTLP_PROTOCOL` says. A bare `host:port` is dialled without
  TLS; an `https://` URL uses TLS.
- They export traces only. For OTLP metrics, add
  `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT`.
- An `OTEL_EXPORTER_OTLP_ENDPOINT` or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` wins:
  `TRACING_ENDPOINT` is then ignored, with an info line
  (`an OTEL_EXPORTER_OTLP_[TRACES_]ENDPOINT is set, so TRACING_ENDPOINT is ignored`).
- `OTEL_TRACES_EXPORTER=none` and `OTEL_SDK_DISABLED=true` switch the legacy
  export off as well.

### Resource attributes

Every span and pushed metric carries the resource of the node that exported
it:

| Attribute | Studio | Microgateway |
|---|---|---|
| `service.name` | `tyk-ai-studio` | `tyk-microgateway` |
| `service.version` | release version | release version |
| `service.instance.id` | the Studio node ID | the edge ID (`EDGE_ID`; left out on a standalone gateway) |
| `tyk.edition` | `ce` or `ent` | `ce` or `ent` |
| `tyk.plane` | `control` | `edge` |

To split dashboards by plane, filter on `tyk.plane`; to tell nodes apart, use
`service.instance.id`. `OTEL_SERVICE_NAME` and `OTEL_RESOURCE_ATTRIBUTES`
override or extend these, for example
`OTEL_RESOURCE_ATTRIBUTES=deployment.environment.name=prod,cloud.region=eu-west-1`.

### What is pushed

OTLP push sends the same core metric set as `/metrics`: the `aistudio_*`
series, the GenAI instruments (as their OpenTelemetry names, such as
`gen_ai.server.request.duration`), the legacy-name series while
`METRICS_LEGACY_NAMES=true`, and the agent tracing metrics. Push and scrape
read the same aggregation, so they agree.

These stay **Prometheus only**: the Go runtime and process collectors
(`go_*`, `process_*`) and the Microgateway's own `microgateway_*` collectors
(database pools, SQLite size, control link, config source). Scrape `/metrics`
as well if you need them.

### When the collector is unavailable

Export never blocks or fails a request. A collector that cannot be reached
costs a warning in the log, and the gateway keeps serving:

- Failed span and metric exports are logged as warnings (`tracing: OTLP span
  export failed` and `metrics: OTLP metrics export failed`), at most once a
  minute for each, with `failed_exports`, the count of failures since the last
  warning. A final count is logged on shutdown.
- Other OpenTelemetry errors, such as a full span queue, are logged the same
  way, at most once a minute with an `otel_errors` count.
- These lines go through the node's configured logger, in its format and
  level, not through Go's standard log.
- Credentials are removed before logging: the user and password, query string
  and fragment of any URL, the values of `OTEL_EXPORTER_OTLP_*_HEADERS`, and
  credential-looking values such as `Authorization: Bearer ...`.

If you embed AI Studio and pass your own `TracerProvider` or `MeterProvider`,
the OpenTelemetry error handler stays yours. Passing only a `Logger` keeps AI
Studio's handler, which then logs through your logger.

On graceful shutdown the last metrics interval and the pending spans are
flushed, each bounded by 5 seconds, so a stopping node with an unreachable
collector takes up to about 10 seconds longer to exit.

### Enterprise: agent tracing exporters file

In the Enterprise Edition, [Agent Call Tracing](./agent-tracing.md#opentelemetry-export)
has its own exporters file (`AGENT_TRACING_EXPORTERS_FILE`) with presets for
OTLP backends. It is separate from the `OTEL_*` variables and from each
other:

- The `OTEL_*` variables configure the gateway's own spans and core metrics.
  The exporters file configures the agent traces (and, with
  `signals: [metrics]`, the agent metrics).
- An exporters file entry with `signals: [metrics]` and `core_metrics: true`
  receives Studio's whole core metric set as well. **Do not** also point
  `OTEL_EXPORTER_OTLP_[METRICS_]ENDPOINT` at the same collector: both push, and
  it receives every metric twice. Use one or the other. Edge gateways push
  their core metrics through the `OTEL_*` variables only.
- While agent-trace export is running, a gateway call is described once, by
  the assembled agent trace: the gateway's live hop and phase spans are not
  exported. An edge that sets `AGENT_TRACING_KEEP_LIVE_SPAN=true` exports its
  live spans to its own `OTEL_*` collector, linked to the agent trace. See
  [Agent Call Tracing](./agent-tracing.md).

### Examples

**Arize AX** (traces only, over OTLP/HTTP with header authentication):

```bash
OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=https://otlp.arize.com/v1/traces
OTEL_EXPORTER_OTLP_TRACES_PROTOCOL=http/protobuf
OTEL_EXPORTER_OTLP_TRACES_HEADERS=space_id=<your-space-id>,api_key=<your-api-key>
OTEL_RESOURCE_ATTRIBUTES=openinference.project.name=tyk-ai-gateway
```

The traces-specific endpoint keeps metrics off: with the generic
`OTEL_EXPORTER_OTLP_ENDPOINT`, metrics would be pushed to Arize too.
`openinference.project.name` names the Arize project the traces are filed
under.

**Grafana Cloud** (traces and metrics, OTLP/HTTP with Basic authentication):

```bash
OTEL_EXPORTER_OTLP_ENDPOINT=https://otlp-gateway-<zone>.grafana.net/otlp
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
OTEL_EXPORTER_OTLP_HEADERS=Authorization=Basic%20<base64 of instance-id:token>
```

Header values are percent-encoded: write the space after `Basic` as `%20`.

**Honeycomb** (traces):

```bash
OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=https://api.honeycomb.io/v1/traces
OTEL_EXPORTER_OTLP_TRACES_PROTOCOL=http/protobuf
OTEL_EXPORTER_OTLP_TRACES_HEADERS=x-honeycomb-team=<your-api-key>
```

Keep keys out of plain configuration: set these variables from a secret (for
example a Kubernetes Secret through `extraEnv`, see [Kubernetes](#kubernetes)).

### Trying it locally

The development stack has an opt-in collector: `make dev-otel` starts it and
creates `dev/.env.otel` with the `OTEL_*` lines for both planes;
`make dev-otel-dump` prints what it received. See `dev/README.md`.

## Tracing

Each request that reaches an LLM produces one trace on the gateway that served
it. Spans carry metadata only (model, provider, token counts, timings, status,
policy outcome), never prompt or response content.

### Span tree

One request, with the span names you will see in your backend:

```text
chat gpt-4o                       SERVER    hop span: the whole request on this gateway
├── aistudio.auth                 INTERNAL  credential check
│   ├── aistudio.plugin.pre_auth  INTERNAL  plugin hook points (every Microgateway request)
│   ├── aistudio.plugin.post_auth INTERNAL
│   └── microgateway.ConfigurationSyncService/ValidateToken  CLIENT  edge only, on a token cache miss
│       └── microgateway.ConfigurationSyncService/ValidateToken  SERVER  on AI Studio (hub)
├── aistudio.filters              INTERNAL  request filters and guardrails
├── aistudio.translate            INTERNAL  /ai/ and /anthropic/ endpoints only
├── chat gpt-4o                   CLIENT    the vendor call
└── aistudio.analyze              INTERNAL  response analysis (usage, cost, logging)
```

- **Hop span** (`SERVER`): named `{operation} {model}` (for example
  `chat gpt-4o`), with the same `gen_ai.*` attributes as the metrics. Its
  status is Error, with `http.response.status_code`, for a response >= 400. A
  request that never reaches an LLM handler (refused by authentication, not
  found) keeps the name `aistudio.request`; a failed authentication shows as
  `aistudio.request` with an `aistudio.auth` child whose `error.type` is
  `unauthenticated` or `forbidden`.
- **Identity** goes on the hop span: `tyk.identity.*` attributes for the subject,
  agent, assurance level and, when the request was refused for its identity,
  the reason. See [Identity in traces](./agent-identity.md#identity-in-traces).
  For coding agents, see [Coding agents on spans](#coding-agents-on-spans).
- **Vendor call** (`CLIENT`): `gen_ai.provider.name`, `gen_ai.request.model`,
  `server.address`, `server.port`, `http.response.status_code` and
  `aistudio.upstream.time_to_first_byte` (seconds). For a stream it covers the
  whole upstream read. With failover there is one per attempt.
- **Why a stream ended** is on the span as `aistudio.stream.end`: `completed`,
  `idle_limit`, `max_duration`, `timeout` (another gateway limit), `max_size`
  (over the [size limit](./proxy.md#large-answers)), `vendor_broke` or
  `client_left`. The HTTP status can't say it, because the
  client may already have received a 200. A stream that was cut off is also
  logged, with the reason in the `stream_end` field.
- **`aistudio.analyze`**: `gen_ai.usage.input_tokens` and
  `gen_ai.usage.output_tokens`, plus `gen_ai.response.model` when the vendor's
  response named a model (streams and Bedrock Converse get none). A request no
  vendor answered (a blocked request) gets none of them. It runs after the
  response is sent, so it may end after the hop span.
- **Plugin hook spans** (`aistudio.plugin.pre_auth`, `aistudio.plugin.post_auth`)
  appear wherever authentication hooks are installed: on every Microgateway
  request, and on AI Studio only when an embedding host adds hooks.
- **Policy blocks** are not errors on the phase span that blocked: it carries
  `aistudio.outcome=blocked` and `aistudio.block.reason` (the filter or hook
  that blocked), and its status stays unset. The hop span carries
  `aistudio.outcome=blocked` and `aistudio.block.reason` too (`budget`,
  `request_filter`, `response_filter`, `rate_limit`, `pre_auth` or
  `post_auth`), but keeps its usual status rule: Error for a response >= 400.
  A blocked request has no vendor call span.
- **Hub RPCs:** the only call from an edge to AI Studio made while serving a
  request is the token validation on a cache miss, and it joins the request's
  trace, so an edge request and its hub lookup appear as one trace. Background
  RPCs (registration, configuration sync, analytics) start their own traces.
  The long-lived configuration stream is not traced.

### Coding agents on spans

The hop span of a call from a [recognized coding agent](./coding-agents.md) also has these attributes. The client reports them itself, and nothing verifies them. An attribute is left out when its value is unknown or malformed.

| Attribute | Value |
|---|---|
| `gen_ai.conversation.id` | The client's session ID |
| `tyk.session.parent_external_id` | The client's ID of the session that started this one |
| `tyk.turn.id` | The ID of the user's prompt that the call belongs to |
| `tyk.subagent.id` | The sub-agent within the session |
| `tyk.request.class` | `main`, `subagent`, `compaction` or `auxiliary` |
| `tyk.session.autonomy` | `interactive` or `autonomous` |

The agent type and version are in `tyk.identity.agent_type.*`. `gen_ai.conversation.id` is also set for other clients that send `X-Tyk-Session-Id`.

If a client [names the repository it works on](./coding-agent-repository-cost.md), its span also has these, whether or not it is a recognized coding agent:

| Attribute | Value |
|---|---|
| `vcs.repository.url.full` | The repository's address, [without user name and password](./coding-agent-repository-cost.md#how-addresses-are-stored) |
| `vcs.ref.head.revision` | The revision, if the client named one |

If you also export [agent traces](./agent-tracing.md#opentelemetry-export), some IDs differ between the two:

| Case | Live span | Agent trace | How to join them |
|---|---|---|---|
| OpenCode v2 sub-agent | The sub-agent's own session | The root session | The trace's ID is the live span's `tyk.session.parent_external_id`. We have not checked this for a sub-agent of a sub-agent |
| A coding agent that also sends `X-Tyk-Session-Id` | The agent's own session ID | The header's value | Not possible from the live span |
| Codex sub-agent | `tyk.turn.id` is the user's prompt | The sub-agent's own turn | Not possible by turn |

`tyk.session.id` in the agent trace export is AI Studio's own number for the session, not the client's ID.

### Trace propagation

The gateway **joins the caller's trace** rather than starting a new one: an
inbound `traceparent` is extracted and the upstream request carries it onward,
with the vendor call span as its parent. A request therefore stays on a single
trace from your ingress, through Tyk, to the model server.

This works **whether or not tracing is enabled**. The W3C propagator is installed
unconditionally, so enabling tracing changes whether the gateway *records* spans,
not whether it *propagates* them. If you already trace either side of the
gateway, you get an unbroken trace without turning anything on here.

### Log correlation

Log lines written while a request is served carry `trace_id` and `span_id`
(32 and 16 lowercase hex characters), so you can jump from a log line to its
trace:

```text
DBG LLM proxy upstream host: api.openai.com (llm=OpenAI) span_id=aada9c555de074aa trace_id=c4d71ad0e5a05fcb2f475482ba0a9ada
```

The fields are added on the request path only (the proxy and the
Microgateway's request handling), on both planes. They appear whenever the
request has a trace context: the gateway's own span when export is on, or the
caller's `traceparent` when it is off. Lines with no request in scope have no
such fields.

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

`tracing.*` sets the legacy `ENABLE_TRACING` / `TRACING_ENDPOINT`. For the
`OTEL_*` variables (OTLP metrics push, OTLP/HTTP, headers), use `extraEnv`,
on the Studio chart and on `microgateway`, taking credentials from a Secret:

```yaml
microgateway:
  extraEnv:
    - name: OTEL_EXPORTER_OTLP_ENDPOINT
      value: "https://otlp.example.com:4317"
    - name: OTEL_EXPORTER_OTLP_HEADERS
      valueFrom:
        secretKeyRef:
          name: otlp-credentials
          key: headers          # e.g. "authorization=Bearer%20<token>"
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
