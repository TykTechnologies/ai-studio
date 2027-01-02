# Agent Call Tracing (Enterprise)

Agent Call Tracing shows what an AI agent did, step by step. It is built from the traffic that already passes through the gateway: every LLM call, tool call, MCP call and datasource query. The gateway groups them into **sessions** (one conversation or job), **turns** (one user message or trigger and everything it caused) and **spans** (one call each).

You can then:

- read a session as a transcript or a timeline;
- export it as JSON or Markdown;
- send it to any OpenTelemetry (OTLP) backend, such as Langfuse, Datadog LLM Observability, Grafana Tempo or Honeycomb.

To see what coding agents cost, use Coding sessions instead. [Agent Traces and Coding Sessions](./agent-traces-and-coding-sessions.md) says when to use which, and how the two are linked.

The agent needs no SDK. Declaring a session and an agent name with a few request headers makes the traces sharper; see [Getting better traces](#getting-better-traces).

Available in **Enterprise Edition** only.

- **Community Edition** answers the tracing API with `402` and records nothing. Two propagation controls still work there: the baggage allowlist and the per-LLM trace context opt-out.
- **Enterprise Edition with tracing not started** (not enabled, or no key) answers `503`.

---

## How it works

1. **Capture.** For each call, the gateway records one event: the timing, App, user, model or tool, usage and cost, and the outcome of each gateway decision (filters, budgets, fallbacks, routing). If the content mode allows it, the event also holds the request and response content.
   - Content is processed on the gateway that saw it, before it is stored or sent anywhere: secrets stripped, redaction run, size capped.
   - This works the same in the gateway embedded in Studio and in edge gateways.
2. **Transport.**
   - The embedded gateway writes events to a staging table.
   - Edge gateways send them to Studio in their analytics pulse, every 10 seconds, in chunks of at most 4 MB.
   - Events are encrypted at rest from the moment they are staged.
3. **Assembly.** One Studio replica, the holder of the `agent_trace_assembler` lease, turns staged events into sessions, turns and spans, after a 30-second settle window. It also links calls that belong together (see [Correlation and confidence](#correlation-and-confidence)) and closes idle turns and sessions.
4. **Reading and export.** Admins see sessions under **Agents → Agent traces** in the admin UI. Optionally, the exporter sends turns that have ended over OTLP.

### What the gateway can and cannot see

The gateway sees what passes through it. Coverage depends on where your tools run.

| Where the work happens | What you get |
|---|---|
| LLM calls through `/llm/rest`, `/llm/stream`, `/ai/` (with each provider attempt), native API dispatch and Bedrock | Full LLM spans: model, tokens, cost, finish reasons, tool calls requested, and gateway decisions. |
| Tools, MCP servers and datasources served by Studio (`/tools/...`, the MCP shim, datasource queries) | Tool and datasource spans, linked to the LLM call that asked for them. |
| Edge plugin endpoints (`/plugins/...`) | A span for each call. The body is not parsed. |
| **Client-side tools**: tools the agent runs itself, such as shell, file edits or local MCP servers | **Inferred.** The gateway sees the model ask for the tool and later sees the result come back in the next request. It records an `inferred_client_tool` span between the two. Its duration is an upper bound (`tyk.duration.upper_bound`). When content is captured (`redacted` or `full`), the span shows the tool's arguments and result. They are cut from the request part already captured for the request that sent the result back, so they follow that part's content mode and never show more than it does. |
| **MCP servers behind a Tyk Gateway** that the agent calls directly | Inferred as client-side tools from the LLM traffic. Execution details from the Tyk Gateway are planned through the Tyk Pump integration. |
| **Studio Chat and agent plugins** | Not traced yet (Phase 2). |
| Calls that bypass the gateway | Not seen. |

A tool result sent back without its call's id is still linked. Gemini makes the id optional, Ollama has none, and some clients drop it (the AI SDK on Vertex). If the model's call in the request's history kept its id, the result takes it. Otherwise the result is matched to the call by tool name and arguments, as `strong` or `weak` (see [Correlation and confidence](#correlation-and-confidence)). A tool call with no id and no result before the turn ends is not recorded as abandoned.

---

## Turning it on

Set these on Studio and restart:

```bash
AGENT_TRACING_ENABLED=true
# Root key: 16 bytes or more. If unset, TYK_AI_SECRET_KEY is used.
# With neither set, tracing does not start.
AGENT_TRACING_KEY=env-specific-long-random-value
```

Once tracing runs, the **Agent traces** page appears in the admin UI, under **Agents**. Edge gateways start capturing when all of these hold:

- they run an Enterprise build;
- they have a valid licence;
- they run in hub-connected mode;
- their analytics pulse is loaded;
- `AGENT_TRACING_ENABLED=true` is set on the edge;
- Studio has tracing on (its configuration sync carries the content settings). While it does not, the edge captures nothing.

An edge sends captured content only over a verified TLS connection to Studio. With `EDGE_TLS_ENABLED=false` or `EDGE_SKIP_TLS_VERIFY=true` it sends metadata only: its spans show their content as dropped, with the attribute `tyk.content.withheld=edge_link_unverified_tls`, and the edge logs a warning at start. Enable verified TLS on the edge-to-Studio connection to capture content from edges.

Edges receive the content settings and the fingerprint key from Studio in their configuration sync. Studio sends the key encrypted with `MICROGATEWAY_ENCRYPTION_KEY`, and the edge holds it in memory only.

::: warning Edge trust
An edge's token (`EDGE_AUTH_TOKEN`) reaches one namespace: an edge token is bound to one, and the shared `GRPC_AUTH_TOKEN` serves the default namespace only (from 2.4.0). Within that namespace, anyone holding the token can register as any edge ID, receive the namespace's configuration with its secrets (the credentials are decryptable with `MICROGATEWAY_ENCRYPTION_KEY`, which every edge holds; plugin configuration, which is not treated as secret, needs only the token), and report captures and analytics for the namespace's Apps. Those captures then appear in Agent traces as that namespace's traffic. Treat each edge token as a secret for its namespace: see [Edge tokens and namespaces](/docs/edge-gateways#edge-tokens-and-namespaces).
:::

### Keys and rotation

The root key is never used directly. Studio derives two keys from it with HKDF-SHA256:

- an HMAC key for fingerprints and the correlation index;
- an AES-256-GCM key that seals captured content.

To rotate:

1. Set the new value in `AGENT_TRACING_KEY`.
2. Move the old one to `AGENT_TRACING_KEY_PREVIOUS`.

Data sealed under either key stays readable. Nothing re-encrypts old content, so keep the previous key until payload retention has passed. Only one previous key is supported.

### Permissions

| Permission | Allows |
|---|---|
| `traces:read` | Agent traces: lists, transcripts and timelines (metadata), search over names and metadata |
| `trace-content:read` | Reading captured content: payloads, previews, content search and exports with content. Marked sensitive. |
| `traces:execute` | Exports |
| `traces:delete` | Purging a session, erasing an end user |
| `traces:write` | Changing any tracing setting on an App, LLM, tool or datasource |

The default Viewer, Editor and Auditor roles do not include `trace-content:read`. Grant it deliberately.

End users, on-behalf-of subjects and external session ids may be personal data (an email address). Callers without `trace-content:read` see each one as a pseudonym: 32 hex characters from a keyed HMAC, stable for the same id. This applies to the list, session detail, search results and both export formats; the OTel export shows the same end-user pseudonym. Filtering by `end_user`, `on_behalf_of` or `external_id` still takes the real id and finds its sessions, and the answer stays pseudonymised. So someone with only `traces:read` who already knows a person's id, email address or session id can find that person's sessions and pseudonym. A pseudonym is not accepted as a filter. Studio users (`user_id`, the user's name) are the organisation's own accounts and are shown as they are.

A pseudonym can also be connected to a person by someone who has `analytics:read`, `proxy-logs:read`, `tool-decisions:read`, `compliance:read` or `agent-integrity:read` as well as `traces:read`. See [Privacy](./agent-traces-and-coding-sessions.md#privacy) for how, for other possible ways, and for which built-in roles can.

### Content access needs the audit trail

Every read of captured content is written to the [Audit Trail](/docs/audit-trail) **before** the content is returned. This covers payloads, previews, content search and exports, even exports without content. Purges are recorded the same way.

If the audit trail is disabled (`AUDIT_ENABLED=false`) or cannot accept a record:

- content reads, exports and purges answer `503` ("content access requires the audit trail");
- transcripts show metadata only, with a notice.

Two further rules apply:

- The audit middleware never stores request or response bodies of the tracing routes, even with detailed recording on.
- An end-user erasure is recorded by session ids and a keyed HMAC of the end user, never the plain value.

---

## Content capture

By default the gateway captures **no content**, only metadata: timing, tokens, cost, models, tool names and gateway decisions.

### Content modes

| Mode | What is stored for prompts, responses, tool arguments and results |
|---|---|
| `off` | Nothing. Error messages are kept, redacted and capped at 2 KB. |
| `metadata` | Structure only. For messages: roles and sizes. For tool arguments: the key names, with each value's type and size. For tool results: type and size. |
| `hashed` | Phase 2. Behaves as `metadata`. |
| `redacted` | The content, with secrets and identifiers stripped and the PII detectors applied (`[REDACTED:EMAIL]` and so on). |
| `full` | The content, with secrets and identifiers stripped. No PII detection. |

Secrets are stripped in every mode that keeps content. Field names such as `authorization`, `api_key`, `password`, `cookie`, `client_secret`, `private_key` and token fields are matched regardless of case or separators, including in nested JSON, `key=value` pairs and base64-encoded values.

Binary content is replaced by a reference unless `AGENT_TRACING_PAYLOAD_STORE_BINARY=true`.

### How the mode for a call is decided

1. Start from the App's content mode. An App without one uses the global default (`AGENT_TRACING_CONTENT_DEFAULT_MODE`).
2. Cap it at the global ceiling (`AGENT_TRACING_CONTENT_CEILING`). Nothing goes above the ceiling: not an App, not the default, not a request header.
3. A request may ask for a different mode with the `X-Tyk-Trace-Capture` header.
   - It can always **lower** the mode.
   - It can **raise** it only up to the request ceiling: the global `AGENT_TRACING_CONTENT_MAX_REQUEST_OVERRIDE`, or the App's ceiling if that is lower. It never goes above the global ceiling.
4. Cap the result by the resource's maximum: the LLM, tool or datasource **Maximum content mode**. This applies to a raised header too.
5. Cap that by `AGENT_TRACING_STORE_CONTENT_MODE_CAP`, the operator's hard limit.

When `AGENT_TRACING_CONTENT_CEILING` is not set, the ceiling is the higher of the default and the request ceiling. With the shipped settings that is `metadata`, so a header can still raise capture to `metadata`. At start-up, Studio logs the Apps whose own mode is above the default and that now capture at it. A default above the ceiling is lowered to the ceiling, with a warning.

A call that has no App, or whose App or settings cannot be read, captures no content, and no header can raise it.

### The content-mode matrix

These are the effective modes with the default global settings: default `off`, request ceiling `metadata`, store cap `full`.

| App content mode | Request header | Resource maximum | Stored as |
|---|---|---|---|
| inherit | none | none | `off` |
| inherit | `full` | none | `metadata` (the request ceiling) |
| `redacted` | none | none | `metadata` (the global ceiling) |
| `redacted` (ceiling `full`) | none | none | `redacted` (the App's own mode) |
| `redacted` (with the global default raised to `redacted`) | none | none | `redacted` |
| `redacted` (global default `redacted`) | `off` | none | `off` (a request can always lower) |
| `full` (global default `full`) | none | `metadata` | `metadata` (the resource cap) |
| `full` (global default `full`, store cap `redacted`) | none | none | `redacted` (the store cap) |

### Size limits

| Limit | Default | Variable |
|---|---|---|
| Per content part | 256 KiB | `AGENT_TRACING_PAYLOAD_MAX_PART_BYTES` (minimum 512) |
| Per span | 1 MiB | `AGENT_TRACING_PAYLOAD_MAX_SPAN_BYTES` |
| Shown in the UI | 2 MiB | `AGENT_TRACING_UI_MAX_PAYLOAD_VIEW_BYTES` |

When a part is truncated, its JSON stays valid and the cut is marked `…[truncated N bytes]`.

Stored content is compressed and sealed with AES-256-GCM. Each payload is bound to its App, span and part, so it cannot be moved between them.

---

## Configuration reference

All variables are read at start-up. An invalid value keeps the default and logs a warning, except that an invalid content mode (`AGENT_TRACING_CONTENT_CEILING`, `_CONTENT_DEFAULT_MODE`, `_CONTENT_MAX_REQUEST_OVERRIDE`, `_STORE_CONTENT_MODE_CAP`) is `off`. Lists are comma-separated, and `none` means an empty list.

### Studio (hub)

| Variable | Default | Purpose |
|---|---|---|
| `AGENT_TRACING_ENABLED` | `false` | Turns tracing on |
| `AGENT_TRACING_KEY` | `TYK_AI_SECRET_KEY` | Root key, 16 bytes or more |
| `AGENT_TRACING_KEY_PREVIOUS` | empty | The previous root key, during a rotation |
| `AGENT_TRACING_QUEUE_MAX_EVENTS` | `10000` | In-memory capture queue, events |
| `AGENT_TRACING_QUEUE_MAX_BYTES` | 64 MiB | In-memory capture queue, bytes |
| `AGENT_TRACING_CONTENT_CEILING` | the higher of the default and the request ceiling | Highest mode any App, default or request header may reach |
| `AGENT_TRACING_CONTENT_DEFAULT_MODE` | `off` | Content mode for Apps without their own; at most the ceiling |
| `AGENT_TRACING_CONTENT_MAX_REQUEST_OVERRIDE` | `metadata` | Highest mode `X-Tyk-Trace-Capture` may ask for |
| `AGENT_TRACING_STORE_CONTENT_MODE_CAP` | `full` | Highest mode ever stored |
| `AGENT_TRACING_REDACTION_DETECTORS` | `email,phone,payment_card,iban,us_ssn,jwt,bearer_token,api_key,private_key` | PII and secret detectors for `redacted` |
| `AGENT_TRACING_PAYLOAD_MAX_PART_BYTES` | 256 KiB | See [Size limits](#size-limits) |
| `AGENT_TRACING_PAYLOAD_MAX_SPAN_BYTES` | 1 MiB | |
| `AGENT_TRACING_PAYLOAD_STORE_BINARY` | `false` | Keep binary content instead of a reference |
| `AGENT_TRACING_MIN_LINK_CONFIDENCE` | `weak` | Weakest confidence used as a parent edge |
| `AGENT_TRACING_TOOL_MATCH_WINDOW` | `300s` | How long after a model asks for a tool its execution can match |
| `AGENT_TRACING_CLOCK_SKEW_TOLERANCE` | `2s` | Allowed clock difference between gateways |
| `AGENT_TRACING_TURN_IDLE_TIMEOUT` | `5m` | How long a turn may go without a call before it is closed, and how long an ended turn waits before it is [exported](#when-a-turn-is-exported) |
| `AGENT_TRACING_SESSION_IDLE_TIMEOUT` | `30m` | A session closes after this long without activity (per-App override) |
| `AGENT_TRACING_SESSION_MAX_DURATION` | `4h` | An inferred session this old continues in a new session at its next turn |
| `AGENT_TRACING_SESSION_MAX_SPANS` | `5000` | An inferred session with this many spans continues in a new session at its next turn |
| `AGENT_TRACING_TOOL_NAME_PREFIX_STRIP` | `mcp__{server}__,{server}__,{server}.` | Tool-name prefixes ignored when matching |
| `AGENT_TRACING_FORWARD_TYK_HEADERS` | `false` | Forward the `X-Tyk-*` tracing headers upstream. Only for AI Studio's own gateway: Microgateways never forward them |
| `AGENT_TRACING_BAGGAGE_ALLOWLIST` | `session.id` | W3C baggage keys forwarded upstream; `none` forwards none. Applies in every edition. |
| `AGENT_TRACING_METADATA_RETENTION_DAYS` | `30` | How long sessions, turns and spans are kept |
| `AGENT_TRACING_PAYLOAD_RETENTION_DAYS` | `7` | How long content is kept; never longer than metadata |
| `AGENT_TRACING_CORRELATION_KEY_TTL` | `24h` | Lifetime of correlation index entries. It does not apply to [Claude Code's turns](#turns-of-claude-code) |
| `AGENT_TRACING_STORE_SAMPLE_RATE` | `1.0` | Share of sessions stored, decided per session |
| `AGENT_TRACING_EXPORTERS_FILE` | empty | OTel exporters file; empty means no export |
| `AGENT_TRACING_EXPORT_SEMCONV_PROFILE` | `genai-1.41` | Attribute mapping profile, or a path to a mapping YAML. An unknown profile name falls back to the default with a warning; an unreadable file turns export off. |
| `AGENT_TRACING_EXPORT_AGENT_SPAN_MODE` | `tyk` | `semconv` names declared agents `invoke_agent {name}` |
| `AGENT_TRACING_EXPORT_GATEWAY_EVENTS` | `events` | `spans` exports gateway decisions as child spans instead of span events |
| `AGENT_TRACING_EXPORT_CONTENT` | `none` | Phase 2: `reference` and `inline` are not built yet. They log a warning and export metadata only. |
| `AGENT_TRACING_EXPORT_MAX_ATTRIBUTE_BYTES` | `16384` | Longest exported attribute value |
| `AGENT_TRACING_EXPORT_MAX_DELAY` | `30s` | No effect any more. It is still read and checked, so an existing setting does no harm. A value other than `30s` logs a warning at start. See [When a turn is exported](#when-a-turn-is-exported) |
| `AGENT_TRACING_EXPORT_INFERRED_SESSION_AS_SESSION_ID` | `true` | Put inferred sessions' ids in `session.id` |
| `AGENT_TRACING_EXPORT_CONVERSATION_ID_FALLBACK` | `never` | `inferred` also fills `gen_ai.conversation.id` from inferred sessions |
| `AGENT_TRACING_EXPORT_USER_ID_MODE` | `hashed` | How the end user is sent as `user.id`: `off`, `hashed` (a keyed pseudonym) or `raw`; see [Privacy](#privacy-and-erasure). The earlier `AGENT_TRACING_EXPORT_INCLUDE_USER_ID` still applies when this is unset: `true` means `raw`, `false` means `off`. |
| `AGENT_TRACING_METRICS_INCLUDE_APP_ID` | `true` | Add `tyk.app.id` to the metrics |
| `AGENT_TRACING_METRICS_EXPORT_INTERVAL` | `30s` | OTLP metric push interval |
| `AGENT_TRACING_UI_MAX_PAYLOAD_VIEW_BYTES` | 2 MiB | Largest content shown in the UI |

### Edge gateways

Edges read only the variables below. Everything else comes from Studio.

| Variable | Default | Purpose |
|---|---|---|
| `AGENT_TRACING_ENABLED` | `false` | Turns capture on |
| `AGENT_TRACING_QUEUE_MAX_EVENTS`, `AGENT_TRACING_QUEUE_MAX_BYTES` | as on Studio | Capture queue |
| `AGENT_TRACING_FLUSH_INTERVAL` | `10s` | How often captures go to Studio |
| `AGENT_TRACING_FLUSH_MAX_EVENTS` | `500` | Events per flush |
| `AGENT_TRACING_CHUNK_MAX_BYTES` | 4 MiB | Largest chunk per pulse; values over 8 MiB fall back to the default |
| `AGENT_TRACING_BAGGAGE_ALLOWLIST` | `session.id` | As on Studio |
| `AGENT_TRACING_KEEP_LIVE_SPAN` | `false` | Keep this edge's own OTel span for captured calls while Studio exports assembled spans; see [How export runs](#how-export-runs) |
| `AGENT_TRACING_COMPAT_HEADERS`, `AGENT_TRACING_HARNESS_SESSION_HEADERS` | as on Studio | Declared-context sources the edge reads |
| `AGENT_TRACING_PROPAGATE_LLM_PROVIDERS`, `AGENT_TRACING_PROPAGATE_HTTP_UPSTREAMS`, `AGENT_TRACING_PROPAGATE_MCP` | `true` | Outbound trace context, as on Studio |
| `AGENT_TRACING_OPENAI_CLIENT_REQUEST_ID` | `true` | As on Studio |
| `AGENT_TRACING_MAX_STREAM_BUFFER_BYTES` | 1 MiB | As on Studio |

### Per App

Open an App and expand **Tracing**. Any field left on *Inherit* uses the global value.

| Setting | Meaning |
|---|---|
| Tracing | *Off* stops capture for the App entirely: nothing of its traffic is recorded. |
| Content mode | The App's content mode; it can only lower the global default |
| Highest mode a request may ask for | The App's request ceiling; it can only lower the global one |
| Session idle timeout | 1m to 168h |
| Keep captured content (days) | 0 to 365, never longer than metadata retention |
| Let the App's owner view captured content in the Portal | Takes effect with the Portal trace views (Phase 2) |

### Per LLM, tool and datasource

Each LLM, tool and datasource has a **Tracing** section:

- **Maximum content mode** caps what is captured of calls to it, whatever the App asks for.
- LLMs also have **Don't send trace context to this provider**, which stops `traceparent`, `tracestate` and baggage going to that LLM. This works in every edition.

Changing any tracing setting needs `traces:write`. Without it the sections are read-only.

---

## Sessions, turns and spans

### Sessions

- **Declared:** the client names the session with a header (see [Getting better traces](#getting-better-traces)). Every call with the same id in the same App joins it.
- **Inferred:** without a declared id, calls are grouped by the App's credential, or else by the user. This is one rolling session per credential, ending after the session idle timeout. Concurrent agents on the same App credential share it, so declare sessions when several agents share an App.

A session closes after its idle timeout, and a later call reopens it.

**Who a call was for.** The span records `on_behalf_of` (the user the call was for) and `acting_agent` (the agent that made it, or else the OAuth client) when the call's identity names them. They come from a token, an auth plugin, or a key: a personal key or a project member's key names its user, and an agent's key names the agent. On a Microgateway, `on_behalf_of` can also be the name in the `X-Tyk-User-Id` header, which nothing checked.

**So don't take `on_behalf_of` as proven.** The span attribute `tyk.identity.subject.verification` says how it was established: only `verified` was checked, `asserted` is the word of an agent that [may name its user](./agent-identity.md#let-an-agent-name-the-user-it-acts-for), and `declared` is the word of the client or an auth plugin.

AI Studio marks a name that was not verified: "(asserted by the agent)", "(declared, not verified)" or "(not verified)". A proxy log entry or a span that doesn't record how the name was established has no mark. A session is marked as soon as one of its calls for that user was not verified; calls for other users in the same session do not count. The sessions list, the session detail and the JSON export say so in `on_behalf_of_verification`. "(verification not recorded)" means that AI Studio doesn't know how the name was established, for example because the session was recorded before 2.4, its calls went through an older Microgateway, or its calls were not stored because of sampling.

**Names the client declared.** Some names on a session are only the client's own word. AI Studio marks them "(declared, not verified)":

- **The end user**, also when it is shown as a pseudonym. The session API and the JSON export say `declared` in `end_user_verification`. The exception is an end user who is also the `on_behalf_of` user: the name is shown once, with the mark of the `on_behalf_of` user, if it has one.
- **Agent names** from the `X-Tyk-Agent-Name` or `X-Tyk-Agent-Path` header, from the [compatible header](#compatible-headers) `Helicone-Session-Path`, from baggage, or of a coding tool recognized by its request headers, unless its type was verified (see below). The mark is on the sessions list, the session's summary, the timeline, the sub-agents in the transcript and the Markdown export. The JSON export has `declared` on each agent.

**Claude Code, Codex and OpenCode can be verified.** The session's summary and the timeline show "(verified)" when a sign-in token or a registered agent's credential established the [agent type](./coding-agents.md#which-agent-type-wins) on every model call of the agent and its sub-agents. This verifies the agent type of the credential, not which program made the call. The first lane of the timeline can also hold calls that name no agent; it is marked verified only if those calls are too. While a page shows only part of a session, it says "(verified in the loaded steps)", and without any stored call "(verification not known)". The sessions list can't tell, so it says "(declared)": open the session to see. The Markdown export always says "(declared, not verified)".

A name the client declares never replaces the acting agent, which comes from the call's token or key, or from an auth plugin.

A session takes its `on_behalf_of` and `acting_agent` together, from its first call that has either, so one of them can stay empty. Later calls don't change them. It keeps the first end user in the same way. The session detail shows the `on_behalf_of` name as **User** and the agent as **Acting agent**, and the span drawer shows each span's own. `on_behalf_of` is personal data and is treated like the end user (see [Privacy and erasure](#privacy-and-erasure)); `acting_agent` is an agent id and is shown as stored.

An agent that is never idle for that long (a bot working through a queue) would stay in one inferred session indefinitely. So an inferred session that reaches `AGENT_TRACING_SESSION_MAX_DURATION` (4 hours) or `AGENT_TRACING_SESSION_MAX_SPANS` (5,000 spans) closes at its next turn, and the following calls start a new inferred session. A turn is never split. The session detail links each part to the one before and after it (**Continued from** / **Continues in**). Declared sessions are never split: the client chose their id.

### Reading a large session

A session with more than 5,000 spans opens on a window of whole turns: around its first turn with an error, or else on its latest turns. The timeline strip still shows the whole session, drawn from its turns. Drag on the strip, or use **Earlier** and **Later**, to load another part; find searches the whole session and moves the window to a match. A range with more than 5,000 spans loads only its first 5,000, and the strip says so.

### Turns

A turn starts when the model is called without tool results: a new user message or trigger. It continues through the calls that bring tool results back, and ends when the model answers without asking for tools.

| Turn status | Meaning |
|---|---|
| `ok` | The model answered without asking for more tools |
| `error` | The final call failed |
| `abandoned` | The model asked for tools and no result came back before the turn idle timeout |
| `in_progress` | Still open |

If the client sends a W3C `traceparent`, its trace id is the turn and is never split.

#### Turns of Claude Code

With its [hint headers](./coding-agents.md#turn-on-claude-code-s-hint-headers) on, Claude Code names the prompt that each call belongs to. That prompt is then the turn, for its sub-agents too. A coding session shows the same turns, with the exceptions below, under **Turns** on its [Context cost](./coding-agent-context-cost.md#look-at-a-session) tab, if the context ledger is on.

- **Without the hint headers, there can be more turns than prompts.** Each call without tool results then starts a turn, also a side request such as the one for a title. Calls of sub-agents don't.
- **A turn is not always something a person typed.** Claude Code can start one itself, for example when a sub-agent in the background finishes.
- **Compaction and side requests**, such as the one for a title, name no prompt. They belong to the turn that started last before them, or else to the turn of the first prompt.
- **A turn can look very long.** A compaction joins the turn before it even if that ended long ago, so a turn can show a duration of a day.
- **One turn more than under Context cost:** if a session starts with side requests and no prompt follows within `AGENT_TRACING_TURN_IDLE_TIMEOUT`, they keep a turn of their own. Until then this turn is `in_progress` and is not exported.
- **A side request that overlaps the next prompt** can appear one turn apart in the two views. The session's totals are the same.
- **A resumed session** finds its earlier turns for 7 days, or for `AGENT_TRACING_METADATA_RETENTION_DAYS` if that is shorter.

### Correlation and confidence

The gateway links calls that belong together and records how sure it is.

| Confidence | Meaning |
|---|---|
| `declared` | The client said so: `traceparent`, or `_meta.traceparent` on an MCP call |
| `exact` | Matched by id: a `tool_call_id` coming back in the next request, a `previous_response_id`, or a gateway retry or fallback |
| `strong` | A tool execution, or a tool result sent back without its call's id, matched to the call that requested it by name and arguments, with a single candidate |
| `weak` | Name-only matches, several candidates (the nearest is chosen and the others kept as *candidate* links), or matches across a key rotation |

Each link also records its rule, for example `tool_call_id`, `mcp_name_args`, `mcp_name_only` or, for a result without an id, `result_name_args` and `result_name_only`.

- A parent below `AGENT_TRACING_MIN_LINK_CONFIDENCE` is kept as a candidate link instead of a parent.
- The session shows its weakest link in the **Correlation quality** bar.

---

## Getting better traces

The gateway works without any help, but a few headers let it group calls exactly instead of inferring.

### Recommended headers

| Header | Sets | Limits |
|---|---|---|
| `traceparent`, `tracestate` | Trace id and parent span (W3C). The trace is one turn and never split. | W3C format |
| `X-Tyk-Session-Id` | The session | Printable ASCII, 200 characters |
| `X-Tyk-Session-Name` | A display name for the session | 120 characters |
| `X-Tyk-Agent-Name` | The agent making the call | 120 characters |
| `X-Tyk-Agent-Path` | The agent's place in a hierarchy, such as `/planner/researcher` | Starts with `/`, up to 16 segments of 120 characters, 512 bytes |
| `X-Tyk-Agent-Id` | A stable agent id | ASCII, 200 |
| `X-Tyk-User-Id` | The end user the agent acts for. A Microgateway can be set to refuse a name the caller [may not give](./agent-identity.md#let-an-agent-name-the-user-it-acts-for) | 200 characters |
| `X-Tyk-Trace-Id`, `X-Tyk-Span-Id`, `X-Tyk-Parent-Span-Id` | Trace context when you cannot send `traceparent` | 32 and 16 lowercase hex |
| `X-Tyk-Trace-Capture` | Ask for a content mode for this request | `off`, `metadata`, `hashed`, `redacted`, `full`, within the ceiling |

A header sent twice, or with an invalid value, is ignored.

By default, the `X-Tyk-*` headers are removed before the request goes upstream.

### Compatible headers

Clients already instrumented for other gateways need no changes:

| Family | Headers |
|---|---|
| Helicone | `Helicone-Session-Id`, `Helicone-Session-Name`, `Helicone-Session-Path` (agent path) |
| Portkey | `X-Portkey-Trace-Id`, `X-Portkey-Span-Id`, `X-Portkey-Parent-Span-Id` (non-W3C ids are hashed; the original is kept as `tyk.external.trace_id`) |
| OpenRouter / OpenCode | `X-Session-Id` |
| Bifrost | `X-Bf-Session-Id` |
| Agent Router | `Agent-Session-Id` |
| Amazon Bedrock AgentCore | `X-Amzn-Bedrock-Agentcore-Runtime-Session-Id` |
| Cloudflare AI Gateway | `Cf-Aig-Otel-Trace-Id`, `Cf-Aig-Otel-Parent-Span-Id` |

The gateway also recognises these:

- **W3C baggage keys:** `session.id`, `gen_ai.conversation.id`, `user.id`, `gen_ai.agent.name`, and `tyk.agent.parent` (which builds an agent path).
- **Request body fields:** `conversation`, `metadata.session_id` and `user`.
- **Coding agents**, by their own session headers:
  - Claude Code 2.1.0 and later;
  - Codex CLI 0.160.0 and later;
  - OpenCode 1.18.0 and later.

  Their sessions and costs are also available without tracing. See [Coding Agents](./coding-agents.md).

### Precedence

- **Trace id and parent span:** the first of these that is present wins:
  1. MCP `_meta.traceparent` (MCP calls only)
  2. `traceparent`
  3. `X-Tyk-Trace-Id` / `X-Tyk-Parent-Span-Id`
  4. Portkey
  5. Cloudflare
- **Session:**
  1. `X-Tyk-Session-Id`
  2. compatible headers
  3. baggage
  4. body fields
  5. coding-agent headers

  Explicit headers win over baggage, because baggage travels ambiently across services and must not override a sub-agent's own header.
- **Session name, end user, agent name and agent path:** the `X-Tyk-*` header first, then the compatible header, then baggage, then the body.

### Example

```bash
curl https://studio.example.com/llm/rest/my-llm/v1/chat/completions \
  -H "Authorization: Bearer $APP_KEY" \
  -H "traceparent: 00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01" \
  -H "X-Tyk-Session-Id: ticket-48213" \
  -H "X-Tyk-Agent-Path: /triage/researcher" \
  -d '{"model": "gpt-4o", "messages": [...]}'
```

---

## Reading traces

**Agent traces** in the admin UI lists sessions with filters for:

- time, App, App owner, status and source;
- models, tools and agents;
- errors, cost, tokens and duration;
- the session's external id, the end user, the user and the acting agent.

**User** and **Acting agent**, under **More filters**, find the sessions with this [`on_behalf_of` user or acting agent](#sessions). They match the whole value, and case matters. For a session of several people, that is the first one only.

- **If the User filter finds nothing, try End user.** The **User** column shows the end user when a session has no `on_behalf_of` user, but the **User** filter doesn't search end users.
- **Reloading the page or going back clears both filters**, and the list shows all sessions again. AI Studio keeps these values out of the page's address on purpose.

**User** is who the session was for: the [`on_behalf_of` user](#sessions), or else the end user the client declared. It is a dash when neither is known. The person who owns the App is shown separately, as **App owner**. The session detail also shows the declared end user, as **End user**, when it differs from the `on_behalf_of` user. The agents column shows the acting agent first, and below it the agent names the client declared, [marked as such](#sessions).

A session opens as:

- **Transcript:** the conversation, with tool calls and results inline, and gateway decisions as chips. A session captured with content mode `off` or `metadata` shows its structure, timing, tokens and cost, and a notice says how to capture content (see [Content modes](#content-modes)).
- **Timeline:** every span on a time axis, one labelled row per span, with each provider attempt. Zoomed in, it lists only the spans in view. **‹ Turn** and **Turn ›** step through the turns, and a session (or selected time range) with more than 20 turns or 200 spans opens on its first turn; **Fit** shows all of it. When more than 20 turns are in view, each lane shows its turns as bars instead of individual spans; click one to open that turn. With a time range set, the timeline's axis is the range, and an orange cursor on the activity strip marks the part of the session the timeline shows. Ctrl/⌘-scroll zooms; Shift-scroll, a sideways swipe or the scrollbar under the timeline pans; a drag selects a time range.

If you also have `analytics` read, a trace with one coding session shows [the rules the session ran under](./agent-traces-and-coding-sessions.md#the-rules-a-session-ran-under) in its header, and the details of a tool step show [what its result cost in context](./agent-traces-and-coding-sessions.md#context-cost-of-a-tool-step). With `tool-decisions` read, you also see [where the tool rules denied a call or asked](./agent-traces-and-coding-sessions.md#tool-decisions-in-a-trace), if the `tyk-ai` hook runs on the developers' machines.

### Gateway decisions

A call's gateway decisions are child spans of it, shown as chips in the transcript:

| Decision | What it records |
|---|---|
| Attempt, fallback | Each provider attempt of an `/ai/` or failover call, and why the gateway moved to the next one |
| Guardrail | A guardrail that found something: blocked (`denied`), quarantined, redacted or a tool definition removed (`modified`), or only logged or alerted (`allowed`). It names the guardrail and lists the detectors and where they matched, for example `injection.instruction_override in tool_result (search_kb); quarantine`, with one such part per action taken, strongest first. The matched text is never recorded. Compliance events hold the full finding, the judge's verdict and the request id. The event's **Compliance event** link opens them on the Compliance page's Filter Events tab (with `compliance:read`; otherwise the request id is shown to search for). A guardrail that finds nothing records nothing |
| Filter | A script filter that blocked the call, by name |
| Budget, rate limit | A budget or [rate limit](rate-limiting.md) rule that refused the call, by name (rate limits: Microgateways) |

When several guardrails are attached, each sees the request as the one before it left it. So when a guardrail quarantines a tool result, a later guardrail sees only the placeholder and records nothing.

A call the gateway refused before any vendor saw it still shows what was asked: the model, the LLM and the request, subject to the content mode. It has no response, tokens or cost.

A drag on the activity strip above the views sets a time range that filters every view. Drag its edge handles (or focus one and use the arrow keys, Shift for bigger steps) to move the start or end, and drag the range itself to move it.

The find bar searches names and metadata. With `trace-content:read` it also searches captured content, and that search is audited.

Captured text renders as plain Markdown:

- images are never loaded;
- raw HTML is never rendered;
- links show their target.

### Request ID and proxy log

Every model call has the gateway's [request ID](./proxy.md#request-ids), whether or not a guardrail acted. The details of the call show it under **Request log**, with **View log** if you have `proxy-logs:read` and `apps:read`. In the API and the OpenTelemetry export it is `tyk.request.id`.

The other way round, the proxy log API returns the call's trace ID and step ID. See [Request IDs](./proxy.md#request-ids).

### API

All routes are under `/api/v1/agent-tracing` and answer with `Cache-Control: no-store`. Personal data, such as an end user or external session id, goes only in POST bodies, never in URLs.

| Route | Permission |
|---|---|
| `GET /sessions`, `POST /sessions/query` | `traces:read` |
| `GET /sessions/{id}`, `GET /sessions/{id}/spans`, `POST /sessions/{id}/search` | `traces:read` (previews and content matches also need `trace-content:read`) |
| `GET /traces/{trace_id}?app_id=`, `GET /spans/{span_id}?app_id=` | `traces:read` |
| `GET /spans/{span_id}/payloads/{part}?app_id=` | `trace-content:read` |
| `GET /sessions/{id}/export`, `GET /traces/{trace_id}/export?app_id=` | `traces:execute` |
| `DELETE /sessions/{id}`, `POST /purge` | `traces:delete` |
| `GET /sessions/{id}/coding-sessions`, `GET /spans/{span_id}/coding-calls?app_id=`, `GET /spans/{span_id}/context-cost?app_id=` | `traces:read` and `analytics:read`; see [Agent Traces and Coding Sessions](./agent-traces-and-coding-sessions.md#api) |
| `GET /sessions/{id}/tool-decisions` | `traces:read` and `tool-decisions:read` |
| `GET /spans/{span_id}/integrity-alerts?app_id=` | `traces:read` and `agent-integrity:read` |
| `GET /config` | `traces:read` |

`acting_agent` is a filter of both `GET /sessions` and `POST /sessions/query`. It can have at most 255 characters, and so can each of the three filters below.

**`end_user`, `external_id` and `on_behalf_of` can be personal data, so send them only in the body of `POST /sessions/query`.** In the address of either request they answer `400`, in upper or lower case. If a client sends one there anyway, AI Studio leaves its value out of its request log and out of the `url` of the [audit record](./audit-trail.md). Audit records from before the upgrade to 2.4 keep their `url` until the audit trail's retention deletes them.

### Exports

| Format | Details |
|---|---|
| `format=json` (default) | Type `application/vnd.tyk.agent-trace+json; v=1`, following the [agent-trace v1 schema](/schemas/agent-trace-v1.json) |
| `format=markdown` | A readable transcript, up to 512 KiB |

- `content=true` includes captured content only for callers with `trace-content:read`.
- The `X-Tyk-Export-Content` response header says whether content is `included` or `not-included`.
- Exports over 64 MiB are refused.

Not built yet (Phase 2): OTLP-JSON and HTML exports, asynchronous bulk export, and a live view.

---

## OpenTelemetry export

Point `AGENT_TRACING_EXPORTERS_FILE` at a YAML file:

```yaml
exporters:
  - name: tempo
    protocol: grpc                 # grpc (default) or http/protobuf
    endpoint: tempo.internal:4317
    tls: { ca_file: /etc/ssl/tempo-ca.pem }
    signals: [traces, metrics]     # metrics also pushes the agent metrics
  - name: langfuse
    preset: langfuse
    endpoint: https://cloud.langfuse.com
    auth:
      basic_user: env:LANGFUSE_PUBLIC_KEY
      basic_pass: env:LANGFUSE_SECRET_KEY
  - name: datadog
    preset: datadog_llmobs
    endpoint: https://otlp.datadoghq.com
    auth: { api_key: file:/run/secrets/dd_api_key }
    sample_rate: 0.25
```

Entry keys:

| Key | Default | Purpose |
|---|---|---|
| `name` | required | Unique name, used in the metrics |
| `preset` | `generic` | `langfuse` or `datadog_llmobs` set protocol, path, headers and auth |
| `protocol` | `grpc` | `grpc` or `http/protobuf` |
| `endpoint` | required | `host:port` or an `http(s)://` URL for gRPC, a URL for HTTP; never with `user:pass@` |
| `tls` | system roots | `ca_file`, `cert_file`, `key_file`, `insecure` |
| `headers`, `auth` | none | Values may be `env:NAME` or `file:/path` |
| `compression`, `timeout` | `gzip`, `10s` | For traces, `timeout` is added to the time for retries; see [If the collector is down](#if-the-collector-is-down) |
| `sample_rate` | `1.0` | Share of sessions exported; a session is exported whole or not at all |
| `batch`, `retry` | SDK defaults, `1m` | `max_export_batch_size` (512), `max_queue_size` (2048), `schedule_delay`; `retry.max_elapsed`. See [If the collector is down](#if-the-collector-is-down) |
| `signals` | `[traces]` | Add `metrics` to push the agent metrics; generic preset only |
| `metrics_endpoint` | derived | Defaults to the endpoint, with `/v1/traces` swapped for `/v1/metrics` |
| `core_metrics` | `false` | With `signals: [metrics]`: push Studio's core metric set too (see below) |
| `allow_insecure_credentials` | `false` | See below |

What each preset sets:

| Preset | Protocol | Path | Auth | Extra headers | Also |
|---|---|---|---|---|---|
| `langfuse` | OTLP/HTTP | `/api/public/otel/v1/traces` | Basic, from `basic_user` and `basic_pass` | `x-langfuse-ingestion-version: 4` | Always sets `session.id`, so Langfuse groups sessions |
| `datadog_llmobs` | OTLP/HTTP | as given | `api_key`, sent as `dd-api-key` | `dd-otlp-source: llmobs` | |

**Credentials never go in clear.** An entry with credentials and an `http://` endpoint or `tls.insecure` is refused unless `allow_insecure_credentials: true` is set. Credentials here means `auth` values, or headers such as `Authorization`, `x-api-key`, `dd-api-key` or any name containing token or secret. Keep secrets out of the file itself by using `env:` or `file:` references.

**Core metrics through an entry.** With `core_metrics: true` (and `metrics` in `signals`), the entry receives all of Studio's core metrics (`aistudio_*`, the `gen_ai.*` instruments and the agent metrics), the same set the standard `OTEL_EXPORTER_OTLP_*` variables push. The agent metrics then come through the core metric set, so the entry gets each metric once. Entries without the key get the agent metrics only. It applies to Studio: edge gateways push their core metrics through the `OTEL_*` variables. Do not point an entry with `core_metrics` at the same collector as `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT`: both push, and the collector receives every metric twice. With an embedding host's own MeterProvider the key is ignored, with a warning.

A bad exporters file turns export off, not tracing.

**Resource.** Exported spans and agent metrics carry `service.name` (`tyk-ai-studio`), `service.version`, `service.instance.id` (the exporting Studio node), `tyk.edition` (`ent`) and `tyk.plane` (`control`). These are the same resource attributes as Studio's own traces. As for those, `OTEL_SERVICE_NAME` and `OTEL_RESOURCE_ATTRIBUTES` override or extend them.

#### How export runs

- One replica exports, the holder of the `agent_trace_export` lease.
- A turn is exported once, [after it has ended and been quiet for a while](#when-a-turn-is-exported). Calls that join it later are stored, but not exported.
- The exported LLM span carries the gateway span id the provider already saw as its parent. The trace id is the same only if the client sent one. Otherwise the gateway makes up a trace id for the call, which the provider sees, and the exported span has the trace id of its turn. The span id matches for every call. Only the first span of a turn also has a link with the gateway's trace id (`tyk.link.type` is `provisional_context`).
- While export runs, Studio and edge gateways leave out their own live proxy span for captured calls, so each call appears once.
- An edge that sends its own OTel spans to a **different collector** than Studio's export (a regional backend, say) would then get nothing for captured calls. Set `AGENT_TRACING_KEEP_LIVE_SPAN=true` on that edge: it keeps its live span, under its own span id and with a link that has the span id of the assembled span, carrying metadata only. If the client sent no trace id, the kept span and its link have the gateway's trace id, not that of the assembled span: [join the two](./coding-agent-repository-cost.md#in-traces) by the span id in the link. The kept span has no failover or fallback attributes; the assembled span carries those. Do not set it when the edge and Studio export to the same collector, or each call appears twice.

#### If the collector is down

AI Studio repeats a failed export of traces for up to `retry.max_elapsed`, one minute by default. `0` also means one minute, so retries can't be turned off. Model calls go on as usual.

- **A short outage usually loses nothing.** In our tests with the default settings, an outage of about 30 seconds lost nothing, one of 45 seconds usually nothing, and one of 55 seconds lost spans. Don't count on the full minute: the waits between attempts grow to up to 30 seconds, so the last attempt can come well before it is over.
- **After a longer outage, the spans of that export are missing in your backend.** AI Studio logs the failure, counts it in `tyk_tracing_export_failures_total` and doesn't send them again. The traces stay in AI Studio.
- **When the collector is back, the first spans can take about half a minute to arrive.** An export that is waiting for its next attempt goes first, and newer ones wait behind it. In our test, after an outage of about 3 minutes, they took up to 25 seconds, and no turn exported after the collector's return was lost.
- **New spans wait in a queue meanwhile,** 2,048 for each exporter by default. What doesn't fit is dropped, and **that is not logged**. By our calculation, the default is enough for about 29 new spans a second (2,048 spans over the 70 seconds that one export can take). If you have more, raise `batch.max_queue_size`.
- **One export can take `retry.max_elapsed` plus `timeout`,** 70 seconds by default. A collector that accepts the connection but never answers can hold an export for that long.
- **When AI Studio stops,** it waits at most 10 seconds in total for its trace exporters. Spans that are still waiting then are lost.

#### When a turn is exported

A turn is exported once, as a whole, when it has ended **and** has had no new call for `AGENT_TRACING_TURN_IDLE_TIMEOUT` (5 minutes by default). A turn ends when:

- the model answers without asking for tools;
- the session's next turn starts;
- it has had no call for that same time.

So a turn usually reaches your tracing backend a little over 5 minutes after its last call. It takes longer when the session's next turn ended it, because the wait then starts at that next turn. In AI Studio you see its calls sooner. The wait is there because a turn can go on after the main answer: a Claude Code sub-agent in the background keeps making calls in the turn that started it.

::: warning The export is not a complete audit record
Calls that join a turn after it was exported are stored in AI Studio but not exported. The traces in AI Studio have these calls, but they aren't a complete audit record either: sampling, a full capture queue, retention and purges leave calls out.
:::

A call can join a turn that was already exported when it finishes too late for the wait, and the client names its turns (Claude Code's prompt ID, Codex's turn ID or a client trace). Examples are:

- a long tool run, or an agent that waits for a permission;
- a background sub-agent that was silent for that long, or that makes a long call after a shorter pause;
- Claude Code's `/compact`, long after the answer;
- a client that uses a turn ID again.

With other clients, such a call starts a new turn, which is exported.

**Changing the timeout.** A shorter one exports turns sooner, but more late calls are missing from the export. A longer one catches later calls, but every turn arrives later.

- The setting also decides when AI Studio closes a turn that is still waiting, for example for a tool result. So it changes how such turns appear in AI Studio too.
- A call counts once it has finished and been assembled, about 30 seconds later (up to about 10 seconds more through a Microgateway). So with 5 minutes, the pause and the next call together can take about 4.5 minutes. A value near 30 seconds covers almost nothing.

Two more limits:

- **A turn that never pauses for that long** during the whole `AGENT_TRACING_METADATA_RETENTION_DAYS` is deleted before it is exported.
- **A call can move to another turn after it was exported**, when an earlier Claude Code prompt arrives late. It keeps the old trace ID in your backend, and can be exported again under the new one.

#### What is exported

**Content is never exported.** Export sends metadata only: `AGENT_TRACING_EXPORT_CONTENT` is `none`, and content export is Phase 2. Every attribute that can carry content is dropped. This covers the `gen_ai` message and tool content attributes, `tyk.error.body`, `http.*.body.content`, datasource queries and results, and plugin content.

### Attributes

Every `gen_ai.*` and `mcp.*` name comes from the mapping profile. The profile is `genai-1.41` (schema 1.41.0), the lowest semantic-conventions release that defines every name the exporter uses: the `mcp.*`, cache-token, `gen_ai.request.stream` and reasoning-token attributes first appear in v1.39 to v1.41. Earlier drafts named it `genai-1.37`; that name now falls back to `genai-1.41` with a warning. A stored attribute in those namespaces that the profile does not list is dropped. The tables below are generated from the profile; do not edit them by hand.

Tyk attributes use the `tyk.` prefix. Examples: `tyk.app.id`, `tyk.app.name`, `tyk.session.id`, `tyk.session.source`, `tyk.turn.index`, `tyk.span.kind`, `tyk.correlation.confidence`, `tyk.correlation.rule`, `tyk.inferred` and `tyk.duration.upper_bound`. The full list, generated from the Tyk Weaver registry the export is checked against, closes the tables below. Gateway decisions export their type as `tyk.event.type`, the exported name of the stored `tyk.event`.

<!-- BEGIN GENERATED: agent-tracing OTel attributes (make agent-tracing-docs) -->

Profile `genai-1.41` (version 1, schema `https://opentelemetry.io/schemas/1.41.0`).

#### Span attributes

| Tyk field | OTel attribute | Carries content |
|---|---|---|
| `agent_id` | `gen_ai.agent.id` | no |
| `agent_name` | `gen_ai.agent.name` | no |
| `cache_read_tokens` | `gen_ai.usage.cache_read.input_tokens` | no |
| `cache_write_tokens` | `gen_ai.usage.cache_creation.input_tokens` | no |
| `conversation_id` | `gen_ai.conversation.id` | no |
| `data_source_id` | `gen_ai.data_source.id` | no |
| `finish_reasons` | `gen_ai.response.finish_reasons` | no |
| `input_tokens` | `gen_ai.usage.input_tokens` | no |
| `mcp_method` | `mcp.method.name` | no |
| `operation` | `gen_ai.operation.name` | no |
| `output_tokens` | `gen_ai.usage.output_tokens` | no |
| `provider` | `gen_ai.provider.name` | no |
| `reasoning_tokens` | `gen_ai.usage.reasoning.output_tokens` | no |
| `request_model` | `gen_ai.request.model` | no |
| `response_model` | `gen_ai.response.model` | no |
| `tool_call_id` | `gen_ai.tool.call.id` | no |
| `tool_name` | `gen_ai.tool.name` | no |
| `tool_type` | `gen_ai.tool.type` | no |

#### Span names

Placeholders in braces are filled from the span's fields.

| Tyk span kind | OTel span name |
|---|---|
| `agent` | `agent {agent_name}` |
| `agent_semconv` | `invoke_agent {agent_name}` |
| `attempt` | `attempt {attempt_number} {provider}` |
| `datasource_call` | `retrieval {data_source_id}` |
| `datasource_call_matched` | `execute_tool {tool_name}` |
| `gateway_event` | `tyk.{event}` |
| `inferred_client_tool` | `execute_tool {tool_name}` |
| `llm_inference` | `{operation} {request_model}` |
| `tool_call` | `{mcp_method} {tool_name}` |

#### `gen_ai.operation.name` values

| Tyk operation | Value |
|---|---|
| `chat` | `chat` |
| `execute_tool` | `execute_tool` |
| `invoke_agent` | `invoke_agent` |
| `retrieval` | `retrieval` |

#### `gen_ai.tool.type` values

| Tyk tool kind | Value |
|---|---|
| `client` | `function` |
| `datasource` | `datastore` |
| `mcp` | `extension` |

#### Content attributes

Never exported while `AGENT_TRACING_EXPORT_CONTENT` is `none` (the default):

- `gen_ai.input.messages`
- `gen_ai.output.messages`
- `gen_ai.system_instructions`
- `gen_ai.tool.call.arguments`
- `gen_ai.tool.call.result`
- `gen_ai.tool.definitions`

#### Governed registry

A stored attribute under `gen_ai.*` or `mcp.*` is exported only if it is listed here:

- `gen_ai.agent.description`
- `gen_ai.agent.id`
- `gen_ai.agent.name`
- `gen_ai.conversation.id`
- `gen_ai.data_source.id`
- `gen_ai.input.messages`
- `gen_ai.operation.name`
- `gen_ai.output.messages`
- `gen_ai.output.type`
- `gen_ai.provider.name`
- `gen_ai.request.choice.count`
- `gen_ai.request.encoding_formats`
- `gen_ai.request.frequency_penalty`
- `gen_ai.request.max_tokens`
- `gen_ai.request.model`
- `gen_ai.request.presence_penalty`
- `gen_ai.request.seed`
- `gen_ai.request.stop_sequences`
- `gen_ai.request.stream`
- `gen_ai.request.temperature`
- `gen_ai.request.top_k`
- `gen_ai.request.top_p`
- `gen_ai.response.finish_reasons`
- `gen_ai.response.id`
- `gen_ai.response.model`
- `gen_ai.system_instructions`
- `gen_ai.token.type`
- `gen_ai.tool.call.arguments`
- `gen_ai.tool.call.id`
- `gen_ai.tool.call.result`
- `gen_ai.tool.definitions`
- `gen_ai.tool.description`
- `gen_ai.tool.name`
- `gen_ai.tool.type`
- `gen_ai.usage.cache_creation.input_tokens`
- `gen_ai.usage.cache_read.input_tokens`
- `gen_ai.usage.input_tokens`
- `gen_ai.usage.output_tokens`
- `gen_ai.usage.reasoning.output_tokens`
- `mcp.method.name`
- `mcp.protocol.version`
- `mcp.resource.uri`
- `mcp.session.id`

#### Tyk attributes

From the Tyk Weaver registry the exporter is checked against:

| Attribute | Type | Meaning |
|---|---|---|
| `tyk.agent.declared` | boolean | The agent was declared by the client. |
| `tyk.app.id` | string | Tyk AI Studio App the call belongs to. |
| `tyk.app.name` | string | Name of that App. |
| `tyk.attempt.number` | string | Number of a provider attempt of an /ai/ call. |
| `tyk.attempt.provider` | string | Provider of that attempt. |
| `tyk.attempt.total` | string | Number of provider attempts the call made. |
| `tyk.attribution.candidates` | string | JSON array of type:id catalogue candidates of a weak attribution. |
| `tyk.attribution.confidence` | string | Confidence of the catalogue attribution. |
| `tyk.attribution.rule` | string | Rule of the catalogue attribution. |
| `tyk.budget.id` | string | Budget a budget event applied to. |
| `tyk.content.withheld` | string | Why a span carries no content although capture was on, e.g. edge_link_unverified_tls. |
| `tyk.correlation.confidence` | string | Confidence of the parent link: declared, exact, strong or weak. |
| `tyk.correlation.rule` | string | Correlation rule that produced the parent link. |
| `tyk.cost.currency` | string | Currency of the cost. |
| `tyk.cost.micros` | int | Cost of the call in micro-units of tyk.cost.currency. |
| `tyk.credential.id` | string | Opaque id of the credential that made the call. |
| `tyk.datasource.id` | string | Studio catalogue id of the datasource. |
| `tyk.duration.upper_bound` | string | "true" when the duration is an upper bound (an inferred client-side tool). |
| `tyk.edition` | string | Resource: Tyk AI Studio edition of the exporting node: ce or ent. |
| `tyk.event.name` | string | Name of the policy, filter or target of the event. |
| `tyk.event.outcome` | string | Outcome of the gateway event: allow, block, skip, ... |
| `tyk.event.reason` | string | Reason given for the gateway event. |
| `tyk.event.type` | string | Gateway event type: budget, filter, fallback, router, attempt, ... Stored (and in JSON v1 exports) as tyk.event; exported under this name because tyk.event is the namespace of the other tyk.event.* attributes. |
| `tyk.external.trace_id` | string | Original non-W3C trace id a client declared. |
| `tyk.gateway.node` | string | Gateway node that served the call. |
| `tyk.guardrail.name` | string | Guardrail that acted. |
| `tyk.identity.actor.id` | string | Raw identifier of the actor (the agent acting for the subject), not the registry id; set only for a real actor, never the client. |
| `tyk.identity.actor.issuer` | string | Issuer of the actor. |
| `tyk.identity.agent.id` | string | Resolved Agent: the id of the App of kind agent, set only when resolved from a verified credential. |
| `tyk.identity.agent.name` | string | Name of the resolved Agent (the App of kind agent), set with tyk.identity.agent.id. |
| `tyk.identity.agent_type.conflict` | boolean | The client declared another agent type than the verified one, which was used; set only when true. |
| `tyk.identity.agent_type.id` | string | Software class of the caller, such as claude_code. |
| `tyk.identity.agent_type.source` | string | Where the agent type came from: registry, token, declared or detected; only registry and token are verified. |
| `tyk.identity.agent_type.version` | string | Version of that agent type. |
| `tyk.identity.assurance` | string | Assurance level of the call's identity: key, jwt, delegated or attested. |
| `tyk.identity.client.id` | string | OAuth client the token was issued to, recorded apart from the actor. |
| `tyk.identity.contract_version` | string | Identity contract version the identity attributes follow. |
| `tyk.identity.credential_type` | string | Credential the call authenticated with: api_key, app_secret, jwt, oauth_opaque, session, svid_jwt, svid_x509 or mtls. |
| `tyk.identity.decision` | string | The gateway's decision on the caller's identity: allow, or deny for a refused call (tyk.identity.deny_reason). A budget, rate limit or filter that stops an allowed call has its own event. |
| `tyk.identity.delegation.depth` | int | 0 with no actor, 1 with an actor, plus one for each prior actor. |
| `tyk.identity.delegation_mode` | string | on_behalf_of when the call was made for a subject, else as_self. |
| `tyk.identity.deny_reason` | string | The error code the call was refused with, on a denied call only. |
| `tyk.identity.managed_policy.checksum` | string | Checksum of the policy pack the client was set up with, verified or declared as tyk.identity.managed_policy.verification says. |
| `tyk.identity.managed_policy.conflict` | boolean | The client declared another policy pack than the verified one, which was used; set only when true. |
| `tyk.identity.managed_policy.id` | string | Policy pack the client was set up with. |
| `tyk.identity.managed_policy.verification` | string | verified when a gateway-issued token carries the binding, else declared. |
| `tyk.identity.managed_policy.version` | string | Version of that policy pack. |
| `tyk.identity.prior_actors` | string | The actors before the current one in a delegation chain, most recent first: a JSON array of objects with id and, when known, iss. At most 16 entries of up to 255 bytes a value. Omitted when there are none. |
| `tyk.identity.subject.issuer` | string | Issuer of the subject. |
| `tyk.identity.subject.verification` | string | How the subject was established: verified, asserted, declared or none. |
| `tyk.identity.user.id` | string | Tyk AI Studio user the subject resolved to (not the identity provider's subject, which is user.id). |
| `tyk.inferred` | boolean | The span was inferred from LLM traffic rather than observed. |
| `tyk.link.type` | string | Type of a span link: caused_by, continues, provisional_context, candidate. |
| `tyk.llm.id` | string | Studio catalogue id of the LLM. |
| `tyk.mcp.server` | string | MCP server the tool belongs to. |
| `tyk.openai.previous_response_id` | string | OpenAI Responses previous_response_id the request chained to. |
| `tyk.plane` | string | Resource: plane of the exporting node: control (AI Studio) or edge (microgateway). |
| `tyk.policy.id` | string | Policy of a policy event. |
| `tyk.request.id` | string | The gateway's request id (X-Tyk-AI-Request-ID), on every LLM span: request_id on the call's proxy log and usage record, and metadata.request_id on its compliance events. |
| `tyk.rollup.cost_micros` | int | Cost under an agent span, in micro-units. |
| `tyk.rollup.errors` | int | Errors under an agent span. |
| `tyk.rollup.llm_calls` | int | LLM calls under an agent span. |
| `tyk.rollup.tokens` | int | Tokens under an agent span. |
| `tyk.rollup.tool_calls` | int | Tool calls under an agent span. |
| `tyk.server_tool_calls` | string | Number of server-side tool calls (run by the provider) in the response. |
| `tyk.session.id` | string | Agent session id (declared or inferred). |
| `tyk.session.source` | string | How the session was formed: declared or inferred. |
| `tyk.span.kind` | string | Tyk span kind: llm_inference, tool_call, datasource_call, inferred_client_tool, plugin_endpoint, gateway_event, agent, attempt. |
| `tyk.stream` | string | "true" for a streamed response. |
| `tyk.stream.incomplete` | string | "true" when the stream ended early. |
| `tyk.tool.catalogue_type` | string | Catalogue entry type: tool, mcp_server or datasource. |
| `tyk.tool.id` | string | Studio catalogue id of the tool. |
| `tyk.tool.in_catalogue` | string | "true" when the tool is in the App catalogue. |
| `tyk.tool.via` | string | Where the tool ran: client, tyk_gateway, studio_mcp or studio_rest. |
| `tyk.tool_call.ids` | string[] | Tool call ids of the span. |
| `tyk.tool_calls.not_offered` | string | JSON array of tools the model called that the request did not offer. |
| `tyk.tools.available` | string | Number of tools the request offered. |
| `tyk.tools.offered` | string | JSON array of the tool names the request offered. |
| `tyk.tools.offered_truncated` | string | "true" when tyk.tools.offered lists only the first 64 offered tools. |
| `tyk.ttft_ms` | int | Time to first token in milliseconds. |
| `tyk.turn.index` | int | Zero-based turn of the span within its session. |
| `tyk.upstream.request_id` | string | Upstream provider's request id. |

<!-- END GENERATED: agent-tracing OTel attributes -->

---

## Metrics

These metrics are on the Prometheus endpoint, and pushed over OTLP to exporter entries with `signals: [metrics]`. Exception: `capture_dropped`, `export_attributes_dropped` and `queue_depth` are on Prometheus only.

The table gives the Prometheus names. Over OTLP the same instruments arrive under their OpenTelemetry names, without the Prometheus suffixes: `tyk_agent_session_duration` (unit `s`), `tyk_agent_turn_llm_calls`, `tyk_agent_turn_tool_calls`, `tyk_agent_cost`, `tyk_agent_sessions_active`, `tyk_tracing_correlation_links`, `tyk_tracing_coverage_ratio` and `tyk_tracing_export_failures`. A collector that writes to Prometheus adds the suffixes back.

| Metric | Type | Attributes |
|---|---|---|
| `tyk_agent_session_duration_seconds` | histogram | `tyk.app.id` |
| `tyk_agent_turn_llm_calls`, `tyk_agent_turn_tool_calls` | histogram | `tyk.app.id` |
| `tyk_agent_cost_total` | counter, micro-units of currency | `tyk.app.id`, `currency` |
| `tyk_agent_sessions_active` | gauge, reported by the assembler's lease holder | none |
| `tyk_tracing_correlation_links_total` | counter | `confidence`, `rule` |
| `tyk_tracing_coverage_ratio` | gauge: share of LLM calls attributed to a session with at least `exact` confidence | `tyk.app.id` |
| `tyk_tracing_export_failures_total` | counter | `exporter` |
| `tyk_tracing_capture_dropped_total` | counter | `reason` |
| `tyk_tracing_export_attributes_dropped_total` | counter: stored `tyk.*` attributes the OTel export refused because the Tyk registry does not list them | `reason` |
| `tyk_tracing_queue_depth` | gauge | none |

- Metrics never carry session, trace, user or tool-call ids.
- Set `AGENT_TRACING_METRICS_INCLUDE_APP_ID=false` to drop `tyk.app.id` as well.
- The GenAI token and duration metrics are described in [Observability](/docs/observability).

---

## Retention, sampling and purge

- **Retention.** The retention job runs every 10 minutes on the assembler's lease holder. It deletes:
  - sessions, turns and spans after `AGENT_TRACING_METADATA_RETENTION_DAYS` of inactivity;
  - captured content after the payload retention: the global value, or the App's **Keep captured content**.
- **Sampling.** `AGENT_TRACING_STORE_SAMPLE_RATE` stores a share of sessions, decided per session. Unsampled sessions keep their summary row, with counts and cost, but no spans or content.
- **Purge a session.** `DELETE /api/v1/agent-tracing/sessions/{id}` removes its spans, links, content and correlation keys, and the captures still waiting to be assembled for a declared session. An inferred session's waiting captures carry no session id, so they are not deleted: the call that completes the session may re-create it. A purge never races the assembler: calls it already read are not written back. It also deletes what the session [reported about its working copy](./coding-agent-repository-cost.md#report-it-with-tyk-ai-enterprise), with the exceptions listed there.
- **Erase an end user.** `POST /api/v1/agent-tracing/purge` with `{"end_user": "..."}` removes the calls declared for that end user or made on their behalf (`on_behalf_of`), with everything captured for them, including captures still waiting to be assembled. See [Erasing one end user](#erasing-one-end-user) for sessions that several people share and for the limits. The audit trail records the session ids and an HMAC of the end user, not the value itself.

### Erasing one end user

A session can have calls for more than one end user.

- **A session that names the person and nobody else** is deleted whole.
- **Calls that name nobody**, such as an agent's calls for itself, are deleted when they belong to one of the person's calls or are in the same turn. In any other session the rest of them stay, and can lose their content like other people's calls.
- **In a shared session**, the person's calls are deleted. Other people's calls stay, with their usage, cost and links, and the session's totals are reduced to match.
- **Other people's calls can lose their captured content.** An agent repeats the earlier conversation in each request, so later calls can contain the erased person's text. From the person's first call in that session on, everybody's calls lose their captured content, their error messages and the reasons of their gateway events. Calls before it keep theirs. If older calls of the session have already expired, this goes for all its calls, as one of the expired ones can have been the person's. The session also loses its name.
- **The same goes for sessions connected to it.** A session that continues it loses the content of all its calls. A session with a call that ran a tool for one of these calls or returned the result, declared one of them as its parent or is in the same client trace loses the content from that call on. This is followed from session to session, for example to a sub-agent's sub-agent. A call in the person's client trace that is still waiting to be assembled loses its content even if it started before the person's first call.
- **The result says how many.** `other_calls_content_deleted`, in the response and in the audit entry, is the number of other people's calls that lost their content. It names nobody.

**The audit trail has two entries.** `started` is written before anything is deleted and lists the sessions found. `completed` has what was changed: the sessions, the deleted rows and the number of other people's calls that lost content. If an erasure stops part-way, the second entry says `incomplete`, or is missing when AI Studio itself stopped. In both cases run the erasure again, and check the sessions that `started` lists: after a partial erasure, one can be left that the second run can no longer find.

**An erasure holds up the assembly of captured calls, not the calls themselves.** Agents keep working, and their calls are still captured. While the erasure plans, changes a session or finishes, new calls don't appear on **Agent traces**, and other purges wait. Assembly can go on between these steps. How long a step takes depends on how many calls the person has and how many spans the App has. In our tests on PostgreSQL no step took more than 10 seconds, with 20,000 calls in shared sessions, 40,000 more waiting to be assembled and up to 3 million other spans in the App. One case took longer: 16 seconds, with 40,000 waiting calls of as many users, all in the person's client trace, and 2,000 stored sessions of these users.

**What an erasure doesn't cover:**

- **Calls that arrive after it.** The erasure covers what AI Studio holds when it starts. Calls that a Microgateway still buffers come later, and so do new requests that repeat the conversation. If the person's agents keep calling, stop them first, or run the erasure again.
- **A tool result returned while the erasure runs**, in another session, when the person's tool call it belongs to is already deleted.
- **Another person's session that a waiting tool call of the person would have joined.** This is about tool calls without a session id that AI Studio assigns by the tool's name. Later calls there can keep their content.
- **A session that doesn't name the person and has none of their calls stored**, because these have expired or because the session isn't sampled (`AGENT_TRACING_STORE_SAMPLE_RATE`). Other people's calls that repeat the person's text, in it or in a session connected to it, can keep it until they expire too.
- **A conversation that goes on in a session with no connection to the first**, for example when a client sends the same history under a new session id.
- **A tool call still waiting to be assembled, in a session of its own**, when only the tool's name connects it to one of the person's calls. A waiting tool call without a session or user loses its content if one of these calls asked for that tool, as long as AI Studio still knows what that call asked for: while the call is waiting itself, or for as long as its entries in the correlation index are kept (`AGENT_TRACING_CORRELATION_KEY_TTL`, 24 hours by default).
- **Request logs without a span**, for calls that were not sampled or whose span has expired. They follow the retention of the request logs.
- **Waiting calls that can't be decrypted**, because the key they were sealed with was removed. They are deleted unread when their retention ends.
- **Coding sessions, usage records, the context ledger, tool decisions and compliance events.** They stay, and so do the proxy logs of the erased calls, without their bodies. [Integrity alerts](./coding-agent-integrity-alerts.md#what-is-stored) stay too, but without the erased calls in their list of sessions.
- **The IDs that match these records to exported calls.** Usage records and proxy logs keep the call's step, request and session IDs next to the user; a proxy log also keeps the trace ID. Tool decisions keep the session ID and the agent's IDs of the tool call and the turn next to the user, and compliance events of tool rules can keep the session ID. With one of them, a call that was already exported can still be matched to the person. That also shows which pseudonym in `user.id` is theirs, and so their other exported calls. **Delete the person's data in your tracing backend too.**
- **The repository that `tyk-ai` reported for a session**, in [some cases](./coding-agent-repository-cost.md#report-it-with-tyk-ai-enterprise), for example if other people's calls in the session stay.
- **Spans already sent to another system** by the [OpenTelemetry export](#privacy-and-erasure). Studio can't delete them there: delete them in that system.

**Sessions recorded before the upgrade to 2.4.** These sessions name one end user, the first one seen, and their calls don't store one. Their calls can't be separated by person:

- If the session names the person, the whole session is deleted, including any calls by others, except calls made on behalf of somebody else (`on_behalf_of`).
- If the session names somebody else, an erasure can't find the person's calls by `end_user`. It still finds calls made on their behalf (`on_behalf_of`). If you know the session, delete it by its id.

These sessions expire with the normal retention: 30 days after their last activity by default (`AGENT_TRACING_METADATA_RETENTION_DAYS`), and their content after 7 days (`AGENT_TRACING_PAYLOAD_RETENTION_DAYS`).

### Privacy and erasure

- **The end user reaches every OTel exporter as `user.id`**, including third parties such as Langfuse or Datadog. In the sessions that AI Studio exports, it is the `on_behalf_of` user, else the name the client declared in `X-Tyk-User-Id`, baggage `user.id` or the body `user` field, or else the owner of the App. If a project owns the App, this last fallback is the user who created it for calls through AI Studio's own gateway; for calls through a Microgateway there is no such fallback, so a session that names no user has no `user.id`. In a session with several `on_behalf_of` users, spans without one carry no `user.id`. A gateway's own live spans carry only the `on_behalf_of` user, and no `user.id` without one. `AGENT_TRACING_EXPORT_USER_ID_MODE` decides how it is sent:
  - `hashed` (default): a pseudonym, an HMAC-SHA-256 of the end user under a key derived from `AGENT_TRACING_KEY` for this purpose only, 32 hex characters. It is the same on every replica and after restarts, so a backend can still group a user's sessions; it changes when the key is rotated. **A pseudonym is still personal data**: anyone who holds the key, or can guess and hash candidate values, can link it back.
  - `raw`: the end user as it is, which may be an email address.
  - `off`: no `user.id`.
- **`user.id` alone doesn't prove who the user is.** Treat it as verified only on a span where `tyk.identity.subject.verification` is `verified`. Without an `on_behalf_of` user, an exported session doesn't say whether `user.id` is a name the client sent or the App's owner or creator.
- **Live spans from Microgateways** send the `on_behalf_of` user in the same mode as AI Studio (Enterprise). In `hashed` mode agent tracing must be running on AI Studio, which sends its Microgateways the key that makes the pseudonyms: derived from `AGENT_TRACING_KEY`, encrypted in transit and held in memory only. So a Microgateway can compute the pseudonym of any end user, AI Studio user or external session ID. Rotating `AGENT_TRACING_KEY` changes the pseudonyms on Microgateways as well. In the Community Edition, with `off`, or with an older AI Studio, Microgateways send no `user.id`.
- `gen_ai.conversation.id` carries the client's declared session id (`X-Tyk-Session-Id` and its compatible headers) verbatim, whatever `AGENT_TRACING_EXPORT_USER_ID_MODE` says; with `AGENT_TRACING_EXPORT_CONVERSATION_ID_FALLBACK=inferred` it also carries inferred session ids. Clients should not put personal data, such as an email address, in their session ids.
- **A purge or erasure does not reach spans already exported.** Send erasure requests to your OTel backends too.
- Exporter credentials must travel over TLS. Use `env:` or `file:` references in the exporters file, not literal secrets.
