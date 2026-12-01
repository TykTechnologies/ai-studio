# External IDs and idempotent apply

Caller-defined stable IDs (`external_id`) next to the numeric primary keys, and an idempotent apply by that ID (`PUT /api/v1/{type}/by-external-id/{external_id}`), so declarative tools (Tyk Operator, Terraform, GitOps) can find their objects again after a retry, a partial failure, a rollback or a rebuild. User documentation: `docs/site/docs/declarative-management.md`.

Spec of record history: epic `midsommar-clean-p8a` (TAS-49), its design field and notes, and the decisions on its child beads. This file is the long-term spec; keep it current when the behavior changes.

| Phase 1 type | Table | Path | Edition | Adapter |
|---|---|---|---|---|
| LLM | `llms` | `llms` | all | `api/llm_external_id_handlers.go` |
| App | `apps` | `apps` | all | `api/app_external_id_handlers.go` |
| Tool | `tools` | `tools` | all | `api/tool_external_id_handlers.go` |
| Datasource | `datasources` | `datasources` | all | `api/datasource_external_id_handlers.go` |
| Model price | `model_prices` | `model-prices` | all | `api/prices_external_id_handlers.go` (reference adopter) |
| Secret | `secrets` | `secrets` | all | `api/secret_external_id_handlers.go` |
| Filter / guardrail | `filters` | `filters` | ENT (CE 403) | `api/filter_external_id_handlers.go` |
| Group (team) | `groups` | `groups` | ENT (CE 402) | `api/group_external_id_handlers.go` |
| Catalogue, DataCatalogue, ToolCatalogue | `catalogues`, `data_catalogues`, `tool_catalogues` | `catalogues`, `data-catalogues`, `tool-catalogues` | ENT (CE 402) | `api/catalogue_external_id_handlers.go` (one generic adapter) |

Phase 2 (not built): Plugin, ModelRouter, SemanticRouter, MCPServer, Embedder (its non-partial name index must become partial first), TeamBudget, AppPromptTemplate, WebhookTarget, User (distinct from the SSO `ExternalSubject`; the two must never be merged). Enterprise-only types (roles, SSO profiles, metadata definitions, guardrail providers) need a spike first.

---

## 1. Model

`models.ExternalRef` (`models/external_ref.go`), embedded in every phase-1 model:

- `external_id`: `size:253`, default `''` (not set).
- `managed_by`: `size:64`, default `''`.

Secrets live in package `secrets`, which `models` imports, so `secrets.Secret` embeds the equivalent from `pkg/extref`.

**Partial unique index per table**, created by explicit migration code (not tags, so the `WHERE` is portable): `idx_{table}_external_id ON {table}(external_id) WHERE external_id <> '' AND deleted_at IS NULL`. Schema v49, additive; `MinReaderSchemaVersion` unchanged.

**Validation** (`models.ValidateExternalID`): `^[a-z0-9]([a-z0-9._/-]*[a-z0-9])?$`, 1 to 253 characters; empty means not set. `managed_by` is free-form, at most 64 characters.

**Immutability.** Once set, `external_id` can't be changed or cleared; the model hook refuses it (`ErrExternalIDImmutable`, API 409), so every write path is covered, not just the handlers. PATCH may set it once while it is empty (adoption).

**Internal IDs don't change.** The edge proto, the edge SQLite schema, analytics, budgets, agent traces, system events, the plugin SDK and every join table keep the numeric ids; `external_id` is resolved to the id at the API boundary (`services.ResolveExternalID`, `ResolveExternalIDs`).

## 2. Decisions

