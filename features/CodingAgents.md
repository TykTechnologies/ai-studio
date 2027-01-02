# Coding Agents

Which coding agent made a call, and the session it belongs to, in both editions and with agent tracing off. **Jira:** TAS-99. **User docs:** `docs/site/docs/coding-agents.md`.

What a session's context was made of: [ContextLedger.md](ContextLedger.md).

**Everything a client says about itself is information.** Detection, sessions and version flags never grant or raise a limit, and no decision reads a session row. A session ID may stop a session earlier: [session caps](Budgeting.md#session-caps-enterprise-tas-115).

## Parts

| Part | Where |
|---|---|
| Detection and session headers | `pkg/agentident` (header-only; runs on every authenticated gateway request) |
| Precedence of the sources | `pkg/authidentity/sources.go` (`ApplySources`), called from `proxy/auth_identity.go` |
| Columns on chat records | `models/agent_call.go` (`AgentCall`), next to `AnalyticsIdentity` |
| Sessions | `models/work_unit.go`, `work_unit_store.go`; written by `analytics/sessions.go` |
| Session figures | `models/session_usage.go`, `api/coding_session_handlers.go` |
| Repositories | `pkg/vcsref` (headers, cleaning), `models/vcs_reference.go`, `vcs_reference_store.go`, `repository_usage.go`, `analytics/repositories.go`, `services/ledger/repositories.go`, `api/repository_usage_handlers.go` |
| Agent type catalog | `models/agent_type.go`, `agent_type_sighting.go`, `services/agent_type_service.go`, `analytics/agent_types.go`, `api/agent_type_handlers.go` |
| Custom types on edges | `grpc/snapshot_agent_types.go`, `microgateway/internal/services/custom_agent_types.go` |
| Span attributes | `pkg/agentident/agentspan`, `pkg/authidentity/identityspan` |
| Metrics | `metrics/agentident.go` |
| UI | `ui/admin-frontend/src/admin/pages/CodingSessions.js`, `CodingSessionDetail.js`, `AgentTypes.js`, `components/coding-agents/` |

**Links to agent traces** (TAS-156, Enterprise): [AgentTracing.md](AgentTracing.md#read-export-ui). **User docs:** `docs/site/docs/agent-traces-and-coding-sessions.md`. The admin menu's group is called **Agents**.

## Terms

- **AgentType:** a class of agent software, such as `claude_code`. An entry of the catalog (`agent_types`). Records, sign-in bindings and policy assignments hold its ID as a plain string.
- **Session:** the calls with one session ID, within one App and one resolved user.
- **WorkUnit:** a typed, nestable piece of work (`work_units`). Sessions are the only type written today. `turn` is defined; a turn is `turn_id` on the chat record.

## Agent type precedence

1. `registry`: the agent App's own type (verified)
2. `token`: the sign-in token's binding (verified)
3. `declared`: `X-Tyk-Agent-Type`
4. `detected`: the harness's own headers

- A verified type without a version takes the detected version, if both have the same ID. A declared type has no version, also when it names the detected agent.
- A declared type that differs from a verified one sets `AgentTypeConflict`.
- **Session ID:** the harness's own, else `X-Tyk-Session-Id`. The work unit's `binding_source` is `inferred` or `asserted` accordingly.
- A header that is sent twice or malformed is ignored.

## Detection

| Type | Recognized by | Session headers read from | Verified with |
|---|---|---|---|
| `claude_code` | `User-Agent: claude-cli/` | 2.1.0 | 2.1.304, 2.1.355 |
| `codex` | Codex's product names in `User-Agent` or `Originator` | 0.160.0 | 0.160.1, 0.179.0 |
| `opencode` | `User-Agent: opencode/` | 1.18.0 | 1.18.23, 1.19.6, 2.6.6 |
| `goose` | the format of `Agent-Session-Id` | any (sends no version) | 1.64.0 |
| `copilot` | `User-Agent: copilot-agent-runtime`, which only the CLI sends | 1.0.129 (`X-Client-Session-Id`) | 1.0.129 |
| `gemini_cli` | `User-Agent: GeminiCLI/` or `GeminiCLI-` | sends none | 0.74.1 |

The recordings are in `testdata/agent_tracing/harness`. An older version is recognized, but its session headers are not read. Agent tracing uses the same functions, so the two never disagree on a header's value.

## Coverage

| | Claude Code | Codex | OpenCode | Goose |
|---|---|---|---|---|
| `session_id` | yes | yes | yes | yes, a counter per installation and day |
| `turn_id` | hint headers; not on compaction and auxiliary calls | yes; a sub-agent has the root turn | no | no |
| `request_class` | `subagent`; all four with hint headers | `main`, `subagent`, `compaction` | `subagent` | no |
| Sub-agents | same session, `subagent_id` | same session, `subagent_id` | own session with `parent_session_id` | own session, no parent |
| `autonomy` | `interactive`, `autonomous` | `autonomous` (`codex exec`) | unknown | unknown |

- **OpenCode sub-agents:** `parent_session_id` was recorded with 1.19.6 and 2.6.6. The 1.18.23 recordings have no sub-agent run.
- **Goose sub-agents:** their spend is not in the session that started them.
- **Claude Code's hint headers** (`CLAUDE_CODE_GATEWAY_HINT_HEADERS=1`) are off by default for a custom base URL. A class we don't define, such as `workflow`, is left empty.
- **`supervised`** is defined, but no harness reports it.
- **Cursor, Warp, Amp and Windsurf** cannot be governed per session: they are not detected, and no session header of theirs is read.
- **Custom types** have no session of their own, only `X-Tyk-Session-Id`.

## Chat records

`turn_id`, `parent_session_id`, `request_class`, `autonomy`, `reasoning_tokens`, `managed_policy_checksum`, `agent_version_flag` and `agent_type_mismatch`, all nullable. Edges send them in the analytics pulse; the hub checks every value against the known ones.

- `reasoning_tokens` is NULL when the vendor doesn't report it, as on Bedrock Converse.
- `agent_type_mismatch` is set when the call's project has a list of expected agent types (`expected_agent_types`): `unexpected` for a type that isn't on it, `unknown` for a call without a type. Hub-managed Microgateways check it once per LLM request (`proxy/project_agent_type.go`, `services/projects/agent_types.go`); Studio's embedded gateway does not. If the project's `agent_type_mismatch_action` is `refuse`, an unexpected **verified** type gets 403 `agent_type_not_expected`; a declared or detected one is only flagged. The proxy log lists read it like `agent_version_flag` (below), with the filter `agent_type_mismatch=true`. See [Projects.md](Projects.md#expected-agent-types-tas-107).

The proxy log lists read `agent_version_flag`, `agent_type_mismatch` and `managed_policy_checksum` from the chat record with the same request ID and LLM (`analytics/stats.go`, `withChatRecords`). An attempt without a chat record has none of them. Whether a refused or failed attempt has one depends on the vendor's parser (`AnalyzeResponse`, `AnalyzeStreamingResponse`): it has a zero-usage record if the parser reads the error body, as for Anthropic Messages, Chat Completions and Gemini. There is none for `count_tokens` and `input_tokens`, for any answer of the Responses API that is not 2xx, for a body the parser can't read, for a failed stream in Bedrock's native format (`recordBedrockFailedAttempt`), and for a refusal in the credential validator. `agent_version_flagged=true` keeps only flagged calls, `agent_type_mismatch=true` only `unexpected` and `unknown` ones.

## Sessions

- **Key:** App, resolved user (0 for none), session ID. A caller can't join the session of another App or another resolved user. Callers of one App with no resolved user who send the same ID share one: show it as an unknown user's.
- **Start and end** are the first and last call seen. Nothing says a session is over.
- **Writing:** the analytics handler queues sessions in memory and writes them every second, apart from the chat records, so a slow session table never delays usage. A normal stop writes the rest for up to 4 s. A crash loses at most about a second of updates. Sessions that can't be stored count in `aistudio_agent_sessions_not_recorded_total`.
- **Figures** are computed from the chat records when read, per currency. A session includes the sessions it started, which are listed as well, so the list must not be added up. Guardrail judge calls are left out.

- **Governance** (TAS-156; `models.SessionGovernanceOf`, `governance` of `GET /analytics/coding-sessions/{id}`): agent type sources, version flags, type mismatches, managed policies and repositories. All but the sources include the sub-agent sessions. At most 5 policies and 5 repositories are listed, because clients name them. The coding session page and the header of an agent trace use the same component (`governanceFacts.js`).
  - **Session cap** (Enterprise): the one set now, the lower of project and agent type, and for an autonomous session the lower of the general and the autonomous cap. None for a session without a known user. `session_cap_needs` names missing permissions whether or not there is a cap, so that it doesn't tell. Lead and Coordinator of the project count as `projects` read.
  - **Known limits:** a Microgateway's own count can be lower than the usage shown; a session refused because of one above it doesn't say so; after an App moved to another project, a session that goes on shows the cap of its first one.
  - **`incomplete`, `purged_before`:** retention can have deleted calls. The page then doesn't show the amount used.

### API

| Route | Permission |
|---|---|
| `GET /analytics/coding-sessions` | `analytics` read; the `session_id` filter also needs `proxy-logs` read |
| `GET /analytics/coding-sessions/{id}`, `/{id}/calls` | `analytics` read; the trace fields of the calls also need `traces` read |
| `GET /analytics/coding-sessions/{id}/traces` | `analytics` and `traces` read (Enterprise) |

`session_id` and a call's `request_id` are only in the answer with `proxy-logs` read. No route returns content.

`proxy-logs-for-app` and `proxy-logs-for-llm` filter by `agent_type_id`, `agent_type_source`, `session_id`, `agent_version_flagged` and `agent_type_mismatch`. The log export does not.

What the context of a session was made of and cost, its tool calls, screening hits and insights are in [ContextCost.md](ContextCost.md) (Enterprise).

## Repositories

**Jira:** TAS-114. **User docs:** `docs/site/docs/coding-agent-repository-cost.md`. In both editions, with tracing off.

The client says which repository it works on, with `X-Tyk-Vcs-Type`, `X-Tyk-Vcs-Repository` and `X-Tyk-Vcs-Revision`, or `tyk-ai` reports it for the session. Both are a claim: nothing verifies it, and no policy, budget or access decision reads it.

- **Cleaning:** `vcsref.Clean` runs on the edge and again on the hub. An address that could still have a credential after cleaning is refused, not repaired. Never log what a client sent, nor put it in an error: only what `Clean` returns. An `X-Tyk-Vcs-*` header never goes to a vendor.
- **Finding it:** `cmd/tyk-ai/internal/workcopy` reads the files of git, Jujutsu and Mercurial and starts none of their programs, because the repository isn't trusted and its settings can name programs to run. Only `svn` is started, which reads its own database. Nothing but what looks like an address or a revision leaves the package.
- **`tyk-ai vcs`** prints the headers as shell variables (both editions, no sign-in).
- **Report (Enterprise):** `tyk-ai hook`, or `tyk-ai vcs --report`, posts to `/x/{agentType}/vcs-report` at the start of a session with the `tyk-ai` token. `vcs_reports` has one per App, user and session, at most 1,000 per App and user, for 8 days, and until at least 7 days after the session's last call that needed it. `PurgeAgentTraceSession` deletes the session's reports. `analytics/repositories.go` uses it for the session's calls that name no repository themselves, when AI Studio stores them. A report without a repository removes the one before.
- **Storage:** `vcs_repositories` has each address once. A chat record has its ID and the revision. `work_unit_repositories` has the first and last revision per session and repository, and the type of the latest call that named a known one (`type`, empty on rows from before schema 112). Nothing reads `vcs_repositories.type`, the first one an address was reported with. A repository that nothing refers to is deleted by the leader once it was first seen longer ago than `AGENT_TRACING_METADATA_RETENTION_DAYS` (a day at least), also with tracing off.
- **Spend comes first:** if a repository can't be stored, the call is stored without it.
- **Before chat records are deleted**, `repository_usage_daily` gets their sums per UTC day, repository and currency, in the transaction that seals the day. Late calls are added when they are deleted. At most 10,000 repositories a day are kept apart, the most expensive ones. The rest go to repository ID 0 (`other`), so the totals stay right.
- **Lookups** by session or revision read chat records only. After a deletion they say `incomplete`. A lookup by repository also says so once any day has an `other` row, because the repository may be in it.
- **Currency:** the daily table takes 8 characters. A longer name gets a short one (`ShortCurrency`).
- **Spans:** `vcs.repository.url.full` and `vcs.ref.head.revision` (`pkg/vcsref/vcsspan`), from the headers, or on a Microgateway from the session's report. For that, `services.ReportedRepositories` asks the hub in the background (`LookupVCSReports`, by App, user and session) and keeps the answer in memory: 60 seconds, or 30 for none. The value is set on the span and on nothing else, as the hub puts it on usage records itself. Agent tracing's assembled spans have no repository. Clients choose the values, so they must never become metric labels.

| Route | Permission |
|---|---|
| `GET /analytics/repository-usage` | `analytics` read; at most 1,000 rows |
| `GET /analytics/session-usage` | `analytics` read; `session_id` also needs `proxy-logs` read |

Studio stores no path, diff, commit message or pull request. Which commits belong to a pull request is for the caller to join.

## Agent type catalog

- **Status:** `builtin` (seeded at start, existing rows are never changed), `custom`, `discovered`. Writing to a discovered type makes it custom.
- **ID:** `^[a-z0-9]([a-z0-9_]{0,62}[a-z0-9])?$`. A name from traffic is lowercased, and every other character becomes `_`. The records keep the ID as it was sent.
- **Limits:** 100 custom types, 200 discovered, 100 blocked versions per type. A discovered type not seen for 30 days is removed, or makes room when the list is full; one with a policy pack assigned stays.
- **`detection.user_agent_pattern`** is a product name, or its first three or more characters and `*`. It is no regular expression, because it is matched on every request. It travels in the edge snapshot, only for types that have one. Studio's embedded gateway doesn't use it.
- **Version rules** (`min_version`, `blocked_versions`) set `agent_version_flag` to `below_min` or `blocked` on the hub when the record is stored. The rules are read once a minute. A call without a version is never flagged.
- **Sightings** come from chat records and are written every 10 s with statements that end after one second, so `request_count` is approximate. `last_seen_version` is the latest call's.

| Route | Permission |
|---|---|
| `GET /agent-types`, `/agent-types/{id}` | `agent-types` read |
| `POST /agent-types`, `PUT /agent-types/{id}` | `agent-types` write |
| `DELETE /agent-types/{id}` | `agent-types` delete; 409 for a built-in type or while a policy pack is assigned |

## Spans

`agentspan` puts `tyk.turn.id`, `tyk.session.parent_external_id`, `tyk.subagent.id`, `tyk.request.class` and `tyk.session.autonomy` on the live hop span. Unknown values are left out. They are for spans only: IDs never become metric labels.

Four known differences to the agent trace, kept on purpose:

1. **OpenCode v2 sub-agent:** the live `gen_ai.conversation.id` is its own session, the trace's is the root session, so that a run is one trace.
2. **`X-Tyk-Session-Id` from a coding agent:** the live span has the agent's own ID, the trace the header's.
3. **Codex sub-agent:** the live `tyk.turn.id` and the chat record have the root turn, the trace its own.
4. **Claude Code's compaction and side requests:** the chat record and the live span have no turn, the trace puts them in the turn that started last before them.

## Metrics

`aistudio_agent_tokens_total` has the labels `agent_type`, `request_class`, `vendor` and `type`. A type that isn't built in is `other`, because clients can make up names. There is no App or model label: with at most 120 series per vendor, 16 vendors fit in the SDK's 2,000 series. Existing metrics got no agent labels, because these would use up series that Apps and models need. Guardrail judge calls are not counted.

## Schema versions

80 the `agent_types` and `work_units` tables and the chat record columns, 83 `last_seen_version` and `request_count`, 101 the repository tables and columns. All are additive.
