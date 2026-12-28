# Audit Trail (ENTERPRISE EDITION ONLY)

## Introduction

**NOTE: The audit trail is an Enterprise Edition feature. Community Edition exposes the same API routes, which answer `403 Enterprise Feature`, and records nothing.**

The audit trail is an append-only record of every action taken through the management API: actor, source IP, action, resource, status, and a field-level diff of what changed. Its purpose is incident reconstruction: a security team must be able to answer "who changed this object, when, from where, and what did it look like before" for any object on the platform.

The record schema and storage options deliberately mirror the Tyk Dashboard audit log (`req_id`, `ip`, `user`, `action`, `method`, `url`, `status`, `diff`, `request_dump`, `response_dump`; `store_type` of `db` or `file`; `detailed_recording`), because that design has already been validated against enterprise security requirements.

User documentation: `docs/site/docs/audit-trail.md`.

---

## Edition Comparison

### Community Edition
- ❌ No recording
- ✅ `GET /api/v1/audit/status` reports `available: false`
- ❌ All other `/api/v1/audit/*` routes return `403`
- ✅ `audit_records` table is migrated (empty) so the schema is identical across editions

### Enterprise Edition
- ✅ Recording of every mutating and authentication request to the management API
- ✅ Optional recording of reads
- ✅ Field-level diffs with secret redaction
- ✅ Database and/or append-only file storage
- ✅ Retention enforcement
- ✅ Query, summary, export and per-object history API
- ✅ Admin UI page (Governance → Audit trail)

---

## System Architecture

```
HTTP request
   │
   ▼
gin.Engine
   ├─ Recovery
   ├─ Telemetry middleware (licensing)
   ├─ Audit middleware  ◄──── registered in NewAPI before setupRoutes, so it
   │     │                    wraps every route including auth and NoRoute
   │     ├─ classify(method, c.FullPath())  → action, resource type, id param
   │     ├─ snapshot(before)                → row as map, for PUT/PATCH/DELETE/POST-with-id
   │     ├─ c.Next()                        → auth middleware + handler run
   │     ├─ resolve actor from c.Get("user") (or login body on failure)
   │     ├─ snapshot(after), computeDiff, redact
   │     └─ Record() → buffered channel (never blocks)
   ├─ CSRF, CORS, ...
   └─ route handler
                                   background writer goroutine
                                   ├─ batches of 100 / every 250ms
                                   ├─ DB: CreateInBatches(audit_records)
                                   └─ file: append JSON line / text line
                                   retention goroutine (hourly)
                                   └─ DELETE WHERE timestamp < now - N days
```

### Layers

| Layer | Location | Edition |
|---|---|---|
| Model | `models/audit_record.go` (`AuditRecord`, table `audit_records`, `RawJSON` helper) | Both |
| Config | `config/config.go` (`AuditConfig`, `AUDIT_*` env parsing) | Both |
| Service contract | `services/audit/interface.go`, `factory.go`, `community.go` | Both |
| Implementation | `enterprise/features/audit/` (`service.go`, `middleware.go`, `actions.go`, `diff.go`) | ENT |
| API | `api/audit_handlers.go`, routes in `api/api.go` | Both |
| UI | `ui/admin-frontend/src/admin/pages/AuditTrail.js` | Both (gated) |

The `API` struct holds `auditService` and a cached `auditHandler`. The middleware registered on the engine dispatches through `auditHandler` at request time, which lets `SetAuditService` swap the implementation after construction (tests do this). In `TestMode` recording defaults to off unless `AUDIT_ENABLED` is set, so unrelated test suites do not write audit rows.

---

## Key Components

### Model (`models.AuditRecord`)

Plain struct, not `gorm.Model`: no soft-delete column, no update path. Indexed on `timestamp`, `request_id`, `ip`, `user_id`, `user_email`, `auth_method`, `action`, `method`, `route`, `status`, and `(resource_type, resource_id)`.

`AuthMethod` is how the actor authenticated: `session` (browser cookie) or `api_key` (user API key, header or `?token=`), read from the gin context key `models.AuthMethodContextKey` that `auth.GetAuthenticatedUser` sets. It is empty on the login routes, where the handler creates the session itself. Filter with `auth_method=` on `/api/v1/audit/records`, `/summary` and `/export`; the CSV export and the file sink's text line (`auth=api_key`) carry it too.