- **D1.** `external_id` is a constrained free-form string (above), not a UUID.
- **D2.** Delete is the type's usual (soft) delete, no tombstone purge. The partial index frees the `external_id`; re-applying the same body after a delete must never fail on any unique index or natural-key check of the table (external_id, LLM/Tool slug, model price model+vendor, names). Every type tests delete then re-apply on SQLite and Postgres.
- **D3.** Admin UI: an "Externally managed" warning by default, plus a Studio setting that makes managed objects read-only in the UI (section 8). The API is unchanged by it.
- **D4.** `If-Match` / 412 is deferred (bead p8a.13). `resource_version` and `ETag` are returned; `If-Match` is ignored.
- **Omitted fields (lead, refined after p8a.69).** An apply is a full replace of the operator-owned attributes (the create input). An omitted attribute with a static create default takes that default; an explicit `false` stays `false`. An attribute whose create default is computed from context keeps its stored value when omitted and is compared and written only when sent. Context-derived today: App `monthly_budget`, `budget_start_date`, `is_active`, `team_id`, `tracing`; Tool `active`. Also kept when omitted (lead, ratifying #1174): App `plugin_resources` and MCP server / model router bindings, which a phase-1 manifest can't express (their targets get external_ids in phase 2, which revisits them). Adding one needs a lead decision.
- **Authorization before the no-op (lead, p8a.69).** Every by-external-id request runs the type's full object checks before the find/no-op short-circuit. A cross-Workspace caller gets exactly the status the type's id routes give (PUT compared with PATCH): never 200 with data the id route hides, never a write.
- **References validated before any write (lead, p8a.70).** Both `*_external_ids` and numeric relationship ids are existence-checked before the first write (422 `{kind, missing}`, no row). The visibility gates run first, so a refused caller learns nothing.
- **No Workspace moves by PUT (p8a.74).** A PUT naming another `workspace_id` for an existing object is a 400, whether or not anything else changed; moves stay PATCH's.
- **POST/PATCH refuse what only PUT resolves (p8a.79, p8a.80).** A POST or PATCH body with a `*_external_ids` field the route doesn't resolve is a 400 naming the PUT route (`refuseApplyOnlyRefs`, `api/external_id_refs.go`), not silently dropped. LLM POST and PATCH resolve `filter_external_ids` themselves (`llmFilterIDs`).
- **Secret-bearing fields (lead).** The redaction placeholder in an apply is a 400; an apply never means "keep the stored secret". `$SECRET/NAME` references are allowed in secret-bearing fields (under the create/PATCH checks); only a Secret's own value refuses a `$SECRET/` reference. No-op detection compares plaintext.
- **App credentials (Martin).** An apply never mints, rotates or activates an App's credential. Activation (`POST /credentials/{id}/activate`, privileged) is the operator's post-apply approval step.
- **Name matches never adopt.** PUT finds objects only by `external_id`; a clash with another object's unique name or natural key is a 409 naming it (`existing_id`, and its `external_id` when set).

## 3. Service layer

`services.Apply[T]` (`services/external_id.go`) with a per-type `ApplyAdapter[T]{Kind, Load, Owned, Create, Update, AfterCommit}`:

1. **Lock, don't wrap.** Applies of one (kind, external_id) are serialized by a lock held for the whole apply, not by a transaction around the per-type writes (those paths run their own transactions on the service's db). An in-process keyed mutex is taken first on every engine; on Postgres, `pg_advisory_xact_lock(hashtext(kind || ':' || external_id))` then serializes replicas, in a short transaction on a separate small lock pool (at most 16 connections per database), never the write pool. Release is deferred (a panicking adapter doesn't leave the key locked). The wait is bounded (`LockTimeout`, default 30s) and ends in `ErrApplyLockTimeout` (API 503).
2. References and every refusal are checked before any write (in the API's decode/authorize hooks and the adapter's `Load`).
3. Find by external_id. Not found: the type's existing create path with the ref set. Found: compare `Owned(stored)` with `Owned(desired)` (JSON) and `managed_by` when one is sent; equal is a no-op (no write, no event, no edge push); otherwise the type's existing update path.
4. No retry: a create can only lose a race to a lock-free POST with the same external_id; it fails on the unique index and the API answers 409 with `existing_id`.
5. `AfterCommit` runs after the lock is released, only when something changed.
6. `ApplyOptions.Precondition` is the `If-Match` hook (D4, unused).

An apply is exactly as atomic as the type's POST/PATCH paths. Adapters read anything the compare needs (catalogue members, group links) in `Load`, where a failed read fails the apply.

Events: `ObjectEventPayload.ExternalID` (additive) carries the external_id on created, updated and deleted events. Audit: the Enterprise audit middleware records every request, with the action derived from the route ("Update LLM By External Id"); no-ops are recorded like any request.

## 4. API framework

`api/external_id.go`:

- `registerExternalIDRoutes[T](r, externalIDRoutes[T]{...})` registers `PUT/GET/DELETE /{resource}/by-external-id/*external_id` with the same `Write`/`Read`/`Delete` permissions as the type's routes. Hooks: `decode`, `authorize` (optional), `apply`, `load`, `remove`, `serialize`, `idOf`, `updatedAt`. Registration panics, naming the resource and the hook, when a required hook is nil (p8a.76), so a missing hook fails at boot and in every test that builds the router.
- `parseExternalIDParam`: a catch-all, decoded once; a double-encoded value is refused.
- `bindExternalRef`: reads `data.attributes.external_id`/`managed_by` next to the type's own binding (bodies are bound with `ShouldBindBodyWith`).
- `externalIDListFilterOn`: the `?external_id=` list filter.
- `ExternalRefAttributes`: `external_id`, `managed_by`, `resource_version` (updated_at, RFC 3339 to the microsecond) in every response; PUT and GET by external_id send it as `ETag`.
- `writeExternalIDError`: 400 invalid or mismatched id, 404, 409 (duplicate, immutable, natural-key conflict, with `existing_id`/`external_id`), 412 (unused, D4), 422 `{kind, missing}`, 503 lock timeout; anything unmapped is a logged 500 without detail.
- DELETE by external_id: 204, also when absent; the route emits `system.{kind}.deleted` with the external_id, so `remove` uses a no-event delete path.
- Swagger: the generic routes carry no annotations; `api/external_id_swagger.go` holds annotation-only stubs per type.

## 5. Per-type rules

| Type | References by external_id | Kept when omitted | Not managed by apply | Notes |
|---|---|---|---|---|
| LLM | `filter_external_ids` (chain order) | | slug (derived), plugins, signing keys, Workspace | slug unique across all namespaces: same-name LLMs 409; governed metadata written when sent and changed |
| App | `llm_external_ids`, `tool_external_ids`, `datasource_external_ids` | `monthly_budget`, `budget_start_date`, `is_active`, `team_id`, `tracing`, `plugin_resources`, MCP/router bindings | credential (never minted, rotated or activated), Workspace | kept-when-omitted fields written when sent, as PATCH; object gate (`appUpdateGate`) before the compare |
| Tool | `filter_external_ids`, `dependency_external_ids` | `active` | slug, file stores, submission fields, auth plugins, Workspace | self/circular dependency 400; access switches and tracing cap reset |
| Datasource | (none) | | owner (`user_id`, set on create), files, ingestion and embedding state, submission fields, Workspace | tags by name (order-insensitive); embedder compared by connection whether named by `embedder_id` or `embed_*`, unknown `embedder_id` 422, another Workspace's embedder (not the Default's) 422 `invalid_workspace` (`requireEmbedderIn`, as on POST/PATCH); a PATCH move without `embedder_id` whose stored embedder is in another non-Default Workspace 422 `invalid_workspace` (`requireEmbedderStaysIn`); credentials compared by digest; omitted connection cleared; no-op creates no embedder and starts no ingestion |
| Filter | (none) | | Workspace | `kind` script/guardrail; guardrail config compared normalized |
| Group | `catalogue_external_ids`, `data_catalogue_external_ids`, `tool_catalogue_external_ids` | | membership (`members` in the body is a 400) | hidden catalogue links kept (PATCH's rule); taken name 409, the Default group included; adopted Default can't be renamed or deleted |
| Catalogues | `llm_external_ids` / `datasource_external_ids` / `tool_external_ids` | | router and MCP server members | members written in one batch from the set `Load` read; removing members needs the type's delete permission; Default catalogues can't be deleted |
| Model price | (none) | | | (model, vendor) clash 409 naming the price |
| Secret | (none) | | | value write-only, never in responses, logs or events; `$SECRET/` value 400; 503 without `TYK_AI_SECRET_KEY`; rename/delete of a referenced secret 409 |

## 6. Edge, proto and plugins

No change. Edges key on the numeric ids; a no-op apply writes nothing, so the snapshot checksum is unchanged (tested per syncing type in `services/grpc`).

## 7. Known traps

- LLM and Tool slugs are unique across all namespaces; namespacing them is out of scope.
- `default:true` bool columns turn an explicit false into true; adapters re-write false and tests assert it.
- Write amplification: every write emits events, cluster log entries and edge pushes; no-op detection is required.
- Postgres-only behavior (advisory locks, partial indexes, concurrency) is tested on Postgres: the `*ByExternalID*_Postgres` and `*Apply*_Postgres` tests run on SQLite and Postgres in CI (`external-ids-api`, `ent-external-ids-api` suites).

## 8. Admin UI

Objects with a `managed_by` show an "Externally managed (`managed_by`)" badge in lists and on detail pages, and `external_id` read-only on detail pages; edit forms warn that changes may be overwritten by the next reconcile from `managed_by`. The forms never send `external_id` or `managed_by`, and a PATCH without them keeps both.

D3 read-only mode: `EXTERNALLY_MANAGED_READ_ONLY` (bool, default false), exposed to the console as `externallyManagedReadOnly` in `/auth/config`. When on, the console disables edit, delete, activate/deactivate, a price's quick update, LLM catalogue provider add/remove and bulk actions that include a managed object; the edit route shows a notice instead of the form. Team member management and App credential approval stay available. The API is unchanged.

## 9. Deferred

- `If-Match` / 412 (D4, p8a.13).
- Phase 2 types and the Enterprise spike (above).
- A `string external_id` field in the edge proto, for observability only.

## 10. Tests

Per type, on SQLite and Postgres: apply ×3 gives one row, one created event and no update; full replace with explicit false; references resolve, unknown 422 with nothing written, both forms 400; list filter; DELETE twice; D2 delete then re-apply; POST with a taken external_id 409; PATCH adoption once then 409; route permissions equal the id routes'; a cross-Workspace caller gets the id routes' status (Enterprise); POST/PATCH refuse unsupported `*_external_ids`. Framework: every error mapping, `/` in IDs, the nil-hook boot check, concurrent applies (10 goroutines, one row), the racing POST.

**Rebuild end to end (DoD-7, bead p8a.15; Martin's split).** (a) A Community Edition test runs a real in-process Studio (`pkg/studio`) against an empty database: it applies manifests for a Secret, an LLM, a tool, a datasource, an App and a model price by external_id, activates the App's credential (the approval step an apply never takes), makes a proxied call with the App's key, deletes everything, re-applies the same manifests and makes the call again. (b) An Enterprise API-level test adds filters, the three catalogue types and teams to the same rebuild, without a proxied call: an Enterprise Studio needs a license, which CI's Postgres job doesn't have.
