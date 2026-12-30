---
title: "Declarative Management"
weight: 75
---

# Declarative Management (external IDs)

Tools such as Tyk Operator, Terraform or a GitOps pipeline manage AI Studio by keeping a list of objects they want to exist, and applying it again and again. To do that, a tool must find the object it created before, after a retry, a partial failure, a rollback or a rebuild of the environment. AI Studio's own IDs are numbers it assigns on create, so a tool learns them only from a successful request.

Every managed object type therefore takes a **caller-defined stable ID**, the `external_id`, next to its numeric `id`. A tool chooses the `external_id` (for example `team-a/support-bot`), and **applies** the object by that ID: the same request creates the object the first time, updates it when it differs, and does nothing when it already matches.

This page is for authors of operators, Terraform providers and GitOps tooling.

## Supported types

| Type | Path segment | Edition |
|---|---|---|
| LLMs | `llms` | All |
| Apps | `apps` | All |
| Tools | `tools` | All |
| Datasources | `datasources` | All |
| Model prices | `model-prices` | All |
| Secrets | `secrets` | All |
| Spend anomaly settings | `spend-anomaly-settings` | All |
| Spend anomaly mutes | `spend-anomaly-mutes` | All |
| Filters and guardrails | `filters` | Enterprise |
| Teams (groups) | `groups` | Enterprise |
| LLM catalogues | `catalogues` | Enterprise |
| Data catalogues | `data-catalogues` | Enterprise |
| Tool catalogues | `tool-catalogues` | Enterprise |

On the Community Edition, the Enterprise types' routes exist and answer as their other routes do there (402 for teams and catalogues, 403 for filters).

Plugins, routers, MCP servers, embedders, team budgets, prompt templates, webhook targets and users don't take an `external_id` yet.

## The external_id

- **Format:** 1 to 253 characters, lowercase letters, digits, `.`, `_`, `-` and `/`, starting and ending with a letter or digit (`^[a-z0-9]([a-z0-9._/-]*[a-z0-9])?$`). A Kubernetes `namespace/name` fits as it is.
- **Unique per type:** an LLM and an App may share an `external_id`, but two live LLMs can't.
- **Set once:** once set, an object's `external_id` can't be changed or cleared through the API (409).
- **Free again after delete:** deleting an object frees its `external_id`, so the same apply creates a new object (with a new numeric `id`).

Every response of the managed types carries three attributes:

| Attribute | Meaning |
|---|---|
| `external_id` | The caller-defined ID, or `""`. |
| `managed_by` | Which tool manages the object (for example `tyk-operator`), or `""`. Free-form, up to 64 characters. |
| `resource_version` | The object's last update, RFC 3339 to the microsecond. PUT and GET by `external_id` also send it as the `ETag` header. |

## Routes

For each type, under `/api/v1`:

| Request | Result |
|---|---|
| `PUT /{type}/by-external-id/{external_id}` | Apply: 201 when created, 200 when updated or unchanged. |
| `GET /{type}/by-external-id/{external_id}` | 200, or 404 when there is none. |
| `DELETE /{type}/by-external-id/{external_id}` | 204, also when there is none. |
| `GET /{type}?external_id={external_id}` | The list, filtered to that object. |
| `POST /{type}` | Create, with an optional `external_id` and `managed_by` in the attributes. A taken `external_id` is a 409. |
| `PATCH /{type}/{id}` | Update; can set an `external_id` once (adoption, below). |

The `external_id` in the path may contain `/`. URL-encode it; the server decodes it once.

The routes carry the same permissions as the type's other routes: PUT needs the type's write permission, GET read, DELETE delete. They run every check the routes by `id` run, so a caller gets from a route by `external_id` exactly the status they would get from the matching route by `id` (PUT is compared with PATCH). A no-op apply never returns an object the caller can't see or change.

### Apply (PUT)

The body is the type's create input in the usual JSON:API shape:

```json
{
  "data": {
    "type": "llms",
    "attributes": {
      "name": "Support GPT",
      "vendor": "openai",
      "api_key": "$SECRET/OPENAI_API_KEY",
      "active": true,
      "managed_by": "tyk-operator"
    }
  }
}
```

`external_id` comes from the path. A body `external_id` that differs from the path is a 400.

**Full replace.** The body is the whole desired state of the object's operator-owned attributes (the attributes of its create input):