`ActorType` (`user`, `service_account`, `agent`) says what the actor is. `OnBehalfOf` is the subject an agent acted for, by its identity provider's id, cut to the column as `models.BoundTraceIdentity` does; never a token or a claim set. `ActorVerification` and `SubjectVerification` say how each was established (`verified`, `asserted`, `declared`, `none`; empty when not recorded). The management API's middleware records the signed-in user as `verified` and the email of a failed login as `declared`. The filters `actor_type=` (exact) and `on_behalf_of=` (the whole value, ignoring case) are on `/records`, `/summary`, `/export` and `/resources`. All four columns and `user_name` are in the CSV export, after the older columns, and in the file sink's text line. `(actor_type, timestamp)` and `(lower(on_behalf_of), timestamp)` are indexed outside AutoMigrate (`models.ConcurrentIndexes`), so a query on the subject must compare `LOWER(on_behalf_of) = LOWER(?)`.

`Diff`, `RequestDump` and `ResponseDump` are `models.RawJSON` (a string column that marshals to the API as the JSON value itself, or `null` when empty).

### Route classification (`actions.go`)

`classify(method, fullPath)` turns the matched gin route template into `{Action, ResourceType, ResourceKey, ResourceParam, Auth, IsCreate}`.

1. An explicit table keyed `"METHOD /template"` covers authentication routes and operations whose generic name would read badly (`Roll User API Key`, `Revoke User API Key`, `Disable User`, `Enable User`, `Reset App Budget`, `Clear Plugin Data`, ...).
2. Everything else is derived from route shape after stripping the prefix (`/api/v1/`, `/common/`, `/api/v1/admin/`, ...):

| Shape | Action |
|---|---|
| `[res]` | `Create R` / `List R` |
| `[res, :id]` | `View R` / `Update R` / `Delete R` |
| `[res, literal]` | `<Literal> R` (GET) / `Create R <Literal>` |
| `[res, :id, verb]` | `<Verb> R` (activate, reload, approve, clone, ...) |
| `[res, :id, noun]` | `Add <Noun> To R` / `Remove <Noun> From R` / `Update R <Noun>` |
| `[res, :id, noun, :param]` | `Add <Noun> To R` / `Remove <Noun> From R` |
| other | `<Verb> R <Literals...>` |

`ResourceType` is the snake_case singular of the collection segment (`data-catalogues` → `data_catalogue`). Adding a route to the router needs no audit change unless its generic name is unsatisfactory, in which case add an entry to `explicitRoutes`.

### Snapshots and diffs (`diff.go`)

`snapshotTargets` maps a collection segment to the GORM model backing it (plus the id column when it is not `id`, e.g. edges by `edge_id`, SSO profiles by `profile_id`). `snapshot()` loads the row as `map[string]interface{}` by **table**, not by model: it parses the model's schema for the table name and the `deleted_at` column, then runs `db.Table(t).Where(col = ?).Where(deleted_at IS NULL).Take(&row)`. A model-scoped map scan makes GORM push every column through the schema field's Go type, and a `serializer:json` field (`llms.allowed_models`) then fails with `unsupported Scan … into *[]string`, which used to drop the whole LLM snapshot and with it the diff and `resource_name` on every LLM audit record. Scanning by table returns raw driver values, which is what the diff wants; `TableName()` overrides still apply because the name comes from the parsed schema.

A target can also list **grant sets** (`grantSet`): ids held in join tables, which a row snapshot does not see. Apps list theirs (`appGrants`: `llm_ids`, `datasource_ids`, `tool_ids`, `mcp_server_ids`, `model_router_ids`, `semantic_router_ids`, `tag_ids`, and `plugin_resources` as `type_id:instance_id`), sorted, so a PATCH that only changes grants still produces a diff. A set whose table cannot be read is left out of the snapshot rather than failing it.

Redaction rules live in a `redactor` built once per service from the built-in lists plus `AuditConfig.RedactKeys` / `RedactHeaders`; operator additions extend, never replace, the built-ins.

