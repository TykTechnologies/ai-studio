# Roles and Permissions (Enterprise)

Roles let you give people exactly the access they need to Tyk AI Studio's administration UI and API: a platform engineer who runs models and tools but cannot change who has access, an auditor who reads the audit trail but changes nothing, a reviewer who only sees the community submission queue.

Roles are an **Enterprise Edition** feature. In Community Edition a user is either an administrator (full access) or not.

## How it works

- A **permission** is `resource:action`, for example `llms:write` or `audit:read`. Actions are `read`, `write` (create and update), `delete`, `execute` (test, call, reload, sync) and `publish` (make live: set an LLM, tool, data source, app or agent active, enable a plugin, activate a metadata schema). Write, delete, execute and publish each include read. Publish does not include write, so you can build a *submitter* role that drafts providers without releasing them and a *reviewer* role that releases them: a submitter who flips the Active switch gets `403` with `"permission": "llms:publish"`, and the switch is disabled in the form.
- A **role** is a named set of permissions.
- Roles are **assigned to users and to teams** (the API calls teams *groups*, and an assignment a *binding*; see [Words used](./workspaces#words-used-on-this-page)). Someone's access is the union of their own roles and the roles of every team they belong to, so mapping identity provider groups onto teams (see [Single Sign-On](./sso)) assigns roles automatically.
- Permissions apply everywhere: navigation, pages, buttons, and every management API call, including calls made with a user's API key.

The Portal and Chat surfaces are unchanged: whether a user sees them is still controlled by the *Show Portal* and *Show Chat* switches, and what they see inside them by their teams' catalogues.

## Built-in roles

| Role | Use it for | What it can do |
|---|---|---|
| **Owner** | The people ultimately responsible for the installation | Everything, including making other Owners. The last Owner can never be removed. |
| **Administrator** | Day-to-day platform administrators | Everything, except granting or revoking Owner. |
| **Editor** | Engineers who build and operate AI resources | Create, change, delete and test LLM providers, tools, data sources, filters, apps, credentials, secrets, chats, agents, catalogues and edge gateways. Cannot manage users, teams, roles or identity providers, install plugins, change governance schemas, or read conversation transcripts, captured trace content, proxy logs, tool decisions, vendor usage, exports or the audit trail. Can read the Compliance pages. |
| **Viewer** | People who need to look but not touch | Read-only access to configuration, analytics and the Compliance pages. Cannot read conversation transcripts, captured trace content, proxy logs, tool decisions, vendor usage, audit records, exports, credentials or identity provider settings. |
| **Auditor** | Compliance and security reviewers | Viewer plus the audit trail, proxy logs, conversation transcripts, tool decisions, vendor usage and existing exports. Still no captured trace content, credentials or identity provider settings. |

Built-in roles cannot be edited. To customise one, **clone** it and adjust the copy.

The first user of the installation is the Owner. On upgrade, every existing administrator becomes an Administrator; everyone else keeps their Portal and Chat access with no administrative role.

## Managing roles

Open **Access → Roles** in the administration UI (you need the `roles:read` permission to see it and `roles:write` to change anything).

- **Add role** opens the permission matrix: one row per resource, grouped like the navigation, with a column per action. Ticking write, delete or execute also ticks read. Rows marked with a shield expose sensitive data; rows marked with a key can grant access to other people.
- **Clone** a built-in role to start from a known set, then remove or add what you need.
- **Delete** removes the role from every user and team that had it.

### Assigning roles

- **Users → Edit user** has a *Roles* selector. Roles assigned here belong to the user directly.
- **Teams → Edit team** has a *Roles* section. Every member of the team inherits those roles.
- A user's page shows their roles and an *Effective permissions* panel that merges direct and team roles.

The Owner role can only be assigned to users (not teams) and only by another Owner.

Adding someone to a team gives them the team's roles, so it follows the same rule as assigning a role: unless you are a full administrator (Owner or Administrator), you can add a member to a team, yourself included, only when every role the team has holds just permissions you hold yourself. This applies whether you edit the team or the user's teams and roles. Adding a member to a team that has Administrator, or any other role holding every permission, needs a full administrator. So does taking a full administrator out of such a team, or deleting such a team while a full administrator is a member, since that removes their access. Such a team with no full administrator in it can be deleted with `groups:write`. Removing anyone else is unaffected. A refusal is `403` with `"code": "permission_denied"`, and its detail names the permission you lack.

### Roles within a Workspace

A role can also be assigned **within a [Workspace](./workspaces)**, to a user, a service account or a team, from the Workspace's **Access** tab. It then applies only to that Workspace's objects:

- Only the role's permissions on Workspace objects count there (model providers, Apps, tools, data sources, routers, catalogues and the other kinds listed in [Workspaces](./workspaces#what-is-visible-across-workspaces)). Its permissions on global resources (users, teams, roles, plugins, webhooks, edges, analytics, spend anomalies, settings) **do not apply inside a Workspace**: give those with a global role.
- *Administrator* within a Workspace means everything inside that Workspace, not administration of the installation.
- The Owner role cannot be assigned within a Workspace (`409 owner_scope_forbidden`).
- Assigning roles within a Workspace needs `roles:write` globally.

Roles assigned globally, like every assignment made before Workspaces existed, apply in every Workspace. A user's *Effective permissions* panel shows the global permissions and, separately, what each Workspace grants.

## Recipes

- **Operator** who can push configuration to edge gateways and test filters but not change them: clone Viewer, add `edges:execute`, `filters:execute`, `tools:execute`. For the Tyk Operator (automation managing its own objects), see the [Operator recipe](./workspaces#operator-recipe).
- **Submission reviewer**: clone Viewer, add `submissions:write` and `submissions:execute`, remove everything outside Community if you prefer. To let reviewers publish approved tools or data sources into catalogues at approval time, also grant `tool-catalogues:write` and/or `data-catalogues:write`; without them they approve without assigning catalogues.
- **LLM submitter / LLM reviewer**: a new role with `llms:read` and `llms:write` can create and edit providers but not set them active; add `llms:publish` for the reviewer who releases them. A role holding only `llms:publish` can activate and deactivate providers through the Activate action but cannot edit them. To make the reviewer record something (an "Approving reviewer", say), add a governance metadata field marked *Required to publish*: submitters can save without it, and activation is refused until it is filled.
- **One plugin only**: every installed plugin with pages or resource types appears in the Plugins group of the matrix under its own name, with read (open its pages and configuration), write (call its actions, edit its configuration) and execute. Tick those instead of `Installed plugins: execute`, which unlocks every plugin at once. Grants on a plugin that is later uninstalled are kept on the role and listed as "Not installed" until it returns.
- **Inside a plugin**: plugins can declare finer rows beneath their own entry (for example the Asset Catalog's *Asset types*, *Assets*, *Access requests* and one *Assets: &lt;type&gt;* row per asset class, each with read/write/delete/publish). Which plugin actions each row unlocks is documented by the plugin; `Installed plugins: execute` or Administrator still grants everything.
- **LLM cost analyst**: a custom role with only `analytics:read` and `model-prices:read`.

## Permissions reference

Every permission the role editor offers, in the same groups. Write, delete, execute and publish each include read. What *execute* and *publish* mean for each resource is shown as a tooltip in the role editor.

- **Workspaces** says how the permission behaves when it is given within a [Workspace](./workspaces): **Global** permissions count only when given globally (a few read-only [lookups](./workspaces#lookups-for-the-forms) on users, teams, namespaces and metadata also answer, in reduced form, someone who may write Apps, data sources or model providers within a Workspace); **Shared building block** objects can be read from every Workspace and changed only in their own; **Owned** objects are hidden outside the Workspaces a person has a role in; **Follows its App** is governed by the App's Workspace.
- **Marked** repeats the role editor's markers: *sensitive* rows (a shield) expose sensitive data, and *grants access* rows (a key) can give access to other people.

Installed plugins with pages or resource types add their own rows to the Plugins group (see [Recipes](#recipes)).

| Group | Resource | Permission | Actions | Workspaces | Marked |
|---|---|---|---|---|---|
| Analytics | Analytics | `analytics` | read | Global |  |
|  | Proxy logs | `proxy-logs` | read | Global | sensitive |
|  | Agent traces | `traces` | read, write, delete, execute | Global |  |
|  | Agent trace content | `trace-content` | read | Global | sensitive |
|  | Spend anomalies | `spend-anomalies` | read, write | Global |  |
| Plugins | Installed plugins | `plugins` | read, write, delete, execute, publish | Global | grants access |
|  | Marketplace | `marketplace` | read, write, delete, execute | Global |  |
| Model management | Model providers | `llms` | read, write, delete, publish | Shared building block |  |
|  | Model prices | `model-prices` | read, write, delete | Global |  |
|  | Model routers | `model-routers` | read, write, delete, publish | Owned |  |
|  | Semantic routers | `semantic-routers` | read, write, delete, publish | Owned |  |
|  | Embedders | `embedders` | read, write, delete | Shared building block |  |
| Context management | Data sources | `datasources` | read, write, delete, execute, publish | Shared building block |  |
|  | Tools | `tools` | read, write, delete, execute, publish | Shared building block |  |
|  | MCP servers | `mcp-servers` | read, write, delete, execute, publish | Shared building block |  |
|  | Filters | `filters` | read, write, delete, execute | Shared building block |  |
|  | File stores | `filestores` | read, write, delete | Shared building block |  |
|  | Tags | `tags` | read, write, delete | Global |  |
| Community | Submission queue | `submissions` | read, write, execute | Global |  |
|  | Attestation templates | `attestation-templates` | read, write, delete | Global |  |
| Access | Users | `users` | read, write, delete | Global | grants access |
|  | Teams | `groups` | read, write, delete | Global | grants access |
|  | Roles | `roles` | read, write, delete | Global | grants access |
|  | Workspaces | `workspaces` | read, write, delete | Global | grants access |
|  | Identity providers | `sso-profiles` | read, write, delete | Global | sensitive, grants access |
| Governance | Audit trail | `audit` | read | Global | sensitive |
|  | Compliance | `compliance` | read | Global |  |
|  | Metadata schemas | `metadata` | read, write, delete, publish | Global |  |
|  | Policy packs | `policy-packs` | read, write, delete, publish | Global | grants access |
|  | Agent types | `agent-types` | read, write, delete | Global |  |
|  | Tool decisions | `tool-decisions` | read | Global |  |
|  | Agent integrity | `agent-integrity` | read, write | Global |  |
|  | Vendor usage | `vendor-usage` | read, write, delete, execute | Global | sensitive, grants access |
|  | Log exports | `exports` | read, write | Global | sensitive |
|  | Webhooks | `webhooks` | read, write, delete, execute | Global | sensitive, grants access |
| Settings | Tyk connections | `tyk-connections` | read, write, delete, execute | Global | sensitive, grants access |
|  | Secrets | `secrets` | read, write, delete | Shared building block |  |
|  | Branding | `branding` | read, write | Global |  |
| AI Portal | Apps | `apps` | read, write, delete, publish | Owned |  |
|  | Credentials | `credentials` | read, write, delete | Follows its App | sensitive |
|  | MCP credentials | `mcp-credentials` | read, write, delete, execute | Follows its App | sensitive, grants access |
|  | Edge gateways | `edges` | read, write, delete, execute | Global |  |
| Chat | Chats | `chats` | read, write, delete | Global |  |
|  | Agents | `agents` | read, write, delete, execute, publish | Owned |  |
|  | Model call settings | `llm-settings` | read, write, delete | Global |  |
|  | Chat history | `chat-history` | read, write, delete | Global | sensitive |
| Catalogs | LLM catalogues | `catalogues` | read, write, delete | Owned |  |
|  | Data catalogues | `data-catalogues` | read, write, delete | Owned |  |
|  | Tool catalogues | `tool-catalogues` | read, write, delete | Owned |  |

**Links between coding sessions and agent traces** need both `analytics` and `traces` read. Together they can show who is behind a pseudonym in a trace. So can `traces` read with `proxy-logs`, `tool-decisions`, `compliance` or `agent-integrity` read: see [Privacy](./agent-traces-and-coding-sessions.md#privacy).

Built-in roles map onto this table as follows. **Editor** has everything except `roles`, `workspaces`, `sso-profiles`, `audit`, `exports`, `proxy-logs`, `chat-history`, `trace-content`, `tool-decisions` and `vendor-usage`; it only reads `users`, `groups`, `metadata`, `traces`, `spend-anomalies`, `policy-packs` and `agent-integrity`, and has only read and execute on `plugins` and `marketplace`. **Viewer** has read on everything except `proxy-logs`, `chat-history`, `exports`, `audit`, `credentials`, `sso-profiles`, `trace-content`, `tool-decisions` and `vendor-usage`. **Auditor** is Viewer plus read on `audit`, `proxy-logs`, `chat-history`, `exports`, `tool-decisions` and `vendor-usage`. Owner and Administrator have everything.

## API

Everything the UI does is available under `/api/v1/rbac/`:

```
GET    /api/v1/rbac/permissions            the catalogue (also tells you whether roles are enabled)
GET    /api/v1/rbac/me                     your effective permissions and roles
GET    /api/v1/rbac/roles                  list roles
POST   /api/v1/rbac/roles                  {"name": "...", "description": "...", "permissions": ["llms:read", ...]}
PATCH  /api/v1/rbac/roles/:id              omitted keys keep their values; "permissions": [] clears
DELETE /api/v1/rbac/roles/:id
POST   /api/v1/rbac/roles/:id/clone        {"name": "..."}
GET    /api/v1/rbac/bindings?subject_type=user&subject_id=42   add scope_type=global|workspace (and scope_id) to filter
POST   /api/v1/rbac/bindings               {"subject_type": "user"|"group", "subject_id": 42, "role_id": 3}
                                            within a Workspace: add "scope_type": "workspace", "scope_id": "7"
DELETE /api/v1/rbac/bindings/:id
GET    /api/v1/rbac/users/:id/effective
```

You can also pass `role_ids` when creating or updating a user through `/api/v1/users`.

A request your role does not allow returns `403` with `"code": "permission_denied"` and the missing permission:

```json
{"errors":[{"title":"Forbidden","detail":"missing permission llms:write","code":"permission_denied","permission":"llms:write"}]}
```

In Community Edition, or when the license does not include roles, the role management endpoints return `402` with `"code": "enterprise_required"`.

## Things to know

- **API keys.** A user's API key has exactly the user's permissions, globally and within each Workspace. A key is shown in full only in the response that issues it (creating a service account, or rolling a key); every other response, for every caller and for your own key too, shows at most its last four characters.
- **`is_admin`.** The legacy flag is still reported and still accepted by the API: it now means "holds Owner or Administrator", and setting it adds or removes the Administrator role. Omitting it leaves roles alone. Only a full administrator (Owner or Administrator) can set or clear it; removing it from an Owner also needs an Owner.
- **Administrator accounts.** `users:write` does not make someone a full administrator. Changing, deleting, disabling or enabling an Owner or Administrator account, setting its password or sending it a reset email, and rolling or revoking its API key all need a full administrator. Anyone else gets `403` with `"code": "permission_denied"` and the detail "this action requires full administrator access".
- **No grant beyond your own.** Unless you are a full administrator (Owner or Administrator), a role you create, edit or clone can hold only permissions you hold yourself, and a role you assign can hold only permissions you hold (for an assignment within a Workspace, the permissions you hold in that Workspace). Assigning or removing the Administrator role, or any other role that holds every permission, needs a full administrator. A refusal is `403` with `"code": "permission_denied"`, and its detail names the permissions you lack.
- **Identity provider settings** follow the `sso-profiles` permission. The old per-user "access to IdP configuration" switch is no longer used; administrators who lacked it gain that access through the Administrator role, and the server logs who they were at startup.
- **Audit trail.** Role and assignment changes are recorded like any other change, with diffs. Requests refused for lack of permission are recorded too, including reads.
- **Guardrail exceptions and capability.** Attesting or changing an app's [guardrail capability](./guardrails.md#app-guardrail-capability) and approving a [guardrail exception](./guardrails.md#exceptions-softening-a-verdict-for-one-app) are for full administrators only (Owner or Administrator); no custom role can grant them. Anyone with `apps:write` can propose an exception, edit or retire one (an edit to an approved exception returns it to proposed), and `apps:delete` deletes one. App owners can report a blocked request as a false positive from the Portal, which proposes an exception for a full administrator to review; they cannot approve it.
- **Plugins.** Admin plugin pages require `plugins:execute` unless the plugin's manifest names another permission (`mount_config.required_permission`). Plugins receive the caller's permissions alongside the existing `is_admin` flag.