- An attribute you omit is reset to its **create default**, as if the object were created now (an omitted `description` is emptied, an omitted list is emptied, an omitted LLM `active` is `false`).
- An explicit `false` stays `false`.
- A few attributes have a default that depends on context rather than a fixed value. These keep their stored value when omitted, and are compared and written only when sent:

  | Type | Attributes kept when omitted | Why |
  |---|---|---|
  | Apps | `monthly_budget`, `budget_start_date` | The create default comes from the team's allocation or `DEFAULT_APP_BUDGET`; resetting it on every apply would lift a spending limit. |
  | Apps | `is_active` | Active on create only when the caller may publish (`apps:publish`). |
  | Apps | `team_id`, `tracing` | The create defaults depend on context: the team's budget allocation, and a permission gate on tracing. |
  | Apps | `plugin_resources`, MCP server and router bindings | Their targets don't take an `external_id` in this release, so a manifest can't express them; resetting them on every apply would remove bindings made in the UI. Revisited when those types get external IDs. |
  | Tools | `active` | Live on create only with `tools:publish`, otherwise a draft. |

  Changing one of them still needs the permission PATCH needs (for example `apps:publish` to activate an App).

**No-op.** When the stored object already matches the body, the apply writes nothing: no update, no `system.{type}.updated` event, no edge push, and `resource_version` stays the same. Re-applying an unchanged manifest is free.

**Never touched by an apply:** server-owned data such as App credentials and keys, slugs derived from names, usage counters and timestamps, an object's Workspace, and the relationships each type lists below as not managed.

**No Workspace moves.** On create, the object lands in a Workspace as POST decides (`workspace_id`). A PUT that names another Workspace for an existing object is a 400, whether or not anything else changed; move it with PATCH.

**Everything is checked before the first write.** Permissions, validation and every reference (by `external_id` or by numeric id) are checked before anything is written. An unknown reference is a 422 listing what's missing, and no object is created or changed.

**Concurrency.** Applies of the same object are serialized, on one replica or several. A PUT that waits more than 30 seconds for another apply of the same `external_id` gets a 503; retry it. A POST with the same `external_id` that races a PUT loses with 409, and re-applying updates the object.

### References by external_id

Relationships can be given by `external_id`, so a manifest never needs a numeric id:

| Type | Field by id | Field by external_id |
|---|---|---|
| LLMs | `filters` | `filter_external_ids` (in filter chain order) |
| Apps | `llm_ids`, `tool_ids`, `datasource_ids` | `llm_external_ids`, `tool_external_ids`, `datasource_external_ids` |
| Tools | `filters`, `dependencies` | `filter_external_ids`, `dependency_external_ids` |
| Teams | `catalogues`, `data_catalogues`, `tool_catalogues` | `catalogue_external_ids`, `data_catalogue_external_ids`, `tool_catalogue_external_ids` |
| LLM catalogues | (by external_id only) | `llm_external_ids` |
| Data catalogues | (by external_id only) | `datasource_external_ids` |
| Tool catalogues | (by external_id only) | `tool_external_ids` |

- Send one form per relationship: both is a 400.
- An unknown reference is a 422 with `meta.kind` and `meta.missing`, and nothing is written.
- Resolving references needs read permission on the referenced type (403 otherwise).
- A referenced object must exist first, so apply in dependency order: Secrets, then filters, LLMs, tools and datasources, then catalogues, then teams and Apps. A tool that depends on a tool applied later in the same manifest gets a 422 until the other one exists.
- Only PUT by `external_id` resolves these fields, except LLMs, whose POST and PATCH also take `filter_external_ids`. On the other types, a POST or PATCH body with a `*_external_ids` field is a 400 naming the PUT route, instead of dropping the field.

### Delete and re-create

DELETE by `external_id` deletes the object through the type's usual delete path and emits `system.{type}.deleted` with the `external_id`. It answers 204 when the object is already gone, so a tool can repeat it safely.

Applying the same body again after a delete always works: the new object gets a new numeric `id`, and no unique name, slug or `external_id` of the deleted object blocks it. Objects the type refuses to delete by id are refused here too (the Default team and catalogues, a secret still referenced: 400 or 409).

### Errors

Errors use the JSON:API `errors` array. The ones specific to these routes:

| Status | When |
|---|---|
| 400 | Invalid `external_id`, or one that differs from the path; both forms of a reference; a PUT that would move the object to another Workspace; a redacted placeholder sent as a secret value; a field PUT doesn't manage (for example `members` on a team). |
| 403 | The caller lacks the route's permission, or read on a referenced type. |
| 404 | GET by `external_id` when there is none, or an object the caller can't see. |
| 409 | The `external_id` is taken (`meta.existing_id`); changing a set `external_id`; a name or natural key held by another object (below). |
| 422 | Unknown references (`meta.kind`, `meta.missing`). |
| 503 | The apply lock wasn't free within 30 seconds; for Secrets also when `TYK_AI_SECRET_KEY` isn't set. |