URLs are redacted by `url_redaction.go`: the request URI, the query of a detailed dump, and URLs in error messages, headers and values. The values of parameters whose name is a sensitive key, or is listed in `sensitiveQueryNames` or `sensitiveQuerySuffixes`, become `[REDACTED]`, and so does a URL's user info. URLs inside a parameter are read two levels deep; one nested deeper, or a query that cannot be parsed, is replaced whole. A query over 16 KB is recorded as `[query too long, not recorded]`.

`redactor.computeDiff(before, after)`:
- normalises driver values (`[]byte`, `time.Time`, integers) so SQLite and PostgreSQL produce the same diff;
- skips `created_at`, `updated_at`, `deleted_at`, `session_token`, heartbeat columns;
- redacts sensitive keys (by name fragment, and by table for `secrets.value` and a token issuer's `request_headers`) but still reports them as changed;
- parses JSON-valued string columns and redacts nested keys;
- caps output at `MaxBodyBytes`, dropping the largest fields into `_truncated_fields`.

Create → `old: null` for every column. Delete → `new: null` for every column. Update → changed columns only.

### Middleware (`middleware.go`)

Path policy: audited prefixes `/api/v1/`, `/common/`, `/auth/`, `/oauth/`, `/api/sso`, `/analytics/`. Always skipped: `/auth/config`, `/auth/features`, `/common/system`, `/common/me`, `/csrf-token`, chat/session/history paths, notification polling, plugin assets, anything containing `/stream`, and agent message traffic (agent *configuration* CRUD under `/api/v1/agents` is re-admitted). Requests that match no route (SPA fallback) are ignored.

Method policy: `POST/PUT/PATCH/DELETE` always; `GET` only when `RecordReads` or the route is an auth event; `OPTIONS`/`HEAD` never.

Body handling: the request body is buffered only for detailed recording or auth events (to capture the attempted email on a failed login), only for JSON/form content types, and only up to 1 MB; it is always restored for the handler. The response is teed through a bounded `bodyCapture` writer for every recorded request, because that is where created ids (`data.id`) and error messages live. `redactBody` returns only a JSON object or array of at most `MaxBodyBytes`; of any other body the dump holds `body_bytes` (and `truncated` when it is over the limit), and the error column names the size.

Actor: `c.Get("user")` after the chain, plus `auth_method` from the context; on auth routes without a user, the email from the login payload. `Login`/`SSO Login` with status ≥ 400 becomes `Login Failed`/`SSO Login Failed`.

Request id: inbound `X-Request-ID` (≤ 64 chars, no whitespace/quotes) or a UUID; set on the response (Go canonicalises it to `X-Request-Id`) and in the gin context as `audit_request_id`.

Panics: the middleware defers a recover that records the request as `500` with `error: "panic: ..."` and then re-panics so the Recovery middleware (`pkg/middleware.Recovery`, registered above it; it logs the method, route, request id and panic but never the headers) still produces the 500 response. Without this a crashed handler would leave no trace, because Recovery unwinds past the audit frame.

### Identity events (`services/identity_audit.go`)

These are written through `Service.Record` with method `SYSTEM`, not by the middleware:

- **`Agent suspended`, `Agent reactivated`, `Agent revoked`**: a change of an agent's status, with the old and new status in the diff. The actor is the user who made it. A change that came through a project membership says `changed_through`; its actor is the user who asked for it, passed on in the context (`audit.WithActingUser`). One that no user asked for has no actor.
- **`agent_member_pending`, `agent_member_approved`, `agent_member_rejected`** (Enterprise, `recordMemberAudit` in `enterprise/features/projects/pending_agents.go`): a project's agent was registered and awaits approval, was approved, or was rejected. The resource is the project; the diff has `member_id`, `app_id` and `status`. The actor is the user who registered the agent in the portal, or who decided about it. Without such a user, the record has the email `system`, the name `Token auth provisioning` and no actor type: for a client that was provisioned automatically, and for a registration that failed and was withdrawn (recorded as rejected). An approval switches the agent on without an `Agent reactivated` record.
- **`Identity assurance denied`, `Delegation depth denied`**: a gateway request refused with `insufficient_identity_assurance` or `delegation_depth_exceeded` (`identityaudit.Audited`; other identity refusals are only logged, except those below). `Diff` holds facts, each as the field's `new` value: `code`, `app_id`, `app`, `agent_id`, `actor_issuer` (only when the actor is no resolved agent and has an issuer: its name alone may read like one's), `on_behalf_of_issuer`, `edge_id`, `edge_namespace`, `suppressed_since_last_record`.
  - **Actor:** the resolved agent (verified), else the token's actor, else the user whose own credential it was (a personal key or a project member's key). Any other App's key names nobody. AI Studio's own gateway has no agent registry: there, an agent's key names the agent by the App's kind.
  - **Rate limit:** `identityaudit.Reporter` passes on one refusal per agent (or App), resource and code a minute; the next one carries the count. It follows at most 1024 combinations at once. A report that is not delivered counts in the next like one, after 10 s at the earliest. `Close` logs what is still held back.
  - **From a Microgateway:** the report goes over the control stream itself (`eventbridge.IdentityDenialTopic`), never the event bus plugins see, and holds ids only. The hub (`grpc/identity_denial.go`) takes the edge from the connection, reads the names itself, refuses an App or resource outside the edge's namespace, drops reports of an unlicensed namespace, and limits the reports of a connection. A headless control plane records them too. There is no answer to a report: the edge logs those the hub may not have when a stream ends (`denialReports`), and does not send them again, which could record them twice.
