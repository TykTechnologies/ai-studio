# Observability

## Introduction

The **Observability** subsystem exposes what the AI Gateway is doing to standard
cloud-native tooling: Prometheus metrics following the OpenTelemetry GenAI
semantic conventions, and OpenTelemetry distributed traces that join the
caller's trace rather than starting a new one.

It is deliberately scoped to the *gateway data path*. Product usage telemetry is
a separate system — see [Telemetry.md](Telemetry.md) — and the dashboard's
per-app cost and token reporting is the Analytics system, which reads from the
database rather than from these instruments.

---

## Table of Contents

1. [Overview](#overview)
2. [System Architecture](#system-architecture)
3. [Metrics](#metrics)
4. [Tracing](#tracing)
5. [Configuration](#configuration)
6. [Design Decisions](#design-decisions)
7. [Testing](#testing)

---

## Overview

One code path serves both runtimes. The Microgateway imports the root module's
proxy via `pkg/aigateway`, so `metrics.Init` is called from both
`main.go` (Studio, embedded gateway) and
`microgateway/internal/server/server.go` (Microgateway). Instrumentation added to
`proxy/` therefore appears in both without duplication.

| Concern | Package |
|---|---|
| Metric instruments and recording | `metrics/` |
| GenAI convention instruments and mapping | `metrics/genai.go` |
| Tracer provider, propagator, OTLP exporter | `pkg/tracing/` |
| OTEL_* resolution, hardened OTLP exporter builders, shared resource | `pkg/otelsetup/` |
| Span creation on the request path | `proxy/tracing.go` |
| Streaming latency landmarks | `proxy/stream_timing.go` |
| Metrics endpoint registration and auth | `pkg/middleware` |

## System Architecture

```mermaid
graph TD
    Request[LLM request] --> Proxy[proxy handler]
    Proxy --> Span[startProxySpan]
    Proxy --> Inflight[IncrementInflight]
    Proxy --> Timing[streamTiming on request context]

    Timing --> Landmarks[streamLandmarks / callerMarkWriter]
    Landmarks --> TTFT[observeLandmarkMetrics]
    Proxy --> Upstream[LLM provider / in-cluster model server]
    Upstream --> Analytics[analyzeResponse / analyzeStreamingResponse]

    Analytics --> Tokens[RecordTokens]
    Analytics --> Cost[RecordCost]
    Analytics --> TPOT[ObserveTimePerOutputToken]

    Tokens --> Registry[Prometheus registry]
    Cost --> Registry
    TTFT --> Registry
    TPOT --> Registry
    Span --> OTLP[OTLP collector]
    Registry --> Scrape[GET /metrics]
```

### Latency landmarks

A `streamTiming` (`proxy/stream_timing.go`) carried on the request context
holds the request's latency landmarks, each an atomic nanosecond timestamp
because the analytics goroutine may read them while the stream is still
draining. `streamTimingOn(ctx, start)` reuses a timing already on the
context, so the clock starts once, when the handler receives the request.

| Landmark | Taken |
|---|---|
| `start` | the handler received the request |
| `upstreamSentAt`, `upstreamDoneAt` | `timedTransport` (`proxy/server_timing.go`) sent the upstream request, and read the end of its body (a new send resets done) |
| `firstChunkAt` | first read of the upstream body (Server-Timing, the vendor span's `aistudio.upstream.time_to_first_byte`) |
| `providerFirstToken`, `providerFirstAnswerToken` | first upstream event carrying output, and the first that is not reasoning |
| `callerFirstToken`, `callerFirstAnswerToken` | the same, on the bytes written to the caller |
| `lastTokenAt` | the last upstream read that carried output |

A token follows the GenAI chunk definition: a decoded event carrying new,
non-empty output (text, refusal, reasoning including opaque, audio, images,
tool-call name or arguments). Start, role-only, usage-only, signature-only,
keep-alive and end events do not count. `proxy/stream_landmarks.go` decodes
the events per dialect (`streamDialect.tokens`, Bedrock in
`bedrockTokens`) over an `eventFramer` that frames SSE, NDJSON, JSON arrays
and the AWS eventstream in place (`feedView`, no copy). It decodes only
until the first answer token; after that it notes read times, and
`finish` finds the last token by scanning the tail backward. A compressed
body is not read (`newStreamLandmarks` returns nil), so the streaming
handler always drops `Accept-Encoding` from the upstream request; Go's
transport then asks for gzip and decompresses, and the caller gets an
uncompressed stream. Non-streaming requests keep the caller's header.

The provider side is read on upstream events. The caller side is the same
read on a pass-through stream; behind response filters, a tool-call hold,
or a translating bridge, `callerMarkWriter` reads the bytes actually
written to the caller.

The `/ai/` and `/anthropic/` endpoints and the Bedrock bridge reach the
vendor through the gateway's own `/llm/call/` loopback. The outer handler
registers its timing in the process-local `loopbackTimings` map and
`InternalRoutingTransport` sends its key (`setLoopbackStreamTiming`) in `X-Tyk-Internal-Stream-Timing`; the
inner hop links it as `outer` only when `IsInternalHop(r)`, and
`stripLoopbackMarkers` removes the header before the vendor call. The key
is released when the outer handler returns.

`observeLandmarkMetrics` records, when the handler returns, the provider
duration (`gen_ai.client.inference.duration`, every request that reached
`timedTransport`, with `error.type`), the provider time to first chunk
(`gen_ai.client.inference.time_to_first_chunk`) and, unless an outer hop
owns the caller, the caller metrics. The outer hop of the loopback records
the caller metrics itself (`observeCallerMetrics`), so a bridged request
records them once. A landmark that was not taken records nothing, never
zero. All of them carry `gen_ai.request.model` from `requestModelName`, the
model asked of the LLM after any router mapping. Time per output token
carries the vendor-reported model (`rec.Name`) and the request duration the
LLM's configured name (`llm.Name`).

Time per output token needs the completion token count, which only exists
once the analytics path has parsed the response, so `afterChatRecord`
records it from the caller's first token:
(duration − TTFT) / (output tokens − 1), dropped below two tokens.

## Metrics

### GenAI semantic convention metrics

Attributes: `gen_ai_provider_name`, `gen_ai_request_model`,
`gen_ai_operation_name`, `gen_ai_token_type`, and `error_type` on failures only.

| Metric | Type | Notes |
|---|---|---|
| `gen_ai_server_request_duration_seconds` | histogram | Every proxied request |
| `gen_ai_server_time_to_first_token_seconds` | histogram | Streaming only; request received to the caller's first output chunk |
| `gen_ai_server_time_per_output_token_seconds` | histogram | Streaming only; (duration − TTFT) / (output tokens − 1), dropped below two output tokens |
| `gen_ai_client_inference_time_to_first_chunk_seconds` | histogram | Streaming only; upstream request sent to the provider's first output chunk |
| `gen_ai_client_inference_duration_seconds` | histogram | Upstream request sent to the end of the response; `error_type` on failures |
| `gen_ai_client_token_usage` | histogram | Split by `gen_ai_token_type` |
| `gen_ai_client_operation_duration_seconds` | histogram | Tool execution, `gen_ai_operation_name=execute_tool` |

Vendor identifiers are mapped to the registered convention values rather than
emitted raw:

| AI Studio vendor | `gen_ai_provider_name` |
|---|---|
| `bedrock` | `aws.bedrock` |
| `vertex` | `gcp.vertex_ai` |
| `google_ai` | `gcp.gemini` |
| everything else | passed through unchanged |

Token categories map `prompt` → `input` and `completion` → `output`. The
`cache_read` and `cache_write` categories have no registered convention value and
pass through unchanged, so the data is preserved rather than discarded.

### AI Studio metrics

These describe governance rather than inference and have no counterpart in the
conventions, so they keep their own names:

| Metric | Type | Labels |
|---|---|---|
| `aistudio_llm_requests_total` | counter | `app_id`, `vendor`, `model`, `status_code` |
| `aistudio_llm_cost_total` | counter | `vendor`, `model`, `app_id` |
| `aistudio_llm_inflight_requests` | gauge | `vendor` |
| `aistudio_llm_time_to_first_answer_token_seconds` | histogram | `gen_ai_provider_name`, `gen_ai_request_model`, `gen_ai_operation_name`; streaming only, request received to the caller's first non-reasoning output chunk |
| `aistudio_policy_blocks_total` | counter | `rule_name`, `block_type` |
| `aistudio_compliance_events_total` | counter | `event_type`, `severity`, `filter_name` |
| `aistudio_tool_calls_total` | counter | `tool_name`, `app_id` |
| `aistudio_agent_tokens_total` | counter | `agent_type` (built-in types, else `other`), `request_class` (`main`, `subagent`, `compaction`, `auxiliary`, `unknown`), `vendor`, `type`; only calls with an agent type ([CodingAgents.md](CodingAgents.md#metrics)) |
| `aistudio_agent_sessions_not_recorded_total` | counter | none; agent sessions whose row could not be written after retries |
| `aistudio_agent_headers_invalid_total` | counter | `agent_type`, `header` (both from fixed lists) |
| `aistudio_agent_types_not_listed_total` | counter | none; unknown agent types the full discovered list had no room for |
| `aistudio_agent_type_calls_dropped_total` | counter | none; calls left out of the agent type catalog between two writes |
| `aistudio_ledger_*`, `aistudio_partition*` | | the context ledger and its partitions; listed in [ContextLedger.md](ContextLedger.md#metrics) |
| `aistudio_decision_questions_total` | counter | `vendor`, `model`, `outcome` (`answered`, `refused`) |
| `aistudio_native_requests_total` | counter | `vendor`, `operation`, `status_code` |
| `aistudio_native_request_duration_seconds` | histogram | `vendor`, `operation`, `status_code` |
| `aistudio_native_results_bytes_total` | counter | `vendor`, `operation` |
| `aistudio_native_reconcile_outcomes_total` | counter | `vendor`, `resource_type`, `outcome` (`accounted`, `settled`, `not_ended`, `unaccountable`, `lost`, `failed`) |
| `aistudio_db_write_retries_total` | counter | `outcome` (`succeeded`, `gave_up`, `cancelled`, `failed`) |
| `aistudio_db_write_hold_seconds` | histogram | `outcome` |
| `aistudio_db_writes_held` | up-down counter | none (statements held now, at most 512) |
| `aistudio_db_unavailable_responses_total` | counter | none (500s answered as 503 database_unavailable; linked to the outage by time) |
| `aistudio_guardrail_latency_seconds` | histogram | `provider`, `outcome` (`clean`, `flagged`, `error`), `action`, `segment_kind` (`text`, `tool_result`, `mixed`); one sample per provider call |
| `aistudio_guardrail_errors_total` | counter | `provider`, `fail_mode` (`open`, `closed`, `unscanned`) |
| `aistudio_guardrail_segments_total` | counter | `provider`, `segment_kind`, `result` (`scanned`, `cached`, `unscanned`) |
| `aistudio_guardrail_cache_total` | counter | `provider`, `outcome` (`hit`, `miss`) |
| `aistudio_guardrail_calls_abandoned_total` | counter | `provider`; a provider call given up on after `timeout_ms` + 100ms (its goroutine still running) |
| `aistudio_guardrail_templates_total` | counter | `provider`, `result` (`hit`, `miss`, `mimicry`, `over_cap`, `backstop_only`); trusted prompt templates ([TrustedPromptTemplates.md](TrustedPromptTemplates.md)) |
| `aistudio_guardrail_template_exempt_share` | histogram | `provider`; share of a matched message's characters left unscored |
| `aistudio_spend_anomaly_run_duration_seconds` | histogram | `kind` (`roll`, `hourly`, `daily`, `early_signal`); duration of one rollup cycle or one evaluated window |
| `aistudio_spend_anomaly_scopes_evaluated_total` | counter | `kind` (`hourly`, `daily`, `early_signal`); scope and currency pairs evaluated |
| `aistudio_spend_anomaly_candidates_total` | counter | `kind`; candidates found, before the lifecycle opens, escalates or updates anomalies |
| `aistudio_spend_anomaly_late_rows_total` | counter | none; chat records rolled up for an hour already evaluated (that hour is not evaluated again). A restart or leader change may count those of the last two minutes again |
| `aistudio_spend_anomaly_outbox_backlog` | gauge | none; spend anomaly events written but not yet published. Reported by the leader; other replicas report 0 (take the max across replicas) |
| `aistudio_spend_anomaly_skipped_runs_total` | counter | `kind` (`scheduled`); scheduler ticks skipped because the previous run was still in flight |
| `aistudio_spend_anomaly_contributors_skipped_total` | counter | `kind`; candidates recorded without contributors because their window had more than 200 (a mass event) |

The `aistudio_native_*` series cover the native API extensions
([NativeAPIExtensions.md](NativeAPIExtensions.md)): `operation` is the
extension's operation name (`anthropic.message_batches.results`), or
`method_not_allowed`. Batch usage itself is recorded through the normal
chat-record path, so it appears in `aistudio_llm_cost_total` and the token
metrics like any other usage.

The `aistudio_spend_anomaly_*` series cover spend anomaly detection
([SpendAnomalies.md](SpendAnomalies.md)). Evaluation runs only on the leader.
Every replica records `kind="roll"` durations, since every replica prunes old
rollups; only the leader rolls up new records.

### Legacy metrics

Three instruments predate the conventions and now have replacements. They are
emitted alongside the new ones while `METRICS_LEGACY_NAMES=true` (the default),
so existing dashboards keep working:

| Legacy | Replacement |
|---|---|
| `aistudio_llm_request_duration_seconds` | `gen_ai_server_request_duration_seconds` |
| `aistudio_llm_tokens_total` | `gen_ai_client_token_usage` |
| `aistudio_tool_execution_duration_seconds` | `gen_ai_client_operation_duration_seconds` |

### Failure handling

Metrics never stop the process. Every instrument is created through a
fail-soft meter (`metrics/failsoft.go`): an instrument the meter refuses is
logged as a warning (`metrics: instrument not created`, with its name) and
left a no-op, so its `Record*` calls do nothing and every other instrument
keeps recording. If the Prometheus exporter itself cannot be created,
`metrics.InitE` returns the error (`metrics.Init` logs it at error level) and
metrics stay off: no handler, no `/metrics` route, every recorder a no-op.
With OTLP push on, the Prometheus reader is left out with a warning and push
continues. Studio and the Microgateway log the error and keep serving. The
happy path is unchanged.

### OTLP push

The core metrics can also be pushed to an OpenTelemetry collector over OTLP
(gRPC or HTTP/protobuf), next to or instead of the Prometheus scrape.

- **How it is built (epic design D1):** `metrics.OTLPOptions` adds a periodic
  reader over the OTLP exporter as a **second reader on the same
  MeterProvider** as the Prometheus reader. No instrument or `Record*`
  function changes, and scrape and push read the same aggregation, so they
  agree by construction. Every core instrument is pushed: the `aistudio_*`
  series, the `gen_ai.*` instruments, the legacy-name series while
  `METRICS_LEGACY_NAMES=true`, and the agent tracing instruments.
- **Not pushed (Prometheus only):** the Go runtime and process collectors, and
  the microgateway's own `microgateway_*` collectors (database pools, SQLite
  size, control link, config source, pulse drops, credential sync). These are
  Prometheus collectors, not OpenTelemetry instruments.
- **When push is on (D2, standard OTel rules, resolved by
  `otelsetup.ResolveMetrics`):**
  - `OTEL_EXPORTER_OTLP_ENDPOINT` or `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` is
    set. **The generic endpoint turns on traces and metrics alike**: an
    operator who sets it for traces starts pushing metrics too, unless they
    also set `OTEL_METRICS_EXPORTER=none`.
  - `OTEL_METRICS_EXPORTER=none` or `OTEL_SDK_DISABLED=true` turns push off.
  - The protocol comes from `OTEL_EXPORTER_OTLP_[METRICS_]PROTOCOL` (`grpc`,
    the default, or `http/protobuf`). Headers, TLS, timeout, compression and
    temporality come from the standard `OTEL_EXPORTER_OTLP_*` variables, and
    the interval from `OTEL_METRIC_EXPORT_INTERVAL` (default 60s).
- **Resource:** the node's identity, as on its traces: `service.name`
  (`tyk-ai-studio` on Studio, `tyk-microgateway` on the edge),
  `service.version`, `service.instance.id` (the Studio node ID or the edge ID),
  `tyk.edition` (`ce` or `ent`) and `tyk.plane` (`control` or `edge`).
  `OTEL_RESOURCE_ATTRIBUTES` and `OTEL_SERVICE_NAME` override it. The resource
  is set only when push is on, so with push off `/metrics` (`target_info`
  included) is exactly what it was.
- **Push without scrape:** set `ENABLE_METRICS=false` (or
  `METRICS_ENABLED=false` on Studio) together with the OTEL endpoint. There is
  no Prometheus reader and no `/metrics` route, and push continues.
- **Failures never stop the process:**
  - An invalid OTEL setting (for example `http/json`, an exporter other than
    `otlp`, or credentials over cleartext) is logged as `OTLP metrics push
    disabled`, and metrics run without push.
  - A collector that cannot be reached is logged as a warning (`OTLP metrics
    export failed`), at most once a minute, with the count of failed exports
    (`failed_exports`), and a final count on shutdown. See [Export failures
    and OTel errors](#export-failures-and-otel-errors) for the logger and
    redaction.
- **Shutdown:** on graceful shutdown (Studio `Stop`, microgateway `Shutdown`)
  the last interval is flushed, bounded by 5 seconds.
- **Embedders:** a host that passes its own MeterProvider
  (`InitWithProvider`) exports however it likes; nothing changes for it.
- **Enterprise exporters file (`core_metrics`, Studio only):** an entry of
  `AGENT_TRACING_EXPORTERS_FILE` with `signals: [metrics]` and
  `core_metrics: true` receives the whole core metric set, not only the agent
  instruments. The hook is the optional `agenttracing.CoreMetricReaders`
  interface (`services/agenttracing`), which the Enterprise service (already
  registered from `enterprise/all`) implements: its `Start` builds the
  entry's periodic reader, and `pkg/studio`'s `initMetrics`, which runs after
  `InitAgentTracing`, adds it to the core MeterProvider with
  `metrics.WithReader` (and the node resource when the `OTEL_*` path is off).
  The core provider owns it: `Stop`'s metrics flush sends its last interval,
  and the agent tracing service's own `Stop` leaves it alone. Such an entry
  gets no agent-only provider, since the agent instruments already sit on the
  core provider, so each metric reaches it once. Entries without the key
  behave as before (agent instruments only). The microgateway does not run
  the agent tracing service (its Enterprise build links only the keys and
  content packages), so edge OTLP metrics come from the `OTEL_*` path alone.
  With a host's own MeterProvider the entry is ignored with a warning, and
  `New` shuts its reader down at once (nothing would register or flush it).
  If the same collector is also the `OTEL_*` metrics endpoint, both push (no
  deduplication): use one or the other.

### Endpoint

`/metrics` is **secure by default**: the route is not registered at all unless
`METRICS_AUTH_TOKEN` is set or `METRICS_ALLOW_UNAUTHENTICATED=true`. This catches
operators by surprise when a Prometheus target silently 404s, so the Helm chart
refuses to render a ServiceMonitor unless one of the two is configured.

## Tracing

Span export is configured with the standard OpenTelemetry variables, resolved
by `pkg/otelsetup` (see [OTel export foundation](#otel-export-foundation-pkgotelsetup)
below for the full enablement rule). The legacy `ENABLE_TRACING` and
`TRACING_ENDPOINT` still work unchanged when no `OTEL_*` variable is set.
`tracing.Init` (`pkg/tracing/tracing.go`) does the following:

- **Enablement:** export is on when `ENABLE_TRACING=true` or an OTEL trace
  endpoint (`OTEL_EXPORTER_OTLP_ENDPOINT` or `..._TRACES_ENDPOINT`) is set.
  It is off with `OTEL_TRACES_EXPORTER=none` or `OTEL_SDK_DISABLED=true`.
  An OTEL endpoint wins over `TRACING_ENDPOINT`, which is then ignored with
  an info log.
- **Exporter:** OTLP over gRPC (default) or `http/protobuf`
  (`OTEL_EXPORTER_OTLP_[TRACES_]PROTOCOL`). Endpoint, headers, TLS, timeout
  and compression come from `OTEL_EXPORTER_OTLP_*`. The legacy endpoint is
  always gRPC, and only that endpoint and its transport security are passed,
  so it dials exactly as before.
- **Sampler:** `OTEL_TRACES_SAMPLER` / `OTEL_TRACES_SAMPLER_ARG`, read by the
  SDK. With neither set, the default is unchanged: parent-based always-on. For
  example, `parentbased_traceidratio` with `0.1` keeps about a tenth of the
  traces that start at the gateway, and always follows an inbound
  `traceparent`'s sampled flag.
- **Resource:** every span carries `service.name` (`tyk-ai-studio` on Studio,
  `tyk-microgateway` on the edge), `service.version`, `service.instance.id`,
  `tyk.edition` (`ce` | `ent`) and `tyk.plane` (`control` | `edge`).
  `OTEL_SERVICE_NAME` and `OTEL_RESOURCE_ATTRIBUTES` override them. The
  instance ID is the Studio node ID (`pkg/studio/studio.go`) or the
  microgateway's `EDGE_ID` (`microgateway/internal/server/server.go`; it is
  empty, and the attribute is left out, on a standalone gateway).
- **Startup log:** one info line, `OpenTelemetry trace export enabled`, with
  the protocol. The endpoint is not logged, because it may carry an ingest
  token. A configuration error is logged as `Tracing disabled`, and the
  process runs without export.
- **Export failures:** a span export that fails (for example, an
  unreachable collector) is logged as a warning, `tracing: OTLP span export
  failed; retrying with the next batch`, at most once a minute with the count
  of failed exports (`failed_exports`), and a final count on shutdown. The
  batch processor gets no error, so nothing reaches the SDK's default
  handler. See [Export failures and OTel errors](#export-failures-and-otel-errors).
- **Embedders:** a host that passes its own `TracerProvider` (`tracing.Use`)
  bypasses all of this.

One span covers each proxy hop, carrying the same `gen_ai.*` attributes as the
metrics, named `{operation} {model}` per the conventions, with `codes.Error` and
`http.response.status_code` set on failures. `aistudio.stream.end` says why a
stream ended (`proxy/stream_end.go`).

Chat tool calls get their own span. `chat_session.executeRESTToolCall` starts
`execute_tool {operation}` (`gen_ai.operation.name=execute_tool`,
`gen_ai.tool.name`, `gen_ai.tool.call.id`, `tyk.tool.id`) as a child of the
session context, runs the governance filters and the HTTP call under it, and
`universalclient.CallOperationWithContext` injects the trace context into the
outbound request so the tool backend continues the same trace. Tool calls used
to run under `context.Background()`, which made child spans impossible and left
in-flight calls uncancellable when a session closed.

Two properties matter more than the spans themselves:

- **The gateway joins the caller's trace.** The inbound `traceparent` is
  extracted before the span is started, so a request stays on one trace from the
  Gateway API listener through Tyk to the model server.
- **The propagator is installed even when export is disabled.** OpenTelemetry's
  no-op tracer preserves an incoming span context, so an inbound `traceparent`
  still reaches the upstream provider with tracing switched off. Turning tracing
  on is therefore about *recording*, not about *propagation*.

Span export is off by default. With it off the global provider stays the no-op
implementation, so span creation on the request path costs a couple of
allocations and nothing leaves the process.

### Hop and phase spans

The hop span is opened by `requestStartMiddleware` (`proxy/phase_spans.go`,
`beginHop`), before authentication, on the paths whose handler serves an LLM
call: `/llm/`, `/ai/`, `/anthropic/` and the unified router. It starts as
`aistudio.request`; the handler's `startProxySpan` adopts it and renames it
`{operation} {model}`. A request no handler serves (refused by
authentication, not found) keeps `aistudio.request` and is ended by the
middleware with the response status. A caller that does not pass through the
middleware (a handler called directly) gets a hop span from `startProxySpan`
by the same rule (`openHopSpan`). On every other proxy path the middleware
only extracts the inbound trace context, so authentication runs in the
caller's trace there too.

Under the hop span, phase spans (`SpanKindInternal`, metadata only):

| Span | Covers |
|---|---|
| `aistudio.auth` | The credential middleware: pre-auth hooks, OAuth, app secret and API key lookup, auth plugins, hand-off auth, target checks, post-auth hooks. Credential resolution runs with this span current, so a hub RPC it makes is its child. The handler gets the hop span back as current: later phases are siblings of auth. |
| `aistudio.plugin.pre_auth`, `aistudio.plugin.post_auth` | One plugin hook point, under `aistudio.auth` |
| `aistudio.filters` | The request filter and guardrail chain (`runRequestFiltersWith`, which every entry point calls), with `aistudio.filter.count` |
| `aistudio.translate` | The request translation of one attempt on the `/ai/` and `/anthropic/` bridges: the langchaingo driver request (options and messages, Gemini included), or the Bedrock Converse input. With `aistudio.translate.source` (`openai`, `anthropic`) and `aistudio.translate.target` (the target's `gen_ai.provider.name`); a request that cannot be translated is Error with `error.type=invalid_request`. |
| `aistudio.analyze` | One analysis job of the response (`goAnalyzeFor`: proxy log, chat record, budget, agent-trace capture). It runs after the response on its own goroutine, starts on a context the request's end does not cancel, ends however the job ends, and may end after the hop span. The job that parses the response puts `gen_ai.usage.input_tokens` and `gen_ai.usage.output_tokens` on it, and `gen_ai.response.model` when the response named a model (never the requested model the chat record falls back to; a stream whose analysis reports no model and Bedrock Converse get none). A hop no vendor answered (a blocked request) gets none of them. |

The vendor call itself is a `SpanKindClient` span under the hop span, named
like it by the GenAI client convention (`{operation} {model}`,
`proxy/upstream_span.go`). The call site opens it right before the trace
context is injected (so SigV4 signs the traceparent that names it): the REST
director, the streaming hop, the Bedrock native stream and the native-API
request builder. It carries `gen_ai.operation.name`, `gen_ai.provider.name`,
`gen_ai.request.model`, `server.address`, `server.port`,
`http.response.status_code` and `aistudio.upstream.time_to_first_byte`
(seconds from the span's start to the first response body byte).
`timedTransport` takes it over when the request is sent and ends it at the end
of the response body, so a stream's client span covers the whole upstream
read. A response >= 400 sets status Error with the status code as
`error.type`; a send or read failure sets `timeout`, `canceled` or
`transport_error`; a request that never reached the transport (a build or
signing failure) is ended by its call site as `not_sent`. A client that leaves an `/ai/` or `/v1`
call cancels the inner hop, so that hop's client span ends `canceled` (the
attempt's `aistudio.translate` span has already ended). Response model and
usage are on `aistudio.analyze`, not here: the transport parses no body. On failover each
rung is an inner `/llm/call/` hop, so there is one client span per attempt;
the outer bridge hop calls the loopback and has none.

A phase that fails sets status Error and `error.type` (`unauthenticated`,
`forbidden`, `unavailable`, `internal`, `filter_error`, or the HTTP status).
A policy block (a filter, guardrail or plugin hook that blocks) is not an
error: status stays Unset, with `aistudio.outcome=blocked` and
`aistudio.block.reason` naming the filter or hook point, never the message.
The hop span is marked the same way when the request is blocked outside a
phase or by a plugin hook: `budget`, `request_filter` or `response_filter`
(the policy-block rule), `rate_limit` (the rate limiter's 429, or the
native in-flight cap) or
`pre_auth`/`post_auth` (where plugin rate limiters run). Its status rule is
unchanged: Error for a response >= 400.
Attributes are built only when the span is recording; with nothing recording
the phase helpers allocate nothing. Response filters run per chunk and are
not a phase span here.

How the modes decide (one rule, `openHopSpan`; see the epic design for the
analysis):

| Mode | Hop span | Phase spans |
|---|---|---|
| Export off, or agent-trace OTel export not running | Live, the request's current span | Children of the hop span; the client span is current while the request is sent, so it is the upstream's parent |
| Agent-trace export running, live span not kept (jyx.32) | None: the assembled span is exported under the gateway span id | None: the assembled trace describes the call (its filter, guardrail and policy events are zero-duration `gateway_event` spans). The request still carries the gateway span context, so a hub RPC joins the trace. |
| Edge keeps its live span (`AGENT_TRACING_KEEP_LIVE_SPAN`, jyx.176) | Live, with its own id and a link to the gateway span; the gateway span stays current | Children of the live span (passed explicitly), in the edge's own collector; the client span is not made current, so the upstream's parent stays the gateway span |

The hop span of a coding agent's call also carries `tyk.turn.id`,
`tyk.session.parent_external_id`, `tyk.subagent.id`, `tyk.request.class` and
`tyk.session.autonomy` (`pkg/agentident/agentspan`). See
[CodingAgents.md](CodingAgents.md#spans). `vcs.repository.url.full` and
`vcs.ref.head.revision` are on the span of any client that names its repository,
and on a Microgateway's for a session whose repository `tyk-ai` reported
(`pkg/vcsref/vcsspan`); see [CodingAgents.md](CodingAgents.md#repositories).

### OTel export foundation (`pkg/otelsetup`)

`pkg/otelsetup` is the one place OTLP export is set up. Core tracing, core
metrics and the Enterprise agent-trace export all build on it. It is CE code
and does not import the enterprise module. It does four things.

**It decides, per signal, whether to export and over which protocol**
(`ResolveTraces(LegacyTraceConfig)`, `ResolveMetrics()`). This follows the
OpenTelemetry convention (epic design D2):

| Setting | Traces | Metrics |
|---|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | on | **on** |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | on | — |
| `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` | — | on |
| `ENABLE_TRACING=true` + `TRACING_ENDPOINT` | on (legacy endpoint) | — |
| `OTEL_TRACES_EXPORTER=none` / `OTEL_METRICS_EXPORTER=none` | off | off |
| `OTEL_SDK_DISABLED=true` | off | off |

An operator who sets the generic endpoint for traces also starts pushing
metrics. To send traces only, use the traces-specific endpoint or set
`OTEL_METRICS_EXPORTER=none`.

- An OTEL trace endpoint wins over `TRACING_ENDPOINT`, which is then ignored
  with an info log. `ENABLE_TRACING=true` with no endpoint anywhere is still an
  error.
- The protocol comes from `OTEL_EXPORTER_OTLP_[TRACES_|METRICS_]PROTOCOL` and
  defaults to `grpc`. `http/protobuf` is supported. Any other value (for
  example `http/json`) is an error, and that signal stays off. So is an
  `OTEL_*_EXPORTER` other than `otlp` or `none`.
- Everything else the SDK already reads from the environment is left to it:
  endpoint, headers, TLS certificates, timeout, compression, sampler, export
  interval, `OTEL_SERVICE_NAME`, `OTEL_RESOURCE_ATTRIBUTES`. Our code passes
  explicit options only for the legacy `TRACING_ENDPOINT`. It keeps its old
  meaning exactly: always gRPC, whatever `OTEL_EXPORTER_OTLP_PROTOCOL` says
  (the protocol variables apply to `OTEL_*` endpoints only). A bare
  `host:port` dials without TLS, and an `https://` URL uses TLS.
- An `OTEL_EXPORTER_OTLP_[TRACES_|METRICS_]ENDPOINT` must be an `http://` or
  `https://` URL. A bare `host:port` (the `TRACING_ENDPOINT` habit) is an
  error naming the variable, and that signal stays off. Otherwise the SDK
  would fail to parse it and silently export to `localhost:4317`.
- The SDK reads the **process** environment. On the Studio binary the `-env`
  file counts: `config.Get` exports it into the process environment without
  overriding variables that are already set, as the microgateway's
  `godotenv.Load` does. An embedding host (`config.LoadFrom`) sets real
  environment variables, or injects its own providers (`tracing.Use`,
  `metrics.InitWithProvider`).

**The exporter hardening also covers the environment path.** The Enterprise
exporters file has always refused credentials in endpoint URLs (user:pass or
a token in the query string) and credential headers over cleartext. Before
the SDK sees `OTEL_EXPORTER_OTLP_*` values, the resolver applies the same
checks to them:
- Credential headers in `OTEL_EXPORTER_OTLP_[SIGNAL_]HEADERS` (Authorization,
  API keys, tokens, and similar) are refused over an `http://` endpoint or
  with `OTEL_EXPORTER_OTLP_[SIGNAL_]INSECURE=true`. The check is resolved in
  the SDK's order (generic, then signal-specific). An `http://` endpoint
  counts as cleartext even with `INSECURE=false`. The opt-out is
  `TYK_OTEL_ALLOW_INSECURE_CREDENTIALS=true`. When it is what lets the
  headers through, a warning per signal names the headers variable and the
  opt-out, never a value.
- Credentials in an endpoint URL are refused.
- A malformed header entry is refused, because the SDK would log it verbatim.

Errors never quote an endpoint or a header value.

**It builds explicitly configured exporters**
(`NewSpanExporter` / `NewMetricExporter(ctx, ExporterConfig)`, gRPC and
`http/protobuf`). These builders moved from the Enterprise `otelexport`
package, which now calls them. `ExporterConfig` keeps that exporters file's
YAML keys. Header values may be `env:NAME` or `file:/path` and are resolved at
build time. A `file:` path or `tls.*_file` path that still contains `..`
after cleaning is refused (defence in depth). Defaults are gzip, a 10 s
timeout and retry for up to 1 min. All gRPC exporters, also those
of `OTEL_*` and `TRACING_ENDPOINT`, try to connect at most about 5 s apart
(`grpcReconnect`); gRPC's own limit is 2 min.
- The Enterprise exporters file keeps its presets, signals, sampling and
  batching. Each entry's transport (and, for `signals: [metrics]`, its
  metrics endpoint) is validated by `ExporterConfig.Validate`. Preset
  credentials (Langfuse Basic auth, the Datadog API key) are passed as
  `AuthHeaders`.
- Every transport setting is passed explicitly, so `OTEL_EXPORTER_OTLP_*`
  (headers in particular) never leaks into an explicitly configured
  destination. An `http/protobuf` `host:port` is sent as an `https://` URL, so
  `OTEL_EXPORTER_OTLP_INSECURE` cannot downgrade it.
- An `http://` OTLP/HTTP endpoint works without `tls.insecure`.
- An OTLP/HTTP URL without a path (or with just `/`) gets the signal's
  default path, `/v1/traces` or `/v1/metrics`, as a `host:port` does. A URL
  with any other path is the full signal endpoint and is used exactly as
  given (the semantics of `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`).
- A gRPC endpoint may be `host:port` or an `http(s)://` URL; the scheme sets
  the transport security, as it does for `OTEL_EXPORTER_OTLP_ENDPOINT`. One
  exception: a gRPC `http://` URL with `tls.*_file` set still dials with TLS,
  because the SDK prefers TLS credentials. OTLP/HTTP refuses that
  combination. A `host:port` must not carry a path or query string (use a
  URL).
- Credential headers from `AuthHeaders` replace a configured header of the
  same name, in any case.

<a id="export-failures-and-otel-errors"></a>
**It reports export failures and OTel errors through zerolog**
(`pkg/otelsetup/failures.go`).
Without this, the SDK's default error handler printed every failed batch
through the standard library `log`, outside the configured logger and with no
rate limit.
- `FailureReporter` turns repeated failures into one warning per interval
  (`DefaultReportInterval`, one minute) with a count of the failures since the
  last warning, and `Flush` reports what is left on shutdown. The span
  exporter wrapper in `tracing.Init` and the metrics exporter wrapper in
  `metrics.OTLPOptions` both use it (`failed_exports`).
- `InstallErrorHandler` (once per process) sets the OpenTelemetry global error
  handler to a rate-limited warning with an `otel_errors` count, for every
  other OTel error (a full queue, dropped spans, propagation errors).
  `tracing.Init` and `metrics.OTLPOptions` call it when export is on, which
  covers Studio, the edge and metrics-only deployments.
- Everything is logged through `logger.Current()` at the time of each line:
  Studio's configured logger, a host's `Options.Logger`, or the edge's own
  logger (in its `LOG_FORMAT` and `LOG_LEVEL`).
- `Redact` cleans the error text first. It removes the userinfo, query string
  and fragment of any URL, the values of the
  `OTEL_EXPORTER_OTLP_[TRACES_|METRICS_]HEADERS` headers, and the value of any
  credential-looking `name=value` or `name: value` pair (quoted, escaped, or
  inside a printed header map). The endpoint checks above already refuse
  credentials in an endpoint URL, so this is a second layer.
- **Embedding hosts:** `studio.New` leaves the error handler to the host
  (`LeaveErrorHandlerToHost`) only when the host supplies its own
  `TracerProvider` or `MeterProvider`, since the OTel globals are then the
  host's. With only a host `Logger`, Studio still sets up its own export, so
  it installs the handler, which logs through that `Logger`.
- The SDK's internal diagnostic logger (stdr, mostly configuration-time
  messages) is not routed yet.

**It builds the resource** (`Resource(ctx, Identity)`): `service.name`,
`service.version`, `service.instance.id`, `tyk.edition` (`ce` | `ent`) and
`tyk.plane` (`control` | `edge`). `OTEL_RESOURCE_ATTRIBUTES` and
`OTEL_SERVICE_NAME` override these.
- `service.name` defaults per plane: `tyk-ai-studio` on Studio,
  `tyk-microgateway` on the edge. These are the names core traces already
  used, so existing dashboards keep working. Nodes are told apart by
  `tyk.plane` and `service.instance.id`.
- Enterprise agent traces and agent metrics use the same resource:
  `service.name` stays `tyk-ai-studio`, and `tyk.edition=ent` and
  `tyk.plane=control` are added. `OTEL_SERVICE_NAME` and
  `OTEL_RESOURCE_ATTRIBUTES` now apply to the agent export too. The agent
  traces keep their mapping's schema URL (semconv 1.41.0), merged onto the
  schemaless resource.
  `tyk.edition` and `tyk.plane` are registered in the Enterprise Weaver model.
- The resource is schemaless on purpose. `resource.Merge` refuses two
  different schema URLs, and the resources it meets carry different ones: the
  SDK's `resource.Default()` and the Enterprise agent-trace resource
  (semconv 1.41.0). semconv v1.37.0 is used only for the stable `service.*`
  key names.

### Log correlation

Request-path log lines carry the request's trace as `trace_id` and `span_id`
(32 and 16 lowercase hex characters). They let a log line be joined to its
trace. `logger.TraceHook` (`logger/trace_hook.go`) adds them to any zerolog
event logged with `.Ctx(ctx)` whose context holds a valid span context. Without
one it adds nothing, so no empty fields appear. That costs one context lookup
per line. The fields appear whenever the request has a span context: the hop's
span when export is on, or the caller's `traceparent` when it is off. With
export off, `span_id` is then the caller's span.

- **Where the hook is installed:** Studio's `logger.Init` adds it to Studio's
  logger and zerolog's global logger. The microgateway's `buildLogger`
  (`cmd/microgateway/main.go`) adds it to the logger it builds in both
  `LOG_FORMAT`s. `setupEarlyLogging` and `setupLogging` make that the global
  logger and pass it to `logger.Use`, so Studio-package lines on the edge
  carry the fields too. A host that embeds Studio and passes its own logger
  to `logger.Use` keeps that logger unchanged; it can add `logger.TraceHook`
  itself.
- **Studio-package lines on the edge (TAS-68):** the microgateway installs its
  logger with `logger.Use(log.Logger.Level(level))` at the end of
  `setupEarlyLogging` and of `setupLogging`, so lines that `proxy/` and other
  Studio packages log through the `logger` package appear in the edge's log,
  in its `LOG_FORMAT` and at its `LOG_LEVEL` (info when unset). The level is
  explicit because `logger.Use` takes the package's level from the logger's
  own, which is trace on a logger without one; `logger.IsDebugEnabled()`
  would then be true on an info edge. At info the newly visible lines are
  errors, such as "Upstream URL blocked by SSRF policy", not per-request
  lines.
- **Scope (D4):** request path only. That means `proxy/` and the microgateway's
  request handling: the auth hooks (`internal/api/auth_hooks.go`), the
  response-hook adapter, the request ID middleware and `internal/auth`. Request
  path log calls in `proxy/` that used `log/slog` or the standard `log` package
  now log through zerolog with the request context. Levels map one to one, and
  `log.Printf` becomes a no-level line, so it still prints at every level.
- **Response hooks:** they receive the request's values
  (`context.WithoutCancel(r.Context())`) instead of `context.Background()`, so
  hook-side lines join the request too.
- **Not correlated:**
  - Lines logged before `requestStartMiddleware` extracts the caller's
    `traceparent` and opens the hop span: request ID lines. Authentication
    runs after it, under the hop (or gateway) span, so its lines correlate.
  - Helpers that have no request in scope, such as `respondWithError`.

### Hub and edge RPCs

The gRPC connection between the edge and AI Studio carries trace context.
`tracing.GRPCClientHandler` (on the edge's control connection,
`microgateway/internal/grpc/simple_client.go`) and `tracing.GRPCServerHandler`
(on Studio's control server, `grpc/control_server.go`) are otelgrpc stats
handlers. Each edge RPC gets a client span on the edge and a server span on the
hub, which is the client span's child, all in one trace. The span name is the
gRPC method (`microgateway.ConfigurationSyncService/ValidateToken`).

- **Provider and propagator:** both handlers use Studio's tracer provider and
  propagator, looked up on every call. A host's `tracing.Use` applies whenever
  it is called, and with export off the spans cost what the no-op provider
  costs.
- **No rpc.\* metrics:** the handlers record no `rpc.*` metrics (they get a
  no-op meter provider), so `/metrics` is unchanged.
- **Not traced:**
  - `SubscribeToChanges`, the long-lived bidirectional stream: its span would
    last as long as the connection. Pushes, heartbeats and reload status travel
    on it, so they have no spans either.
  - The microgateway's own `ControlServer` and `SimpleControlServer`
    (`microgateway/internal/grpc/server.go`, `simple_server.go`): they are only
    used in tests.
  - `MicrogatewayManagementService`, which the edge serves to its plugins.
- **Background RPCs start their own traces, which the hub joins:**
  `RegisterEdge`, `GetFullConfiguration`, `SendAnalyticsPulse`,
  `SendPluginControlBatch`, `SyncCredentials` and `UnregisterEdge`.
- **ValidateToken** is the only hub RPC made while serving a request (on a token
  cache miss), and it joins the request's trace: the edge client span is a
  child of the request's gateway span, and the hub span its child. The proxy
  passes the request's context through the optional
  `services.CredentialBySecretContext` (the edge's `GatewayServiceAdapter`
  implements it) to `HybridGatewayService.ValidateAPITokenContext` and
  `SimpleEdgeClient.ValidateTokenOnDemandContext`. The call takes the
  request's values but not its cancellation (`context.WithoutCancel`), and
  keeps its 5 s timeout: requests waiting on the same validation share its
  answer, so one client going away does not cut it. A refresh-ahead
  validation, which runs in the background, starts its own trace.

## Configuration

| Variable | Default | Purpose |
|---|---|---|
| `ENABLE_METRICS` | `true` | Serve Prometheus metrics (Studio also accepts it as an alias for its `METRICS_ENABLED`; `METRICS_ENABLED` wins if both are set) |
| `OTEL_EXPORTER_OTLP_[METRICS_]ENDPOINT` | — | Push metrics over OTLP (see [OTLP push](#otlp-push)); the generic endpoint also turns on traces |
| `OTEL_METRICS_EXPORTER` | `otlp` | `none` turns metrics push off |
| `OTEL_METRIC_EXPORT_INTERVAL` | `60000` | Push interval in milliseconds |
| `METRICS_PATH` | `/metrics` | Endpoint path |
| `METRICS_AUTH_TOKEN` | — | Requires `Authorization: Bearer <token>` |
| `METRICS_ALLOW_UNAUTHENTICATED` | `false` | Opt-out for in-cluster scraping |
| `METRICS_LEGACY_NAMES` | `true` | Also emit the pre-conventions `aistudio_*` series |
| `ENABLE_TRACING` | `false` | Export spans over OTLP (legacy; an OTEL trace endpoint also turns export on) |
| `TRACING_ENDPOINT` | — | Legacy collector address; `host:port` is dialled insecurely, an `https://` URL uses TLS. Ignored when an OTEL endpoint is set |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | — | Collector for traces **and** metrics |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | — | Collector for traces only |
| `OTEL_EXPORTER_OTLP_[TRACES_\|METRICS_]PROTOCOL` | `grpc` | `grpc` or `http/protobuf` |
| `OTEL_EXPORTER_OTLP_[TRACES_\|METRICS_]HEADERS`, `..._INSECURE`, `..._CERTIFICATE`, `..._TIMEOUT`, `..._COMPRESSION` | — | Read by the OpenTelemetry SDK; credential headers over cleartext are refused |
| `OTEL_TRACES_EXPORTER` | `otlp` | `none` turns trace export off |
| `OTEL_SDK_DISABLED` | `false` | `true` turns all OTel export off |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | parent-based always-on | Sampler, read by the SDK |
| `OTEL_SERVICE_NAME`, `OTEL_RESOURCE_ATTRIBUTES` | — | Override the resource |
| `TYK_OTEL_ALLOW_INSECURE_CREDENTIALS` | `false` | Let `OTEL_*` credential headers go over cleartext (logged as a warning) |
| `GATEWAY_SERVER_TIMING` | `false` | Add a `Server-Timing` header and trailer splitting each LLM request into gateway and upstream time |

The Prometheus registry also carries the standard Go runtime and process
collectors (`go_goroutines`, `process_resident_memory_bytes`,
`process_open_fds`, `process_cpu_seconds_total`), which the benchmark suite's
soak test samples to detect leaks.

### Server-Timing

`proxy/server_timing.go`. When `proxy.Config.ServerTiming` is set, the
outermost proxy middleware starts a per-request recorder and puts it on the
context:
- `timedTransport`, which wraps the shared upstream transport, fills it in with
  `httptrace` hooks (connection reuse, first response byte) and a body wrapper
  (first body byte, end of body).
- The response writer wrapper stamps a `Server-Timing` header when headers go
  out. After the handler returns, it adds a `Server-Timing` trailer, which is
  sent on chunked responses only; a buffered response already has everything
  in its header.

The `/ai/` and unified-router endpoints reach the vendor through a loopback
call to `/llm/call/`. Their attempt context is detached from the request, so
`runDriverAttempt` copies the recorder across explicitly. The inner hop
returns absolute vendor timestamps in the internal `X-Tyk-Internal-Timing`
header and trailer. That works because both hops share a process clock. The
outer hop adopts them and strips the header, so `upstream` is always the
vendor, never the loopback. One limitation: when the driver closes the
loopback body before reading the inner trailer, the vendor's end time falls
back to the loopback's end, which slightly under-reports `gw`.

Both runtimes read the same variable names, so one set of settings configures
either side of the hub-spoke pair. Studio equivalents live on
`config.AppConf` (`TracingEnabled`, `TracingEndpoint`); the Microgateway's are on
`ObservabilityConfig`.

### Startup path report

`pkg/pathcheck`. Right after logging starts, both binaries log every
filesystem path they are configured with, one line each with the message
`startup path`, so `grep 'startup path'` over the container log shows them
all. A first line gives the working directory, which relative paths resolve
against, and the process uid/gid. A last line counts the problems.

Each line carries `name` (the env var or flag), `source` (`set`, `default`,
`unset`), `path`, `resolved` (absolute) and `status`: `ok`, `unset`,
`will_create`, `missing`, `not_readable`, `not_writable`, `wrong_type` or
`in_memory`. Problems are logged at WARN. A path that was set, or is
required in the current mode, must work. An absent default *file* (the
default `.env`) is only INFO, but a default directory or database the binary
will write to must be usable. Writability is tested by creating and removing
a temporary file. SQLite DSNs are reduced to their file, so no DSN is logged.
SQLite creates the database file but not its directory, so a missing
directory is `missing`.

The lists are `microgateway/internal/config/startup_paths.go`
(`StartupPaths`) and `startup/paths.go` (`Paths`). Entries for features that
are off are left out: TLS key pairs only with TLS on, the Studio control gRPC
key pair only in control mode, the audit file only with file storage.
`PLUGINS_CONFIG_PATH` is required on an edge without a plugin config service,
because the analytics pulse to the control plane is loaded from it and the
file loader treats a missing file as "no plugins" without an error. That is
how an edge whose env file still pointed at the pre-distroless `/app` layout
served traffic for two weeks without reporting analytics. The report never
blocks startup.

## Design Decisions

**Only metrics with a genuine counterpart were renamed.** Cost, policy blocks,
compliance events and in-flight requests have no equivalent in the GenAI
conventions. Inventing `gen_ai.*` names for them would have produced series that
look standard but are not.

**The conventions are not stable.** Every `gen_ai.*` attribute and metric in the
OpenTelemetry registry is still marked *Development*, not Stable. The convention
version is pinned in a package comment in `metrics/genai.go`, and
`METRICS_LEGACY_NAMES` exists precisely because these names may shift.

**Token usage is a histogram, not a counter.** The conventions define
`gen_ai.client.token.usage` as a histogram of tokens per request. The `_sum`
still gives the running total that a counter would have, so nothing is lost.

**`gen_ai.client.token.usage` is emitted from a server.** It is nominally a
client-side metric, but a gateway is both. This follows the precedent set by
Envoy AI Gateway and other inference gateways.

## Testing

| Area | Location |
|---|---|
| Instrument names, attributes, mappings, legacy toggle | `metrics/genai_test.go` |
| Refused instruments are no-ops, exporter error does not panic | `metrics/failsoft_test.go` |
| trace_id/span_id log fields, hook installation | `logger/trace_hook_test.go`, `microgateway/cmd/microgateway/logging_trace_test.go` |
| Request-path log correlation on both planes | `proxy/log_correlation_test.go`, `microgateway/tests/integration/log_correlation_test.go` |
| OTLP push: every instrument, types, attributes, scrape = push, resource, flush, failures | `metrics/otlp_test.go` |
| Studio push wiring, push only, `ENABLE_METRICS` alias | `pkg/studio/metrics_test.go`, `config/metrics_enabled_test.go` |
| `core_metrics` readers join the core provider after the agent tracing service starts, and Stop flushes them (start-order guard); with a host MeterProvider they are shut down | `pkg/studio/core_metrics_order_test.go` |
| `core_metrics` entry: core and agent metrics once each, no agent-only provider, single shutdown; entries without it unchanged | `enterprise/features/agenttracing/otelexport/metricsexport_test.go` |
| Microgateway push with `ENABLE_METRICS=false`, no `/metrics` | `microgateway/tests/integration/otlp_metrics_test.go` |
| Streaming timing semantics, including under `-race` | `proxy/stream_timing_test.go` |
| Span attributes, error status, trace joining, model fallback | `proxy/tracing_test.go` |
| Hop and phase spans per mode, failed auth, plugin and filter blocks, streams, direct callers, off-path cost | `proxy/phase_spans_test.go`, `proxy/phase_spans_ent_test.go` |
| Upstream client span (status, TTFB, streams, failover attempts, not sent, transport errors), translate and analyze spans, hop-level budget, rate-limit and post-auth blocks | `proxy/upstream_span_test.go` |
| Exporter setup, endpoint parsing, propagation | `pkg/tracing/tracing_test.go` |
| OTEL_* trace export (gRPC, http/protobuf, headers), resource on both planes, sampler, off switches | `pkg/tracing/otel_env_test.go` |
| D2 enablement matrix, protocol errors, env and exporter hardening, OTLP delivery (gRPC, HTTP, TLS), resource and schema-URL merges | `pkg/otelsetup/*_test.go` |
| OTEL_* in Studio's env file reach the process env | `config/load_test.go` |
| gRPC handlers: Studio provider via Use, skipped methods | `pkg/tracing/grpc_test.go` |
| Hub and edge spans in one trace, no SubscribeToChanges span; a token cache miss joins the request's trace | `microgateway/tests/cluster/tracing_e2e_test.go` |
| Token validation keeps the request's values, not its cancellation | `microgateway/internal/grpc/client_endpoints_test.go` |
| End-to-end streaming metrics through an assembled gateway | `microgateway/tests/integration/streaming_metrics_test.go` |
| Helm chart invariants | `tests/helm_chart_test.go` |
| Server-Timing header, trailer, loopback merge, off by default | `proxy/server_timing_test.go` |
| Startup path statuses, permissions, SQLite DSNs, log levels | `pkg/pathcheck/pathcheck_test.go` |
| Which paths each binary reports per mode | `microgateway/internal/config/startup_paths_test.go`, `startup/paths_test.go` |

For checks against a real collector, the dev stack has an opt-in OpenTelemetry
Collector (`make dev-otel`, compose profile `otel`, config
`dev/otel-collector.yaml`): OTLP gRPC 4317 and HTTP 4318, a debug exporter to
its log and a file exporter writing OTLP/JSON that `make dev-otel-dump` prints.
Studio and the microgateway get their export settings from the optional
`dev/.env.otel` as container environment, which wins over the same key in
their own env files. The template turns on traces with
`OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` (gRPC to the collector); the legacy
`ENABLE_TRACING` / `TRACING_ENDPOINT` pair is a commented alternative. See
`dev/README.md`.

Two assertions are worth preserving deliberately, because both were arrived at
after a weaker version failed to catch a seeded regression:

- Time-to-first-token is asserted by observation **count** (exactly one per
  stream), not by comparing sums. A sum comparison is timing-dependent, because
  SSE chunks can coalesce into a single read, and it let a "record on every
  chunk" bug through.
- Trace propagation is asserted from the **upstream side**, with a known trace ID
  sent by the client. Asserting only that a header exists proves nothing when
  nothing initiated a trace.

## Related

- [Telemetry.md](Telemetry.md) — anonymised product usage statistics, a separate system
- [Proxy.md](Proxy.md) — the request path these instruments measure
- `benchmarks/gateway/README.md` — the latency benchmark suite that consumes Server-Timing
- `docs/site/docs/observability.md` — operator-facing guide
- `docs/site/docs/deployment-kubernetes-inference-gateway.md` — running alongside the Kubernetes Inference Gateway