A conflict response names the object in the way: `meta.existing_id`, and `meta.external_id` when it has one.

`If-Match` is **not supported yet**: it is ignored, and the last apply wins. `resource_version` and the `ETag` header are there for tools to record; conditional updates (412 on a stale version) will follow.

## Adopting existing objects

An apply never takes over an existing object by its name: PUT finds objects only by `external_id`. To bring an object created in the UI or by POST under management, set its `external_id` once with PATCH:

```bash
curl -X PATCH "$STUDIO/api/v1/llms/42" -H "Authorization: Bearer $TOKEN" \
  -d '{"data":{"type":"llms","attributes":{"name":"Support GPT","external_id":"team-a/support-gpt"}}}'
```

PATCH sets an `external_id` only while the object has none; a second, different one is a 409. From then on, PUT by `external_id` manages the object.

Where a PUT would clash with an existing object's unique name or natural key, it gets a 409 naming that object instead of adopting it. This holds for model prices (model and vendor), teams (name; the Default team included), Secrets (variable name), and LLMs and tools (slug, below).

## managed_by

`managed_by` records which tool manages the object. Send it in the PUT body (or on POST); it isn't part of the compared spec, so:

- a PUT without `managed_by` keeps the stored value (and is still a no-op when nothing else changed);
- a PUT with a different value changes it;
- edits in the UI, and PATCH without it, never clear it.

The admin UI shows objects with a `managed_by` as externally managed (below).

## Secrets and secret-bearing fields

- A Secret's value is write-only. Responses, logs and events never contain it, on create, update or no-op. An apply compares the value with the stored one, so re-applying an unchanged value writes nothing.
- A Secret's own value can't be a `$SECRET/...` reference (400). `$ENV/...` values follow `AI_STUDIO_ENV_REF_ALLOWLIST`, as everywhere.
- Fields that hold credentials on other types (an LLM's `api_key`, a tool's `auth_key`, a datasource's connection string and API keys, a guardrail's connection secrets) take `$SECRET/NAME` references. This is the recommended way for manifests to carry credentials, with the Secret applied by `external_id` first.
- Responses redact those fields. Sending the redacted placeholder back in an apply is a 400: an apply always states the value (or the reference), it never means "keep what's stored".

## Per-type notes

### LLMs

- Filters are given in chain order (`filters` or `filter_external_ids`), and the order is kept.
- The slug is derived from the name and must be unique across all namespaces. Two manifests (for example from two Kubernetes namespaces) that give LLMs the same name collide even with different `external_id`s: the second gets a 409 naming the LLM that holds the slug. Give managed LLMs distinct names.
- Governed metadata (Enterprise), when sent, is written only when it differs from the stored values.

### Apps

- An apply never mints, rotates or activates the App's credential. On create, the App gets a credential exactly as POST gives it. **Activating the credential is a separate approval step** for an administrator: `POST /api/v1/credentials/{id}/activate` (`credentials:write`). An apply never activates one, so a reconciled App can be used only after that approval.
- `monthly_budget`, `budget_start_date`, `is_active`, `team_id`, `tracing`, `plugin_resources` and the MCP server and router bindings are kept when omitted (above), and written when sent, as on PATCH.

### Tools

- `filter_external_ids` and `dependency_external_ids` set the tool's filters and dependencies. A dependency on itself, or a cycle, is a 400.
- The slug is unique across all namespaces, as for LLMs: same-name tools collide with a 409.
- `active` is kept when omitted (above). The REST and MCP access switches and the tracing cap reset to their defaults (off, none) when omitted.

### Datasources

- The body is the POST create input. Name, descriptions, icon, URL, privacy score, tags, the vector store connection (`db_conn_string`, `db_source_type`, `db_conn_api_key`, `db_name`), the embedder, `active`, `namespace`, the tracing cap and `allow_internal_host` are applied as a full replace; an omitted connection clears the stored one.
- Tags are matched by name, and order doesn't matter.
- The embedder can be named by `embedder_id` or by the `embed_*` fields; either way it is compared by its connection (vendor, endpoint, key, model). An unknown `embedder_id` is a 422 before anything is written.
- With Workspaces (Enterprise), `embedder_id` must name an embedder in the datasource's own Workspace or in the Default workspace. An embedder owned by another Workspace is a `422 invalid_workspace`, on PUT as on POST and PATCH. A PATCH that moves the datasource to another Workspace without naming an `embedder_id` gets the same 422 when its stored embedder belongs to a Workspace other than the destination or the Default; name an embedder in the destination (or the Default) to move it.
- Credentials are compared without being echoed, so re-applying the same connection string or key is a no-op. A redacted placeholder (including a redacted password inside `db_conn_string`) is a 400.
- The datasource's owner (`user_id`) is taken from the body on create, as on POST, and never changed by a later apply.
- Files, ingestion and embedding state aren't managed by an apply. A no-op apply resolves or creates no embedder, writes nothing and starts no ingestion or embedding job.