- **`Agent token refused`**: a Microgateway refused a token for a user whose client is bound as an Entra agent (`agent_unproven`, [TokenAuth.md](TokenAuth.md)), or a token of an agent that has no binding for that ID with the token's tenant (`agent_tenant_mismatch`, [AgentIdentity.md](AgentIdentity.md)). The code is `invalid_token`, which is recorded only for an agent's refusal that asks for it (`authidentity.Error.Audit`, `identityaudit.Records`; `Denial.Recordable` on the hub). Same path, fields and rate limit as the refusals above. The status is 401 and the actor is the agent.
- **`On-behalf-of hint rejected`, `On-behalf-of hint ignored`**: a Microgateway refused, or served without, an `X-Tyk-User-Id` the caller may not give (`on_behalf_of_not_permitted`; [AgentIdentity.md](AgentIdentity.md)). Same path and fields as the refusals above; an ignored one has status 200 (`Denial.Ignored`). `identityaudit.EdgeReporter` keeps ignored hints apart, so that many of them never cost a refusal its record: one per agent (or App) and resource an hour, at most 512 a minute per Microgateway, and 8192 combinations at once.
- **`Agent subject assertion changed`**: a full administrator changed which subjects an agent may assert, or created an agent with it (`auditSubjectAssertion`). The diff has only what that write changed, taken from the values it replaced, and `subjects_allowed` `any value` when the agent may assert anyone.

### Service (`service.go`)

- `Record()` enqueues; on a full queue it increments `dropped` and returns an error without blocking.
- One writer goroutine batches (100 records or 250 ms) into `CreateInBatches` and/or the file sink; `Stop()` cancels, drains, flushes and closes the file. `API.StopAuditTrail()` calls it, after `Shutdown`, the gateway and the control server, whose identity refusals it records too.
- Retention goroutine runs 1 minute after start and then hourly when `StoreType` includes `db` and `RetentionDays > 0`.
- `List` omits dumps; `Get` includes them. `Summary` uses `date(timestamp)` which works on both PostgreSQL and SQLite; the day is scanned as a string (SQLite returns text).
- `Export` streams up to 50,000 rows using keyset pagination on `(timestamp, id)` so equal timestamps cannot skip or duplicate rows. CSV cells starting with `=`, `+`, `-`, `@`, tab or CR are prefixed with `'` (`csvSafe`) to neutralise spreadsheet formula injection.
- File-only store type makes queries return `ErrDisabled` (HTTP 409); the UI explains this.

---

## API Integration

Routes are registered on the admin-only `v1` group in `api/api.go`:

```
GET /api/v1/audit/status
GET /api/v1/audit/records
GET /api/v1/audit/records/:id
GET /api/v1/audit/summary
GET /api/v1/audit/export
GET /api/v1/audit/resources/:type/:id
```

Filters are parsed once by `parseAuditQuery` (dates as `YYYY-MM-DD` or RFC3339, bounded string lengths, validated status/page values). Errors map: `ErrEnterpriseFeature` → 403, `ErrDisabled` → 409, `ErrNotFound` → 404, anything else → 500.

