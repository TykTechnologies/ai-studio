# LLM Performance Analytics

TAS-135. Admins and Workspace owners can see, in AI Studio itself, how their LLMs (providers) and models perform. They can also see where a slow request lost its time: in the gateway (plugins, filters, guardrails, translation) or at the provider. No OpenTelemetry stack is needed for this. It covers the embedded gateway and hub-managed Microgateways, and it is part of the Community Edition. The router target view needs the Enterprise Edition, as model routers do.

The OpenTelemetry side of the same landmarks (the GenAI metrics) is in [Observability](./Observability.md).

## Definitions

The UI labels and tooltips use these definitions verbatim (`METRICS` in `ui/admin-frontend/src/admin/components/performance/performanceFormat.js`).

| Metric | Definition | Applies to |
|---|---|---|
| Time to first token (TTFT) | Gateway receives the request → gateway sends the first content chunk to the caller. Reasoning counts as content. | Streaming only |
| Time to first answer token | As TTFT, but for the first non-reasoning text or tool-call chunk. Equals TTFT for models that don't stream reasoning. | Streaming only |
| Provider TTFT | Gateway sends the upstream request → first content chunk arrives from the provider. | Streaming only |
| Output speed (tokens/sec) | Output tokens after the first ÷ time from first to last token. Requests with fewer than `PERFORMANCE_MIN_OUTPUT_TOKENS` (10) output tokens are left out. | Streaming only |
| End-to-end latency | Gateway receives the request → response complete. | All requests |
| Gateway overhead | End-to-end minus provider time, split into auth & plugins (pre_auth, auth, post_auth), request filters & guardrails, translate (where applicable) and response filter hold. | All requests |
| Error rate | Share of attempts served by this LLM that ended with a provider error (status ≥ 400 or upstream timeout). The 429 rate and the timeout rate are shown separately. Gateway refusals (auth, budget, gateway rate limit, filter block) are not provider errors. Failover attempts count against the LLM that served them. | All requests |

Rules:
- **Missing values:** a request without a value (non-streaming, an older Microgateway, a row from before the upgrade) is left out of that metric. It is never counted as zero.
- **Native batch:** native batch operations and results downloads are left out of the latency metrics.
- **Content chunks:** a content chunk is a chunk that carries text, reasoning or a tool call. Role-only chunks, empty block starts and signature-only deltas don't count. The classifier covers OpenAI Chat Completions and Responses, Anthropic Messages, Gemini and Vertex, Bedrock Converse and native Bedrock streams. On the translating paths (`/ai/`, `/anthropic/`, the Bedrock bridge), the caller-side landmark is taken on the bytes written to the caller, after translation.

## Recording

Each proxy hop has one clock (`streamTiming`, `proxy/stream_timing.go`). `requestStartMiddleware` starts it with the same start time as `analytics.WithRequestStart`, so spans and analytics agree.

**Landmarks:**
- `upstreamSentAt`
- provider first byte, first token and first answer token
- caller first token and first answer token
- last token
- upstream done