### Filters and guardrails (Enterprise)

- `kind` is `script` (the default) or `guardrail`; a guardrail's `config` holds its provider settings. The stored configuration is normalized, so re-applying the same configuration is a no-op.
- `mode` is `enforce` (the default) or `log_only`. Leave it out, and a [log-only filter](./filters.md#log-only-mode) enforces from the next apply.
- An unknown provider or invalid configuration is a 400, with nothing written.

### Teams (Enterprise)

- An apply sets the name and the three catalogue lists. Links to catalogues the caller can't see are kept, as on PATCH.
- **Membership isn't managed by apply.** A PUT never adds or removes members, and a body with `members` is a 400; manage members with `/groups/{id}/users`.
- `owner_ids` (the team's owners, who receive its spend anomaly notifications and see its anomalies) is managed by apply: it is fully replaced, and an omitted list empties it. Every owner must already be a member (400 otherwise), so the first apply can't name owners. Provision in this order: apply the team without `owner_ids`, add its members with `/groups/{id}/users`, then apply again with `owner_ids`.
- A PUT naming an existing team, the Default team included, is a 409 naming it. The Default team can be adopted with PATCH; after that an apply may change its catalogues but not its name, and DELETE by `external_id` refuses it.

### Catalogues (Enterprise)

- The member list is fully replaced; an omitted list empties the catalogue. Router and MCP server members aren't managed by apply.
- Removing members needs the type's delete permission, as the member DELETE routes do. The Default catalogues can't be deleted.

### Model prices

A price is unique per model and vendor. A PUT for a model and vendor that already have a price under another (or no) `external_id` is a 409 naming it; adopt it with PATCH.

### Secrets

See [Secrets and secret-bearing fields](#secrets-and-secret-bearing-fields). Renaming a secret that other objects reference, or deleting it, is refused as on the routes by id.


### Spend anomaly settings and mutes

Both need the `spend-anomalies` permission (write to apply or delete) and answer 404 while `SPEND_ANOMALIES_ENABLED` is off. They are not soft-deleted like the other types, so they behave differently on delete:

- **Settings** are one set per installation. The first apply creates them, or takes over settings saved without an `external_id`; an apply under another `external_id` is refused (409). A DELETE removes them, and the defaults apply again (enabled, medium sensitivity, no floor overrides).
- **Mutes**: an apply declares the whole mute (scope, period and reason). An update may keep a start in the past and brings back a cancelled mute, but cannot change the scope (400). A DELETE cancels the mute; it is kept, so its `external_id` stays taken.

See [Spend Anomaly Detection](./spend-anomalies.md#declarative-management) for the bodies.
## What a no-op guarantees

An unchanged apply:

- writes nothing, so `resource_version` stays the same;
- emits no `system.*` event and pushes nothing to edge gateways (their configuration checksum stays the same);
- is still recorded by the Enterprise audit trail, as every request is ("Update LLM By External Id", with the `external_id` in the URL).

Events of applies that change something carry the `external_id` in their payload, so watchers can correlate them.

## The admin UI

Objects with a `managed_by` show an **Externally managed (`managed_by`)** badge in lists and on their detail pages, and the detail page shows their `external_id` read-only. Their edit forms warn: "Changes made here may be overwritten by the next reconcile from `managed_by`."

The console never sends `external_id` or `managed_by` when it saves an object, and a PATCH without them keeps both, so editing in the UI never strips them.

**Read-only mode.** For fully managed environments, set `EXTERNALLY_MANAGED_READ_ONLY=true` (default `false`; see [Configuration](./configuration.md)). On objects with a `managed_by`, the console then disables edit, delete, activate and deactivate, a model price's quick update, adding or removing an LLM catalogue's providers, and bulk actions that include such an object. Opening an edit page shows a notice instead of the form. Managing a team's members and approving an App's credential stay available. The setting changes only the console: the API behaves the same, since the managing tool itself writes through it.

## See also

- [Secrets Management](./secrets.md)
- [Workspaces: Operator recipe](./workspaces.md#operator-recipe) (a service account and Workspace for the Operator)
- [Roles and Permissions](./rbac.md)