---

## Configuration Requirements

| Variable | Default | Notes |
|---|---|---|
| `AUDIT_ENABLED` | `true` | |
| `AUDIT_STORE_TYPE` | `db` | `db`, `file`, `both` |
| `AUDIT_FILE_PATH` | `./data/audit/audit.log` | |
| `AUDIT_FILE_FORMAT` | `json` | `json`, `text` |
| `AUDIT_DETAILED_RECORDING` | `false` | |
| `AUDIT_RECORD_READS` | `false` | |
| `AUDIT_RETENTION_DAYS` | `90` | `0` = forever |
| `AUDIT_MAX_BODY_BYTES` | `65536` | |
| `AUDIT_QUEUE_SIZE` | `4096` | |
| `AUDIT_REDACT_KEYS` | empty | comma-separated extra key fragments |
| `AUDIT_REDACT_HEADERS` | empty | comma-separated extra header names |

---

## Testing

- `enterprise/features/audit/*_test.go` (`go test -tags enterprise ./features/audit/` from `enterprise/`): route classification, diff/redaction rules including operator additions, queue/flush/drop behaviour, list/summary/export/retention on SQLite, CSV formula escaping, file sink, and an end-to-end gin router (with `gin.Recovery` in production order) exercising create/update/delete/login/panic/detailed-recording through the middleware. Passes under `-race`.
- `enterprise/features/audit/service_postgres_test.go`: the same query, summary, export, retention and middleware-diff paths on PostgreSQL. Skipped unless `DATABASE_URL` is set (e.g. `docker run --rm -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=audit_test -p 55432:5432 postgres:16-alpine`).
- `api/audit_handlers_test.go` (enterprise tag): handlers through the real `NewAPI` router, including a real `POST /api/v1/users` producing a redacted create diff and confirming reads are not recorded.
- `api/audit_handlers_community_test.go` (no tag): CE returns 403 and records nothing.
- `ui/admin-frontend/src/admin/pages/AuditTrail.test.js`: upsell, disabled and file-only states, record rendering, row expansion with diff, filter application.
- Live smoke (manual, needs a license): boot the ENT binary from the repo root with `AUDIT_STORE_TYPE=both AUDIT_DETAILED_RECORDING=true`, then register → failed login → login → anonymous 401 → create/update/delete an LLM with rotated secrets → create a non-admin → logout, and verify the trail via `/api/v1/audit/*`, the CSV export and the file sink contain the actions, diffs and redactions and none of the secret values.

Each enterprise test opens its own named shared-cache SQLite memory database so the background writer's pooled connections see the same data without tests seeing each other.

## Plugin read access

Governance plugins read the trail of one resource through the management RPC `ListAuditRecords(resource_type, resource_id, limit, mutations_only)` (scope `audit.read`; `services/grpc/governance_read_server.go`, SDK `ctx.Services.Studio().ListAuditRecords`). It returns the fields of `models.AuditRecord` except `RequestDump`/`ResponseDump` (never sent), newest first, at most 200; `mutations_only` merges the POST/PUT/PATCH/DELETE pages so reads recorded with `AUDIT_RECORD_READS` do not crowd out changes. Community Edition answers `Unimplemented`; a node without an attached audit service (proxy-only) or with file-only storage answers `FailedPrecondition`. The Asset Catalog plugin uses it for the history of an asset's core components.

---

## Potential Enhancements

- Record control-plane operations that do not arrive over HTTP (gRPC edge heartbeat-driven config pushes, scheduled plugin runs) via `Service.Record()`, which already exists for this purpose.
- Per-object "History" tab on LLM/App/User detail pages backed by `GET /audit/resources/{type}/{id}`.
- Webhook/SIEM push of audit records themselves in addition to the file sink.
  (Platform events are already pushed by the Webhooks feature, see
  `features/Webhooks.md`; the worker writes dead letters into this trail
  through `Service.Record` as `SYSTEM` records, and every approval,
  rejection, revocation and edit of a webhook target is classified in
  `actions.go` with a diff of the `webhook_targets` row.)
- License entitlement gating (`audit_trail` feature flag) in addition to edition gating.
- Namespace scoping of records when multi-tenant namespaces reach the management API.