**Phases:**
- **Auth & plugins:** the credential middleware from entry to `leaveAuthPhase`: pre_auth hooks, credential validation, post_auth hooks, and project and agent resolution. This is one segment.
- **Request filters & guardrails:** `runRequestFiltersWith`.
- **Translate:** request translation only. NULL on a path that does not translate.
- **Response filters:** the time spent evaluating response filters, on every pass: buffered, per chunk on a stream, and the end-of-stream pass. Evaluation that ran while the upstream response was still being read is taken out of `provider_ms`, so the segments are disjoint and add up. The first-token part of the hold also shows as TTFT − provider TTFT. Provider TTFT leaves out the holds before the first token's read, and `generation_ms` those between the first and last token's reads (#1673). The read loop can't tell whether the provider was still working during a hold, so both can undercount the provider (output speed then reads high) but never include the hold (exact timings: midsommar-clean-yve1.77). The OTel `gen_ai.client.inference.time_to_first_chunk` and `gen_ai.client.inference.duration` still use gross times (midsommar-clean-v4pe).

Auth, filters and response filters are 0 when the phase did not run: measured, not missing.

**Loopback paths** (`/ai/`, `/anthropic/`, the Bedrock bridge): the inner hop's record waits (bounded, 10 s) for the outer hop to finish. It then takes the caller landmarks, the streaming flag and the start time from the outer hop, and adds the outer hop's phases to its own. `total_time_ms` on these rows is the caller's end-to-end (outer start → outer done), not the inner hop's own duration.

**Native Bedrock streams** record their real end-to-end. Before TAS-135 they recorded about 0 ms.

### Stored per request

New nullable columns on `llm_chat_records` (schema 70). NULL means not measured, and older rows are NULL. A value is set only when both of its endpoints were measured.

| Column | Value |
|---|---|
| `streaming` | The response was streamed to the caller. |
| `ttft_ms` | Caller first token − start. |
| `first_answer_ms` | Caller first answer token − start. |
| `provider_ttft_ms` | Provider first token − upstream sent. |
| `provider_ms` | Upstream done − upstream sent, minus response filter evaluation the read waited for. |
| `generation_ms` | Last token − provider first token. |
| `overhead_auth_ms` | Auth & plugins. |
| `overhead_filters_ms` | Request filters & guardrails. |
| `overhead_translate_ms` | Translation (NULL when the path does not translate). |
| `overhead_response_ms` | Response filter evaluation, every pass. |

End-to-end stays `total_time_ms`.

New nullable columns on `proxy_logs`, one row per attempt:
- **`requested_model`:** the model the attempt asked its LLM for, after router mapping. On Bedrock rows it is the Bedrock model id.
- **`router_id`:** the resolved router's id.
- **`gateway_refused`:**
  - True when the gateway answered ≥ 400 without calling the provider: auth (including inactive credentials and Apps), budget, rate limit (including the limiter's 503), or a request filter or guardrail. Also true when the row is a block, including a response-filter block.
  - False for a provider error, an upstream 502 or 504, or a 2xx without a provider call (such as a plugin cache hit).
  - NULL on rows without a timing (native batch dispatch, results downloads) and on older rows.

**Microgateways** send the same values on `AnalyticsEvent`: fields 56-68, all proto3 optional, with the column names, except that the proxy log's model is `attempt_requested_model`. An older Microgateway sends none of them, and the hub stores NULL, never 0.

The hub treats edge values as untrusted (`grpc/edge_performance.go`, `grpc/pulse_scope.go`):
- **Times:** a negative time, or one above 2^32 − 1 ms (about 49 days, the range of the event's `latency_ms`), is stored as NULL.
- **Attempt model:** an empty `attempt_requested_model`, or one longer than 256 bytes, is stored as NULL.
- **Router id 0** is stored as NULL.
- **Router scoping:** an edge may name only routers that are global or in its own namespace, as for Apps, LLMs and tools. A router outside them, or one with a missing or unknown `router_kind`, has both its id and its slug cleared. The record is kept and counts for the LLM only, not for any router. This also covers the router slug that older edges send.

## Rollup

`services/performance.Roller` starts with Studio (`pkg/studio`). It keeps two tables, recomputed hour by hour with SET semantics: each dirty hour is rebuilt in full from the raw rows and replaced in one transaction. So reruns and a second replica write the same rows.

**`performance_rollup_hours`:**
- Primary key: (`llm_id`, `model`, `hour`, `streaming`).
- Counts: `requests` (chat records), and from `proxy_logs`: `attempts`, `provider_errors`, `rate_limited` (429) and `timeouts` (504). The attempt counts are on the `streaming = false` row only, because proxy logs don't record streaming.
- `metrics`: one JSON column holding a histogram per metric, `{n, sum, b}`, where `b` maps bucket index → count. Metrics: `e2e`, `ttft`, `first_answer`, `provider_ttft`, `output_speed`, `provider`, `overhead` (end-to-end − `provider_ms`), `overhead_auth`, `overhead_filters`, `overhead_translate`, `overhead_response`.
- Buckets: one log scale for every metric (`models.PerformanceBucketBounds`, version 1). There are four buckets per doubling (about 19% wide) from 1 to 2^22, plus [0, 1) and an overflow bucket. A row with another `bucket_version` is recomputed.

**`performance_router_hours`:**
- Primary key: (`router_kind`, `router_id`, `llm_id`, `model`, `hour`), with `attempts` and `provider_errors`.
- It is keyed on the router id, never the slug, because slugs are unique only per namespace.
- Older rows without `router_id` count only when exactly one router of that kind ever had the row's slug. Otherwise they are left out of the router counts (never merged) and still count for the LLM.

**What counts:**
- Every chat record with an LLM counts in `requests`, except native batch usage (`service_tier = 'batch'`). A NULL `streaming` goes to the false row, and `total_time_ms` ≤ 0 is "not measured".
- Output speed = (response tokens − 1) × 1000 ÷ `generation_ms`, only with at least `PERFORMANCE_MIN_OUTPUT_TOKENS` response tokens.
- Every proxy log row with an LLM is an attempt against its own `llm_id`, failover rungs included. These are not attempts:
  - **Gateway refusals:** `gateway_refused` when it is set. For older rows (NULL), the fallback is a block, a 403, a 400 with a filter-block body, a 429 whose body starts `{"error":"Rate limit exceeded:`, or a 503 "rate limiter storage unavailable".
  - **Native batch settlement rows and results downloads.** Native create, get and list calls count as attempts.
- **Attempt model:** the attempt's chat record `name` (same `request_id` and `llm_id`), else `requested_model`, else `route_target_model`, else "". Model names are clipped, rune-safe, to 255 characters.

**Schedule:**
- The cluster leader rolls every minute. New rows, by id above the cursors in `performance_rollup_state`, mark their UTC hours dirty. A row is passed only after it has been visible for 2 cycles, so rows committed out of order are still rolled. The rollups run about 3 minutes behind the raw rows.
- Every replica prunes rollups older than the retention, hourly.

**Backfill on upgrade:**
- On first start, the roller stores `timings_recorded_from` (the upgrade time).
- It then rebuilds end-to-end latency and error counts for the retention period, newest first: 6-hour chunks, a 250 ms pause after each, and at most 20 s per one-minute cycle.
- Older rows have no phase timings, so TTFT, output speed and the breakdown start at the upgrade.

**Configuration changes:** a rollup is computed when its hour is rolled. A change to `PERFORMANCE_MIN_OUTPUT_TOKENS` applies to hours rolled after the change; hours already rolled keep their values until they are recomputed.

### Configuration

| Variable | Default | Meaning |
|---|---|---|
| `PERFORMANCE_ROLLUP_RETENTION_DAYS` | 35 | How long hourly rollups are kept. The API and the date pickers are capped at it. |
| `PERFORMANCE_MIN_TAIL_SAMPLES` | 10 | The sample-size rule: percentile p is shown when n ≥ this ÷ (1 − p/100). The default gives p50 20, p90 100, p95 200 and p99 1,000. |
| `PERFORMANCE_MIN_OUTPUT_TOKENS` | 10 | Requests with fewer output tokens are left out of output speed. |

Each must be a positive integer. An invalid value keeps the default and logs a warning.

### Raw data retention (TAS-108)

The roller recomputes hours from `llm_chat_records` and `proxy_logs`. A late row, such as one from an edge that flushes after an outage, can dirty an old hour. If raw rows of that hour had been purged, the recompute would write a partial rollup over a complete one.

So the raw tables must keep every row of the hours the roller may still recompute and show: from `now.Truncate(hour) − retention` onwards. A purge cutoff of now − N days is not hour-aligned, so the minimum raw retention for `llm_chat_records` and `proxy_logs` is `PERFORMANCE_ROLLUP_RETENTION_DAYS` + 1 day (36 by default).

Nothing in Studio purges these tables today. The TAS-108 retention work registers this bound with its purge guard (`config.PerformanceConfig.RetentionDays`, or `(*performance.Roller).Retention()`).

## API

All endpoints are GET under `/api/v1`. They take `start_date` and `end_date` (`YYYY-MM-DD`, end inclusive) and `percentile` (50, 90, 95 or 99, default 95). Responses are `{"data": ...}` and carry a `window`: `{from, to, percentile, retention_days, timings_recorded_from, min_samples, min_output_tokens}`. Bad parameters give 400, and an unknown LLM gives 404. Reads use only the rollup tables.

| Endpoint | Returns |
|---|---|
| `/llms/{id}/performance[?model=]` | `current` and `previous`: requests, attempts, provider errors, 429s and timeouts with their rates (per attempt), and `metrics` {ttft, first_answer, provider_ttft, output_speed, end_to_end, gateway_overhead}, each `{value, n}`, and `metrics.response_filter_hold_average` (ms, null without phase timings). |
| `/llms/{id}/performance/series?metric=…[&model=]` | One metric (ttft, first_answer, output_speed, end_to_end or error_rate) per hour for ranges of 2 days or less, otherwise per UTC day: `points` [{time, p50, value, n}]. |
| `/llms/{id}/performance/breakdown[?model=]` | Segments auth_plugins, request_filters, translate, provider, response_filter_hold and other_gateway, each {segment, gateway, average, at_percentile, share}, with average_end_to_end, end_to_end, gateway_overhead and gateway_overhead_average. |
| `/llms/{id}/performance/models` | One row per model the LLM served, most requests first. |
| `/performance/llms` | One row per readable LLM with traffic, most requests first. |
| `/performance/model-comparison?model=` | One row per readable LLM that served the model, with provider TTFT for comparison and `metrics.response_filter_hold_average`. |
| `/model-routers/{id}/performance` | The router's targets: LLM, model, pool, weight, active, attempts, share of the router's traffic, provider errors and error rate through the router, and the target's provider TTFT, end-to-end and requests (over all its traffic). Configured targets without traffic are listed with 0 attempts. Enterprise (402 in the Community Edition). |
| `/analytics/proxy-logs-for-llm?llm_id=…[&sort=]` | The LLM's proxy logs (existing endpoint, `proxy-logs` read), each with `latency_ms` and `ttft_ms` from its attempt's chat record, joined on request id and LLM. At most one record per (request id, LLM) is joined, so no log row is repeated: guardrail judge records are left out (their latency is the judge's, and a judge on the same LLM shares the request id), and of the rest the latest is used (a failover chain that names the same LLM twice writes one per answering attempt). An attempt without a chat record (a failed failover attempt, a refusal, an older row without a request id) has neither field. A recorded time of 0 or less means it was not measured (older rows, native batch, async results) and is left out too, so such an attempt has no `latency_ms` or no `ttft_ms`. `sort=time` (default) is newest first: the page is read from `proxy_logs` alone (the time index), then its latencies are looked up for that page's request ids only, so it costs about what the list did before. `sort=latency` is slowest first, with attempts without a latency last, newest first. Any other `sort` gives 400. It reads the raw records, not the rollups, so it covers their retention, not the rollups'. |

**Rules:**
- **Percentiles:** interpolated within the bucket the rank falls in, so the error is under one bucket width. Below the sample-size rule, `value` is null and `n` is still returned.
- **Retention:** a range is clamped to the retention and to now.
- **Previous period:** the same number of whole hours right before the current period. It is null when it has no data or when retention cuts it short.
- **Breakdown:** every segment average is over the requests with phase timings, with a missing phase counted as 0, so the averages add up to `average_end_to_end`. `other_gateway` is overhead no phase accounts for.
- **Models:** the model filter is an exact match on the rollup model. That is the vendor-reported name on successes and the requested model on errors without a chat record, so one model's errors can appear under a second name.

### Access

- **LLM performance** follows read on the LLM (`llms:read`), not `analytics:read`. LLMs are read-global (see [Workspaces](./Workspaces.md)), so `llms:read` in any scope reads every LLM's performance. The lists and the comparison include only LLMs the caller can read.
- **Router performance** follows read on the model router, which is Workspace-scoped: another Workspace's router gives 404. When the targets name LLMs, it also needs `llms:read`, as the router itself does.
- **Latency on proxy logs** follows the proxy logs endpoint's existing read on `proxy-logs`; the latency adds no other check.
- A caller without read gets 403 or 404 and no data.

## UI

Shared components are in `ui/admin-frontend/src/admin/components/performance`.

**Provider details** (`/admin/llms/:id`):
- **Percentile selector:** p50/p90/p95/p99, default p95. It is remembered in browser localStorage per signed-in user (`performance.percentile.<user id>`) and changes every percentile on the page.
- **Date range:** the section has its own date picker on the page's range, capped at retention, with the note "Performance data is kept for N days". "TTFT and output speed are recorded from <date>" shows when the range starts earlier. The Cost picker stays uncapped.
- **Headline cards:** Requests, Error rate (with the 429 and timeout rates), TTFT, Time to first answer token, Output speed and End-to-end latency. Each shows the change from the previous period ("▲ 18%", red when worse, green when better, hidden without previous data).
- **Trend:** a chart of p50 and the selected percentile for a chosen metric.
- **"Where the time goes":** a bar of segment averages, with gateway segments colored apart from the provider. A table gives each segment at the percentile and its share. The verdict line reads, for example, "Gateway overhead: 118 ms (2%) at p95". For users who can edit the LLM, gateway segments link to its filter and plugin configuration.
- **"Models in use":** sortable TTFT, Output speed and End-to-end columns at the percentile, plus Error rate. Missing values sort last.

**Model details** (`/admin/llms/:id/models?model=`):
- The same section, scoped to the model.
- A "Same model, other providers" table compares provider TTFT, output speed, end-to-end and error rate. The current provider is highlighted, and the best value per column is marked when at least two providers have one. LLMs the user can't read are never listed.
- **Response filter holds:** each comparison row carries `metrics.response_filter_hold_average`, the LLM's average response filter time in ms (null without phase timings). It comes from the aggregated `overhead_response` the comparison already reads, so it needs no extra request. When it is above 0, a best provider TTFT or output speed is marked "Fastest\*" in a chip whose tooltip says why, and the caption explains the mark. The gateway takes the whole hold out of those values, including time the provider was still working. The average also counts end-of-stream and buffered checks, which are never taken out, so the mark is cautious (yve1.79; exact arrival timing is yve1.77).

**"View slowest requests"** (provider details only): a link under the section's percentile selector and retention notes, above the headline cards, for users who can read proxy logs and only when the period has requests. It sets the page's Proxy Logs to the section's shown range, sorts them slowest first, goes to page 1 and scrolls to them. The Proxy Logs table gains a sortable **Latency** column for the same users: end-to-end latency with TTFT below it for streams, and "–" for an attempt without a chat record or whose latency was not measured (never 0; it sorts last). The column header toggles between newest first and slowest first. Slowest first sorts every proxy log of the LLM in the range by its joined latency, with no index to help: about 4 s on Postgres at 3M rows over 35 days (read narrow first, then the page's rows whole; recorded in the epic DESIGN).

**Model router details** (`/admin/model-routers/:id`, Enterprise): a **Target performance** section lists each pool target: model provider, model, pool, weight, share of traffic (the target's share of the router's attempts in the period), requests, and provider TTFT, end-to-end and error rate at the percentile.
- The error rate is the share of the router's attempts to the target that ended with a provider error (status ≥ 400 or upstream timeout). Gateway refusals are not provider errors.
- Provider TTFT, end-to-end and requests are the target's (model provider and model) over all its traffic, not only the router's. A caption says so.
- An LLM the router sent attempts to in the period but that is no longer in any pool is listed too, with "Not in a pool" as its pool and "–" as its weight.
- Inactive targets carry an "Inactive" chip. A target with no requests at all shows "–", not "Not enough data".
- The section has its own percentile selector and date range, capped at retention. The provider name links to the provider's Performance section (`#performance`).
- It is hidden in the Community Edition (402). On 403 it reads "Target performance needs read access to model providers.", on other errors "Target performance could not be loaded."

**Dashboard** (`/admin/dash`, which needs `analytics:read`): a **Model performance** panel lists every model provider the user can read with traffic in the Dashboard's applied range, most requests first: model provider, vendor, requests, and provider TTFT, output speed, end-to-end and error rate at the percentile.
- Columns sort; values without enough data sort last. It shows the top 10, with "Show all (N)" and "Show top 10".
- It has its own percentile selector (the same remembered setting) and the retention notes. The Dashboard's `llm_id` deep link scopes it to that provider, with an "LLM #N only" chip to clear the scope.
- The provider name links to the provider's Performance section. Users who cannot read model providers (403) don't see the panel at all, heading included.

**Display rules:**
- **Units:** under 1 s as whole ms ("840 ms"), otherwise seconds with two decimals ("2.35 s"). Output speed in whole tokens/sec. Rates as % with one decimal.
- **Sample size:** below the rule, a value reads "Not enough data (n = 37)", with n on hover.
- **Streaming-only metrics** carry "Streaming requests only". Without streaming traffic they read "No streaming requests in this period".
- **No traffic** reads "No requests in this period", and no empty chart is drawn. With requests but no phase timings, the breakdown reads "No gateway phase timings in this period".
- **Loading:** a view never shows the previous selection's data while a new selection loads.
