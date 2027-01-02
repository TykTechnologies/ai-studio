# Agent Call Tracing (Enterprise)

Agent Call Tracing turns the gateway's LLM, tool, MCP and datasource traffic into **sessions → turns → span trees**. Admins can read a session as a transcript or a timeline, export it as JSON or Markdown, and send it to any OTLP backend. It needs no SDK in the agent: the gateway already sees every call. Headers the client declares make traces better, but they are not required.

- Full specification: `enterprise/features/agenttracing/SPEC.md`. Its preface holds the decisions that amend the draft.
- Operator and developer guide: `docs/site/docs/agent-tracing.md`.
- Epic: `midsommar-clean-jyx`.

The whole feature is Enterprise (D2). Community builds keep inert hooks: the capture contract, the proxy hooks, the models and settings, and an API that answers 402. Two hooks stay active in every edition, with tracing on or off: the baggage allowlist and the per-LLM traceparent opt-out.

## Decisions

These are from the SPEC preface; where the original draft disagrees, they win.

| | Decision |
|---|---|
| **D1** Storage | Portable GORM tables on SQLite and Postgres. B-tree indexes and join tables replace arrays and GIN. Retention is a chunked delete under a leader lease. Postgres partitioning is a later optimisation (jyx.48). |
| **D2** Edition | Enterprise only, under the existing licence (no new entitlement). Core holds inert hooks; ENT holds the assembler, correlation, content and redaction, keys, query and export, OTel, and the RBAC seed and audit wiring. |
| **D3** Transport | The embedded gateway writes captures to a staging table through a `CaptureRecorder`. Edges send them in `AnalyticsPulse` field 15, with their own sub-buffer flushed every 10 s or 500 events, in chunks of at most 4 MB. Each event has an idempotency key (edge, span, seq) that the hub deduplicates on. The assembler waits a settle window before consuming. Loss on an edge restart is accepted and counted. |
| **D4** Keys and scope | Everything is scoped by `app_id`, with `team_id` denormalised. HKDF-SHA256 derives one HMAC key (fingerprints, correlation index) and one AES-256-GCM payload key from `AGENT_TRACING_KEY`, falling back to `TYK_AI_SECRET_KEY`. Without a key, tracing does not start. A 1-byte key id allows rotation (`AGENT_TRACING_KEY_PREVIOUS`). Edges receive only the HMAC key, encrypted in the config sync. Payloads are sealed at the hub. |
| **D5** Product defaults (jyx.5) | Retention is 30 d for metadata and 7 d for payloads. Turns close after 5 min idle, sessions after 30 min; both are overridable per App. An inferred session rolls over to a new one at its next turn once it is 4 h old or has 5,000 spans (`AGENT_TRACING_SESSION_MAX_DURATION` / `_MAX_SPANS`), linked by `previous_session_id`; declared sessions are never split. Inferred sessions set `session.id` on export (switchable per exporter); `gen_ai.conversation.id` is client-supplied only. The Portal shows metadata only unless an admin opts an App in (`owner_may_view_content`; held back until the Portal views, jyx.175). There is no server-side PDF. Tyk Gateway data arrives through the Tyk Pump HTTP sink (epic bv0), not an OTLP ingest. traceparent goes upstream by default, with a per-LLM opt-out; baggage is cut to an allowlist. Runaway-session alerts are Phase 2. |

Also recorded:
- **FIPS readiness.** Stdlib crypto only.
- **End-user pseudonyms (jyx.174, Martin's option B).** Without `trace-content:read`, `end_user` and `external_id` are HMAC pseudonyms (keys.PseudonymizeUserID / PseudonymizeExternalID, separate domains) on every read and export. jsonv1 leaves them out unless the caller passes `Identity` or `RawIdentity`, so a new read fails closed. Exact-id filters (`end_user`, `on_behalf_of`, `external_id`) take the raw id only, and `traces:read` is enough for them. So someone who knows a person's `end_user` or `on_behalf_of` value can find their sessions and pseudonym (accepted, TAS-138). The `external_id` filter finds a session by its known id in the same way, as it has since jyx.174. Studio users are not masked. Decided (jyx.174): the built-in Auditor, like Viewer and Editor, sees pseudonyms and no content; grant `trace-content:read` through a custom role if needed.
- **Content ceiling and default (§5.5 amendment, jyx.172).** `AGENT_TRACING_CONTENT_CEILING` bounds every App, default and header. `AGENT_TRACING_CONTENT_DEFAULT_MODE` applies to Apps without their own mode. Unset, the ceiling is the higher of the default and the request override. The resource maximum and the store cap bound everything. Both settings are environment-only until jyx.79 (the Agent traces page shows them read-only), and edges get the ceiling in the snapshot (missing is off). An invalid value of any content-mode variable is `off` (jyx.180).
- **Header precedence (§4.2).** For session, user and agent, explicit `X-Tyk-*` headers and compatibility headers win over W3C baggage. `traceparent` still wins for the trace id and the parent span id.

## Data flow

```
 client ──► gateway (embedded in Studio, or an edge microgateway)
             │  proxy hooks capture one Event per call (pkg/agenttrace)
             │  content pipeline: mode, secret strip, redact, truncate (ENT)
             ▼
   embedded: analytics CaptureRecorder ─► agent_trace_capture_events (sealed)
   edge:     own outbox ─► AnalyticsPulse field 15 ─► hub ingest ─► same table
             ▼
   assembler (lease agent_trace_assembler): settle ─► sessions / turns / spans,
             correlation, payloads, links  ─► read API + UI, JSON/Markdown export
             ▼
   OTel worker (lease agent_trace_export) ─► OTLP exporters;  metrics ─► Prometheus/OTLP
```

### Capture (core, `pkg/agenttrace`, `proxy/agent_trace_*.go`)

- **Contract.** `pkg/agenttrace` defines the contract. It must not import proxy, models or GORM.
  - `Begin`/`Fork`/`From` attach a recorder to the request context.
  - `SetSink` sets where finished events go.
  - `CaptureRaw` hands raw parts to the registered content processor.
- **Request start.** `proxy/proxy.go` `requestStartMiddleware` calls `beginRequestCapture` (`agent_trace_identity.go`), which fixes the identity: App, user, credential and declared context.
- **LLM calls** (`agent_trace_llm.go`).
  - `captureLLM` runs on the analytics goroutine and copies usage and cost from the chat record.
  - `/ai/` outer calls make their inner hops attempts, through an internal span header.
  - Bedrock is handled in `agent_trace_bedrock.go`.
- **Tools** (`agent_trace_tools.go`).
  - MCP: `_meta.traceparent` is injected, and the recorder forks on SSE.
  - REST tool operations, datasources and plugin endpoints are captured too.
- **Gateway events.** Retries, fallbacks, filter and guardrail decisions, budget and auth outcomes come from `agent_trace_events.go`. They become `gateway_event` child spans. A guardrail's outcome (block, quarantine/redact as `modify`, log/alert as `allow`) is recorded next to its compliance events by `recordFilterOutcome` (`agent_trace_guardrails.go`), named after the filter, with detector ids, kinds and tool names as detail (never content). A script filter that blocks records a `filter` event under its name; `recordPolicyBlock` adds the generic rule (`request_filter`, `response_filter`) only when no filter named its block. An `/ai/` or `/anthropic/` bridge call that no rung answered keeps its request side (`captureOuterFailure`): model, LLM, request extracts and the request part.
- **Propagation.**
  - `injectUpstreamTrace` sends `traceparent` upstream, honouring the per-LLM opt-out.
  - `pkg/tracing/baggage.go` cuts baggage down to the allowlist.
- **Declared context.** Extraction lives in `pkg/agenttrace/extract/`; declared session ids and harness headers are in `pkg/agenttrace/declared/`.

### Embedded staging (core)

- `analytics/capture.go` batches events: 500 per batch, flushed every 1 s.
- Before writing, `pkg/agenttrace/staging.go` runs the content processor, then seals the whole event with AES-GCM.
  - If no sealer is installed, it fails closed: content is stripped and the event is stored plain.
- Rows are deduplicated by their unique idempotency key.

### Edge transport

- **Outbox.** `microgateway/internal/plugins/agent_trace_capture.go` keeps its own outbox, separate from billing analytics (10 s, 500 events, 4 MiB chunks). It makes one last flush attempt on stop.
- **Hub ingest.** `grpc/agent_trace_ingest.go`:
  - checks the edge's namespace and each App's scope;
  - discards captures while tracing is off;
  - fails a capture-only pulse with `Unavailable`, so the edge retries.
- **Edge settings.** Edges receive in the config snapshot (`proto/common.proto`), only while tracing runs on the hub:
  - `AgentTracingKeys`: the HMAC key, encrypted like LLM keys and held in memory only.
  - `AgentTracingContentPolicy`: the global content settings and `assembled_export_active`.
- **Edge content.** `microgateway/internal/services/agent_tracing_content.go` builds the edge content pipeline from that policy plus App and resource overrides in the edge DB. Content is redacted on the edge, before it enters the pulse. Without a policy, the edge captures no content.

### Assembly (ENT, `enterprise/features/agenttracing/assembler`)

- **Lease.** Runs only on the holder of lease `agent_trace_assembler`.
- **Each pass** reads settled staged rows (default settle window 30 s) in batches of 500. For each row it:
  - assigns a session: declared, or R6-inferred from App + credential;
  - assigns a turn (Claude Code's: see below);
  - builds the spans;
  - runs correlation (`correlate/`, rules R1–R3; R4/R5 are Phase 2);
  - computes the rollups.
- **One transaction per batch.** Spans, links, payloads, agents, traces and sessions are written, and the staged rows deleted, together. Reads come first and writes after, so the pattern is safe on SQLite.
- **Set-based persistence (jyx.181).** A batch costs a fixed number of statements, not a few per session: 16 on Postgres for any number of sessions (0.032 per span at 500 events).
  - `prefetch.go` reads the batch's sessions by id and external id with IN lists, then, on Postgres, each session's open turn and latest span with one `CROSS JOIN LATERAL` query each (the same index-backed `ORDER BY ... LIMIT 1` per session, in one round trip).
  - Sessions and turns are written with multi-row upserts (`models.UpsertAgentTraceSessions` / `UpsertAgentTraceTraces`), the name join tables with multi-row insert-or-ignore.
  - SQLite, which has no round trips, keeps the open-turn and latest-span reads per session (two statements per extra session).
- **Purges and batch writes are serialised (jyx.182, `purgelock.go`).** A process mutex plus, on Postgres, an advisory lock: session-level for the whole purge or erasure, transaction-level in the batch write. The write transaction first locks the staged rows it consumed and the stored sessions it read (no-op updates); if any is gone, a purge ran since the batch read them, so the batch is dropped and its staged rows read again. A purge is therefore never undone by assembly. An inferred session's still-staged captures carry no session id and are not purged, so a later call can re-create the session; end-user erasure is the complete path.
- **`exported_at` belongs to the exporter.** The turn upsert writes every column except `exported_at`, which only the OTel worker sets, so re-assembling a turn never makes it export again.
- **Claude Code's turns (TAS-156, `claudeturns.go`).** With `CLAUDE_CODE_GATEWAY_HINT_HEADERS=1`, the prompt id is the turn, for sub-agents too, also when the turn has finished.
  - A side call (compaction or auxiliary) names no prompt. It belongs to the turn that started last before it; one before the first prompt belongs to the first prompt's turn.
  - Calls are assembled in about the order they end in, so a session's marks (`turn_mark`, `side_mark`) outlive the batch, and `settleTurns` moves side calls when a prompt call arrives late. The result doesn't depend on the batches.
  - A turn with only side calls is held (`turnstate.Held`: `in_progress` with an end) and not exported. After `TurnIdleTimeout` without a prompt it stays a turn of its own, one more than Coding sessions counts.
  - Ids and marks are kept for 7 days, or the metadata retention if shorter. `AGENT_TRACING_CORRELATION_KEY_TTL` doesn't apply.
- **Trace IDs of proxy logs (TAS-138, `logtraces.go`).** The gateway writes a log's `trace_span_id`, and its `trace_id` only when the client declared the trace. A pass beside the assembler gives each log the trace of the stored span with its App and span id, also after a span moved to another turn.
  - The assembler hands over spans it stored or moved. Logs that arrive after their span are read in the order they arrived, once they are a minute old.
  - A log whose transaction stays open for longer than that can be missed until the next leader, which goes back over the logs of the last 24 hours, newest first.
  - A log without a stored span keeps what it has. A step with very many logs delays the others.
- **CI gates** (`scripts/agent-tracing-bench-gate.sh`).
  - `TestAssemblerStatementsPerBatch`: on Postgres the count is independent of the session count and at most 0.05 statements per span.
  - `ci` (blocking, Enterprise with `DATABASE_URL`): a short soak gating at most 3 rows per span and, on Postgres, 0.05 statements per span; spans/s is reported only.
  - `soak` (manual or nightly, `make bench-agent-tracing-soak`): seeds about 4M spans, then runs 15 minutes at GOMAXPROCS=2 on a 2-CPU Postgres. Every 1-minute window must reach 2,000 spans/s, the last at least 80% of the first, with at least 5M spans stored. Measured on 2026-10-22: about 7,900 to 8,400 spans/s, 1.4 rows per span.
- **Background jobs.**
  - `CloseIdle` closes turns and sessions after their idle timeouts. A turn that asked for tools and never saw results is closed as `abandoned`.
  - `Retain` deletes, in chunks, rows past their retention. It runs every 10 min.
- **Correlation index.** `keystore.go` stores HMAC keys in the DB, with an LRU in front.

### Read, export, UI

- **Routes and handlers.** Routes are under `/api/v1/agent-tracing`. Core handlers are in `api/agent_tracing_handlers.go` and `api/agent_tracing_content_handlers.go`; ENT ones in `readapi.go`, `contentapi.go`, `previews.go` and `exportapi.go`.
  - Every response is `Cache-Control: no-store`.
  - Personal data, such as the end user or an external id, is sent only in POST bodies, never in URLs.
- **Filters `on_behalf_of` and `acting_agent` (TAS-138).** Exact, at most 255 characters. A session takes both together from its first call that has either (`assembler/batch.go`). `end_user`, `external_id` and `on_behalf_of` are accepted only in the body of `POST /sessions/query`; in the URL of either route, in any case, they answer 400 (`personalTraceParams`, in `api` and in the enterprise audit package). On the agent tracing routes, their values are left out of the request log and of an audit record's `url`. The UI keeps both out of the URL, so a reload clears them.
- **Links to coding sessions (TAS-156).** `services/agenttracing/links.go` and `models/call_trace.go` match usage records to spans one by one by App and span id, never by session id. `llm_chat_records.trace_span_id` holds the step; a record from before schema 108 finds it through its proxy log. Failover attempts share a span.
  - Routes: `GET /sessions/{id}/coding-sessions` and `GET /spans/{span_id}/coding-calls` here, `GET /analytics/coding-sessions/{id}/traces` and fields on `/calls` there. They need `traces` and `analytics` read; `/calls` leaves the fields out without `traces` read.
  - A missing link has a reason: `tracing_off`, `not_traced` (the call has a proxy log without a step id), `expired`, or `unavailable`, which also covers erased and unsampled calls.
  - Accepted: with `traces` and one of `analytics`, `proxy-logs`, `tool-decisions`, `compliance` or `agent-integrity` read, a pseudonym can be connected to a user (`compliance`: by user ID, for sessions with a tool rule event; `agent-integrity`: for sessions of an alert). An erasure leaves work units, usage records, proxy logs (without bodies), ledger rows, tool decisions and compliance events. Usage records and proxy logs keep the step, request and session ids, and proxy logs the trace id, next to the user. Tool decisions keep the session ID and the agent's IDs of the tool call and the turn next to the user, and compliance events of tool rules can keep the session ID. Each can match a call that was already exported, and so its `user.id` pseudonym; the docs tell admins to erase in the tracing backend too.
  - **Integrity alerts:** `AlertTraces` adds `agent_session_id`, `agent_span_id` or `trace_missing_reason` to `GET /integrity-alerts/{id}/sessions`, with `traces` read and tracing on. `GET /spans/{span_id}/integrity-alerts` is the way back (`traces` and `agent-integrity` read). An alert has one call per session (`integrity_alert_sessions.span_id`), so a call without an alert can still have had the version.
  - Every LLM span has `tyk.request.id`.
- **Governance facts in the header (TAS-156).** `SessionHeader.js` shows `governance` of `GET /analytics/coding-sessions/{id}` if the trace has exactly one coding session: see [CodingAgents.md](CodingAgents.md#sessions). Several are not mixed into one summary.
- **Context cost of a tool step (TAS-156).** `GET /spans/{span_id}/context-cost` (`api/agent_span_context_cost_handlers.go`; `traces` and `analytics` read) finds the coding session of the model call that asked for the tool, and returns its rows of `/tool-calls` from the context ledger, so nothing is calculated twice. Without rows, `missing_reason` says why. The step's tool call IDs are compared as the ledger's keyed fingerprint; neither the key nor the fingerprint is returned. A read covers a session's whole ledger and only a few run at once (503 with `Retry-After`), so the drawer waits 300 ms and cancels when the user moves on.
- **Content access is audited and fails closed.** Payload reads, previews, content search, exports and purges need the ENT audit trail to accept a record. If it doesn't: reads return 503, previews return `audit_unavailable`, and purges are refused.
- **Verification of `on_behalf_of` (TAS-119).** The session object (list, detail, JSON export) has `on_behalf_of_verification`, derived from the session's spans (`jsonv1/verification.go`, no column). Only calls for the session's own subject count, since a session that a client declares can hold calls for others. One such call that was not verified makes the session not verified; `verified` needs all of them to say so; otherwise it is absent, also for a session without stored spans (sampling). The list and the header mark the name (`Unverified.js`, with `sayMissing` for the absent case); the span drawer marks each span's own.
- **Declared names (TAS-119).** `end_user` is only ever what the client sent, so `end_user_verification` is a fixed `declared` whenever the session object has an `end_user` (`jsonv1/build.go`, no column), and `SessionUser.js` marks it even when the API doesn't say. When `end_user` equals `on_behalf_of`, the header shows one name with the mark of `on_behalf_of`. Agent names (`agent_names` in the list, `agents[]` with `declared` in the detail) come from the agent path or name the client declared, or from the harness its headers name. The list marks every one of `agent_names`, so only declared agents may be stored there; the DEVMODE import (`importNames`) keeps to that too. The sub-agent cards and the Markdown export mark by `declared`. The summary strip and the timeline lanes also say when a coding tool's type was verified on all its calls, by the rule of coding sessions (`agentVerificationModel.js`; the first lane also needs it of its calls without a known agent); the list doesn't know, so it says "(declared)" for a coding tool; inferred agents say "(inferred)". `acting_agent` comes from the token, the key or an auth plugin, never from a client's header.
- **Who a session was for (TAS-129).** User is `on_behalf_of`, else `end_user`, else a dash (`SessionUser.js`), never the App owner, who has a label and a filter of their own ("App owner", query parameter `user`). The header adds "End user" when it differs from `on_behalf_of`. The list's agents column shows `acting_agent` first and the declared agent names below it.
- **Export.**
  - JSON v1 is built in `jsonv1/`; its schema is `pkg/agenttrace/traceschema/agent-trace-v1.json`.
  - Markdown is built in `export/markdown.go`.
  - The export cap is 64 MiB.
- **UI.**
  - Pages: `AgentSessions.js` and `AgentSessionDetail.js`, called "Agent traces" in the UI. Paths (`/admin/agent-sessions`) and API names keep "session". `?span=<id>` opens a session at a step (`useLinkedSpan.js`).
  - Components (`components/agent-tracing/`): Transcript, Timeline, span drawer and find bar.
  - Span loading (`useSessionData.js`): pages are buffered and handed to the views at most every 250 ms. A session above 5,000 spans is windowed (`sessionWindow.js`): it loads only the spans of a window of whole turns (the API's `from`/`to`), opening on the first error turn or the latest turns; the strip draws the whole session from the detail's turn list.
  - Settings sections in the App and resource forms: `components/common/TracingSettingsSection.js`.
  - Nav entry: `api/nav.go`, shown only when `feature_agent_tracing` is set.
  - Captured Markdown never loads images or raw HTML (`CapturedMarkdown`).

### OTel export and metrics (ENT, `otelexport`)

- **Worker.** Exports turns that have ended under lease `agent_trace_export`, poll 5 s, 100 turns per pass. A turn ends when the model answers without asking for tools, when the session's next turn starts, or when `CloseIdle` closes it. It then waits until `AGENT_TRACING_TURN_IDLE_TIMEOUT` after its `ended_at` (its last call's end, or the start of the next turn if that ended it), because a background sub-agent goes on in the turn that the main answer ended. A late call holds the turn back only if it has finished and been assembled within that time. `traces.exported_at` marks turns already sent, and only the worker writes it; spans that join later are stored but not resent, so the export is not a complete audit record. `AGENT_TRACING_EXPORT_MAX_DELAY` is read and checked but has no effect; the worker logs a warning at start if it isn't `30s`.
- **Attribute names** all come from `mappings/genai-1.41.yaml`. The docs table is generated from it (`make agent-tracing-docs`) and checked in CI.
- **One call, one span.** The assembled LLM span is exported under the gateway span id. While export is active, the proxy leaves out its own live span for captured requests. Hub replicas set this when the worker starts; edges get it through `assembled_export_active` (jyx.90). An edge with `AGENT_TRACING_KEEP_LIVE_SPAN=true` keeps its live span under its own id, linked to the gateway span id, with metadata only (jyx.176). Without a client trace id, the live span and its link have the trace id that `beginRequestCapture` minted, and the assembled span has its turn's: only the span id matches. Only the first span of a turn also has a `provisional_context` link with the minted trace id.
- **`user.id`.** `AGENT_TRACING_EXPORT_USER_ID_MODE`: `hashed` (default, keys.PseudonymizeUserID), `raw` or `off` (jyx.173). Edges follow the hub's mode on live spans: the snapshot's `SpanUserIDPolicy` carries it and, when hashed, the derived pseudonym key encrypted with the Microgateway key (`grpc/span_user_id.go`, `microgateway/internal/services/span_user_id.go`; TAS-119). See `AgentIdentity.md`. On the assembled spans that Studio exports, `user.id` is the subject, else the declared `end_user`, else the session's user (`app.UserID`): the App owner, or the creator of a project-owned App for calls through AI Studio's own gateway. An edge gets `OwnerUserID()`, 0 for a project-owned App, so there is no such fallback there. A session with several subjects has no session-wide `user.id`. Without a subject nothing says which one it is; only `tyk.identity.subject.verification` = `verified` on the same span proves the user. Live spans carry the subject only (`identityspan.Attributes`).
- **Metrics.**
  - Core instruments: `metrics/agenttracing.go` and `metrics/agentmetrics.go`. The agent instruments of `agentmetrics.go` exist once per meter: one set on the meter `metrics.Init` registers (Prometheus) and one per meter the Enterprise OTLP exporter adds with `AddAgentMetricsMeter`. The two are kept apart (`agentPrimary`, `agentAdded`), so the exporter's meter may be added before or after `Init`, and a later `Init` replaces only its own set (6bg5.25: `Init` used to reset one shared list, and an exporter added before it kept the observable gauges but lost every counter and histogram). The instruments of `agenttracing.go` (`capture_dropped`, `export_attributes_dropped`, `queue_depth`) are on the Prometheus meter only.
  - The assembler records them after each commit.
  - Exporter entries with `signals: [metrics]` also push them over OTLP from every replica.

## Tables (`models/agent_trace.go`)

The tables are migrated with the analytics models. None uses `gorm.Model` or soft delete.

| Table | Holds |
|---|---|
| `agent_trace_sessions` | One conversation or job: App, team, user, end user, external id/source, declared/inferred, status, counters, tokens, cost, weakest confidence, content mode, retention. |
| `agent_trace_session_models` / `_tools` / `_agents` | Name join tables for list filters. |
| `agent_trace_traces` | One turn. PK (app_id, trace_id). Status, rollups, `exported_at`. |
| `agent_trace_spans` | One call: LLM inference, tool/MCP, datasource, plugin endpoint, gateway event, agent grouping, inferred client tool. Includes the parent edge with its confidence and rule. |
| `agent_trace_span_links` | caused_by, continues, subagent_of, retry_of, provisional_context and candidate links, each with confidence and rule. |
| `agent_trace_agents` | Declared or inferred agents, with rollups. |
| `agent_trace_payloads` | Captured content per part, AES-256-GCM sealed and bound to app, span, part and row. Has `expires_at`. |
| `agent_trace_correlation_keys` | HMAC key hashes for correlation. Has `expires_at`. |
| `agent_trace_capture_events` | D3 staging. Unique idempotency key. The event is sealed, or stored plain with its content stripped when no sealer is installed. |

Settings live in:
- `apps.tracing` (`models/agent_trace_settings.go`);
- `tracing_content_mode_max` on LLMs, tools and datasources;
- `llms.tracing_propagation_opt_out`.

Changing any of them needs `traces:write` (jyx.99).

## Cluster behaviour

- **Leased work:** `agent_trace_assembler` (assembly, idle closure, retention, the active-sessions gauge) and `agent_trace_export` (the OTel worker).
- **Every replica:**
  - embedded capture and staging;
  - edge pulse ingest;
  - the read, content and export API;
  - the content processor and override cache, invalidated by `system.*` events;
  - OTLP metric push;
  - the export-active flag.

## Known gaps

**Not built yet, by bead**
- `hashed` content mode (the UI offers it; it behaves as `metadata`), reference/inline content export, mirrors, and the `genai-dev-2026-10` profile: jyx.43.
- Correlation rules R4 and R5: .38, .39.
- Tree view: .40. Live SSE view: .41. Portal views: .42.
- OTLP JSON, an HTML report, bulk export: .44.
- Tyk Gateway MCP ops enrichment: .45.
- An OTLP receiver: .46.
- Studio Chat and agent-plugin tool capture: .47.
- Postgres partitioning: .48.
- Coverage panel: .49.
- Runaway-session alerts: .53.
- Licence expiry at runtime: .56.

**Behaviour today**
- Late inference results are not added as links.
- There is no OTel Collector nightly compatibility job.
- `tyk_tracing_capture_dropped`, `tyk_tracing_export_attributes_dropped` and `tyk_tracing_queue_depth` are on Prometheus only, not the OTLP meter.
- The hub bounds an edge's gateway events at ingest (jyx.171): it keeps only known types and outcomes, at most 64 per span, and drops an over-long name. Drops count as `tyk_tracing_capture_dropped{reason="edge_gateway_event_bounds"}`. The OTel export passes a stored `tyk.*` attribute only if `weaver/model/tyk.yaml` lists it.
- `owner_may_view_content` is held back until the Portal views (.42): the API refuses `true`, responses leave it out, and a stored `true` reads as `false` (jyx.175).
- Several configuration variables are parsed but not yet used. The operator guide lists the ones that work.
