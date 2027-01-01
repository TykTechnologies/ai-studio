# Projects: billable budget codes (Enterprise)

Projects charge AI spend to a **budget code** (a charge number). A project has its own assets, members, keys, budget and governance views. Jira: TAS-78 (attribute spend to the active project's budget code), TAS-79 (switch project without new Apps or keys), TAS-80 (multi-team budget accounting). Epic: `midsommar-clean-uise`.

The story: an administrator creates a project with a budget code, a budget and a set of portal assets, and invites people. A member accepts the invite and gets a ready-to-use project key, with no App to build and no approval to wait for. Every request made with that key is charged to the project's budget code. Someone who works on several projects can (when an administrator allows it) use one **personal key** and pick the project per request with the `X-Tyk-Project` header. Finance and administrators see and enforce spend per project and per member, and export it for chargeback, knowing that no request is counted twice.

Projects are an Enterprise feature. In Community Edition the tables exist but stay empty, every project endpoint answers **402** `enterprise_required`, spend records carry no project, and a request that sends `X-Tyk-Project` is refused (400 `enterprise_required`) rather than charged to nothing (see [Community Edition](#8-community-edition)).

## 1. Concepts

| Term | Meaning |
|---|---|
| **Project** | The billable unit: a budget code, an asset set, a budget ceiling and a default member allocation. Belongs to exactly one Workspace. |
| **Budget code** | Unique across all live projects (not per Workspace: chargeback codes are global). Compared without regard to case after trimming. Header-safe: `^[A-Za-z0-9][A-Za-z0-9._/-]{0,63}$`. Every spend record stores a snapshot, so changing a code never rewrites history. |
| **Member** | A user who accepted an invite. Status `active`, `suspended` (credential off) or `removed` (left or removed; the member App is deactivated and kept for history). |
| **Member App** | The App created when a member joins: `apps.project_id` set, `apps.managed_by_project = true`, owned by the member, in the project's Workspace, named "<project name>: <user name>", holding a copy of the project's assets. Its spend is the member's spend in the project. |
| **Pinned ordinary App** | A user-built App that an administrator pinned to a project (`apps.project_id`) for charging only. Its assets stay its own. |
| **Agent member** | An agent that is a member: `project_members.kind = 'agent'`, no user, its App of kind `agent` owned by the project. See [AgentIdentity.md](AgentIdentity.md). |
| **Personal key** | A user-level gateway credential (`credentials.kind = 'personal'`). Each request resolves it to one of the user's member Apps. It is never the management "My API key", which does not open the gateway. |
| **Project Lead / Project Coordinator** | Fixed per-project roles held through `project_roles` (section 9). |

Projects are separate from Teams (`models.Group`). Teams keep their meaning (access, team budgets, SSO). A request counts against at most one project and, as before, exactly one team (section 12).

## 2. Decisions

| # | Decision |
|---|---|
| D1 | A project is a new Enterprise entity, separate from Teams. A request counts against at most one project and, unchanged, one team. |
| D2 | A project belongs to one Workspace. Its member Apps are created there, and its assets must be ones an App in that Workspace may hold. |
| D3 | A project has a name, a unique budget code, a description, Leads and Coordinators, an asset set (LLMs, tools, datasources, MCP servers, model routers, semantic routers, plugin resources), a budget ceiling (amount, period, start date, enforcement) and a default member allocation. The asset set is privacy-checked as a whole. |
| D4 | Invite only in v1. Invites go to users or email addresses. Teams are not invited: being in a team does not make someone part of a billable project. |
| D5 | Accepting an invite creates a pre-approved member App with one key. Assets are copied into it (materialized, not resolved live) and are read-only on the App. |
| D6 | An asset change updates every member App in one transaction. Edges get it as any App edit, without a push; the project shows the impact first. (Changed 2026-12: an administrator had to push, and the project showed the pending push.) |
| D7 | One key per member App, bound to its project for good, revocable and rotatable like any App credential. |
| D8 | Personal key: global setting `personal_keys_enabled` (default off). A user with two or more active memberships may create one. It works with `X-Tyk-Project: <budget code>`; without the header it charges the user's default project. It is suspended (not deleted) when the setting is off or the user drops to one membership, and resumes when both conditions hold again. |
| D9 | `X-Tyk-Project` is also accepted on a member App's key and on a pinned App's key, but only naming that App's own project; anything else is 403. On an unpinned ordinary App it is 403: fail closed, never silently ignored. |
| D10 | Ordinary Apps behave as before. An administrator may pin one to a project. With `require_project` on (default off), an unpinned ordinary App is refused at request time and cannot be created or approved without a pin. |
| D11 | The project ceiling is enforced (`alert_only` or `hard_block`, as team budgets). A member's allocation (the default or an override) is their member App's budget. Allocations may add up to more than the ceiling: allowed, with an `over_allocated` warning. |
| D12 | Rate limits stay per App, so per-App rules apply per membership. A cap across all of a user's projects uses the existing `user_id` dimension. |
| D13 | Two fixed per-project roles, Project Coordinator and Project Lead, inside the existing RBAC framework (section 9). |
| D14 | Chat gets the minimum: a chat session may name one of the user's projects, and its records carry it. Chat is not budget-checked and assets are not matched. |
| D15 | Projects get their own Projects section in the portal. Member Apps never appear in the Apps list. |
| D16 | TAS-51 token auth (third-party IdP OAuth) is in scope: a token client bound to a member or pinned App charges that App's project. Studio's own OAuth server only authorizes MCP and tool paths and carries no spend. |
| D17 | Project budget alerts use the existing team budget alert path (notification dedupe, template, events, audit), not the spend anomaly outbox. |
| D18 | Governance reads `llm_chat_records` through the `(project_id, time_stamp)` index. It does not depend on the spend anomaly roll-ups. |
| D19 | Everything downstream is App-keyed: a project request is a request of an App whose `project_id` is set. Attribution, App budgets, ceilings (as App blocks), edges and analytics reuse the App machinery. Only the personal key needs per-request resolution. |

## 3. Data model

The first release is **SchemaVersion 56** (additive; `MinReaderSchemaVersion` stayed 42). Later: 77 agent members (raises the minimum reader), 78 token mappings that name a project, 80 expected agent types. Older code ignores the new columns: a record it writes carries no project, an App it saves keeps its project (it never names the columns), and a personal key (a credential with no App) authenticates nothing there.

**New tables** (`models/project.go`):

| Table | Columns and rules |
|---|---|
| `projects` | `gorm.Model`; `workspace_id` (stamped and kept on update like every Workspace object); `external_id`, `managed_by` (`ExternalRef`); `name`; `budget_code` (trimmed, size 64); `code_key` (lower-cased code, unique among live rows: `idx_projects_code_key`); `description`; `status` (`active`, `archived`); `monthly_budget` (nil: no ceiling, 0: refuse, > 0: the ceiling per period); `budget_period` (`""` monthly, `monthly`, `weekly`, `daily`); `budget_start_date`; `enforcement` (`alert_only` default, `hard_block`); `default_member_allocation` (nil: no allocation of its own); `expected_agent_types` (JSON list of catalog ids; empty expects nothing) and `agent_type_mismatch_action` (`flag` default, `refuse`). |
| `project_assets` | `project_id`, `asset_type` (`llm`, `tool`, `datasource`, `mcp_server`, `model_router`, `semantic_router`, `plugin_resource`), `asset_id` (numeric id as a string; `<plugin_id>:<slug>:<instance>` for plugin resources). Unique per project, type and id. |
| `project_members` | `project_id`, `kind` (`user`, `agent`), `user_id` (0 for an agent; unique per project for users, as `app_id` is for agents), `status` (`active`, `suspended`, `removed`; `pending` for an agent that waits for approval), `allocation` (nil follows the default), `app_id` (the member App), `joined_at`, `removed_at`, `invited_by`. A removed member keeps the row and the App; rejoining reuses both. |
| `project_invites` | `project_id`, `user_id` (nullable), `email` (lower-cased, trimmed), `status` (`pending`, `accepted`, `declined`, `revoked`, `expired`), `allocation` (becomes the member's override on accepting), `invited_by`, `expires_at` (default 14 days), `accepted_at`, `token_hash` (email link; never returned). At most one pending invite per project and user, and per project and email (partial unique indexes). |
| `project_roles` | `project_id`, `user_id` (unique pair: one role per user per project), `role` (`lead`, `coordinator`), `assigned_by`. |
| `project_settings` | One row: `personal_keys_enabled`, `require_project` (both default false; a missing row means the defaults). |

**New columns:**

| Column | Meaning |
|---|---|
| `apps.project_id` (index `idx_apps_project_id`), `apps.managed_by_project` | The project an App's spend is charged to; whether it is a member App. Written only by `models.SetAppProject` or the member App's insert. The App `BeforeUpdate` guard (`keepProjectOnUpdate`) leaves them alone unless a statement selects them by name, and refuses a map update that names them without selecting them. Object hooks cannot change them (`models.KeepProjectID`, as `KeepWorkspaceID`). |
| `credentials.kind`, `credentials.user_id`, `credentials.suspended_reason` | `""` is an App key (every existing row); `personal` is a personal key (user set, no App; one live per user, `idx_credentials_personal_user`). `suspended_reason` says why a credential was switched off by its project rather than revoked, so it can be resumed: `personal_keys_disabled`, `too_few_memberships`, `membership_suspended`, `membership_removed`, `project_archived`. |
| `users.default_project_id` | The project a personal key charges when a request names none. |
| `llm_chat_records.project_id`, `llm_chat_records.budget_code` | The project the spend is charged to and its code when the record was written (snapshot). Index `idx_llm_chat_records_project_time (project_id, time_stamp)`. NULL and `''` when none. |
| `llm_chat_records.request_id`, `llm_chat_records.source` | `request_id`: the gateway's request ID, the same value as `proxy_logs.request_id` (the `X-Tyk-AI-Request-ID` the gateway answered with), so a spend record links to its proxy log rows; not unique (a guardrail judge run carries the ID of the request it judged); empty for chat; index `idx_llm_chat_records_request_id`. `source`: `studio` (embedded gateway, chat, judge runs) or `edge` (ingested from a Microgateway). Both NULL on rows written before them. |
| `proxy_logs.project_id` | The project the request was charged to. |
| `native_resources.project_id` | The creating request's project, so usage accounted later (async batches) is charged to it. |
| `chat_history_records.project_id` | The project a chat session's spend is charged to. |

**Edges** (microgateway, own schema goldens in `microgateway/internal/database/`): credentials gain `user_id`, `kind` and `default_project_id`; Apps gain `project_id`, `project_code`, `project_archived`, `expected_agent_types` and `agent_type_mismatch_action`. The sync proto (`proto/config_sync.proto`) adds the same fields additively to `SyncedCredential` and the App config. Zero values leave the config checksum of Apps without a project unchanged. The analytics pulse does not change (the hub derives the project from the record's App), nor does budget sync (ceilings reach edges as App blocks).

## 4. Lifecycles

**Create** (administrator with `projects` write in the Workspace): details (name, code, description, Workspace, Leads and Coordinators), assets (only those an App in that Workspace may hold; privacy checked as for Apps), budget, invites. The Operator and Terraform use `PUT /api/v1/projects/by-external-id/:eid`.

**Invite** (administrator, Lead or Coordinator): to a user or an email address, by email and in-app notification, shown in the portal's Invites inbox. Email invites for people with no account yet are matched when the account is created or first logs in (SSO provisioning, admin-created users) if Studio trusts the email. A self-registered account whose email is not verified never matches automatically. Invites can be resent and revoked, and expire (default 14 days). Inviting an existing member is refused.

**Accept**: creates the member App in the project's Workspace with the project's assets, the member's allocation as its budget, the project's period, an active credential, already approved. License limits (`models/entitlements.go`) apply: a refused join says why and leaves the invite pending. The App's team is stamped as for any App (the owner's resolved team). **Decline** closes the invite and notifies the Leads and Coordinators.

**Leave / remove**: the member App is deactivated (credential off) and kept for history and reports. Rejoining needs a new invite and reactivates the same App with the current assets. **Suspend / reactivate** (administrator, Lead or Coordinator) switches the credential off and on.

**Asset change** (administrator or Lead): preview first (affects N member Apps, M on edges in which namespaces). One transaction then updates every member App. Edges get the App changes without a push, as any App edit ([Why changes wait for a push](../docs/site/docs/edge-gateways.md#why-changes-wait-for-a-push)); only what the assets point to (models, tools, data sources) is staged. A Lead may add only assets they could use in an App of their own (their portal catalogue entitlements) and may remove any. Removing an asset removes it from every member App at once.

**Allocation change** (administrator or Lead): a new default changes every member still on the default; an override changes one member. Applied as the member App's budget.

**Archive**: requests for the project with member keys and personal keys are refused (member credentials off, reason `project_archived`). History and reports stay. **Delete** is allowed only for a project with no spend history; otherwise archive it.

**User disabled or deleted**: their Apps behave as before (credentials off; orphaned Apps release allocations), their memberships become removed, and their personal key goes with them.

**Member App guard**: the App API, the portal and object hooks may not change a member App's assets, project, owner, Workspace, budget, period or name, nor delete it. They get **409** `managed_by_project` (remove the member instead). Binding a token-auth client to a member App is allowed (D16).

## 5. Request attribution and resolution

| Credential | No header | `X-Tyk-Project` = own project | Other code |
|---|---|---|---|
| Member App key | the member App's project | OK | 403 `project_mismatch` |
| Pinned ordinary App key | the pinned project | OK | 403 `project_mismatch` |
| Unpinned ordinary App key | no project (400 `project_required` when `require_project` is on) | 403 `project_not_applicable` | 403 `project_not_applicable` |
| Personal key | the user's default project; 400 `project_required` if none is usable | the user's active member App in that project | 403 `project_not_allowed` (not a member, unknown, removed), 403 `project_archived`, 403 `membership_suspended` |
| Token-auth client (TAS-51) | its bound App's project, as an App key | as an App key | as an App key |

- A personal key is resolved at authentication, and the request continues **as the member App**. Budgets, rate limits, filters, plugins, analytics and traces need nothing new.
- The header value is matched like a budget code (trimmed, without regard to case). The header is carried across the `/ai/` to `/llm/call/` loopback and resolves the same way on the inner hop. It is **always stripped before the vendor**.
- The response carries `X-Tyk-Project: <code>` with the resolved budget code when there is one.
- Refusals use the error envelope of each API shape (OpenAI, Anthropic, bridges) with the codes above and a message naming the code. The codes and statuses are in `services/projects/errors.go`.
- **Stamping**: the analytics team stamper also sets `project_id` and `budget_code` from the App's project (same one-minute cache). Member Apps never change project. A re-pinned ordinary App moves only spend recorded after the change, give or take that cache window. Edge records are stamped the same way at the hub. Async native batches take the project from `native_resources`. Chat records take the session's project (D14).

### Expected agent types (TAS-107)

A project can list the agent types its LLM requests should come from. `AgentTypeRule.Check` (`services/projects/agent_types.go`) decides, and `checkAgentType` (`proxy/project_agent_type.go`) applies it as the last step of authentication:

| The request's agent type | `agent_type_mismatch` on the chat record | With action `refuse` |
|---|---|---|
| On the list | none | served |
| None | `unknown` | served |
| Another one, declared or detected | `unexpected` | served |
| Another one, verified (`token` or `registry`) | `unexpected` | 403 `agent_type_not_expected` |

- **LLM requests through hub-managed Microgateways only.** Studio's embedded gateway carries no rule. Tool, data source, discovery and plugin endpoint requests are not checked.
- The agent's version never counts. A declared type also matches by its catalog id (`claude-code` is `claude_code`).
- The rule is checked once per request. The inner hop of the `/ai/` loopback, and each LLM it tries, goes by the outer hop's decision.
- A refusal comes before the vendor is called, in the client's error format. It leaves one blocked proxy log (`policy_violation`) and no usage.
- **Notifications**: every 10 minutes the leader replica reads the last 24 hours of `unexpected` chat records (`RunUnexpectedAgentTypeAlerts`, `services/unexpected_agent_types.go`; `projects.UnexpectedAgentTypes`). Administrators and the project's Leads get one notification per project, agent type and UTC day of its latest call (`agent_type_unexpected:<project>:<day>:<type>:<user>`), for at most 10 types per project and day in one run, verified ones first. The evidence, time and App in the text are those of one call: the latest with the strongest evidence (verified, detected, declared). A type that is on the list by now is left out. Calls without a type (`unknown`) and calls refused for their type, which have no chat record, raise none.
- Usage recorded later, for async batches and background responses, has no flag. The request that creates them is checked.
- **Writing** needs `projects` write; a Lead can't set it. New types must be in the agent type catalog (400 otherwise); stored ones stay valid when their type leaves it.
- **Edges** get the rule with the App config. A change touches the project's Apps (`touchProjectApps`), so it arrives as an App edit, without a push. Edges without the capability `expected_agent_types_v1` ignore it; `GET /projects/:id/older-edges` lists them in `without_agent_types`. An edge that can't read its stored list logs a warning with the App id, and expects nothing.

## 6. Enforcement

- **Member allocation** is the member App's budget, enforced wherever App budgets are (embedded gateway and edges). Alerts (at 80% and 100% unless the budget has other thresholds, `budget-settings`) are App alerts (member, owners, administrators), with recipients extended to the project's Leads and Coordinators, and the event `budget.project.member_threshold` alongside.
- **Project ceiling**: the Enterprise budget service gets a project checker beside the team checker, keyed by `app.ProjectID`, without changing the `CheckBudget` signature. Spend is the sum of the cost of records with that `project_id` in the project's period (all Apps, deleted ones and chat included), tracked in the Enterprise period-spend tracker. With `hard_block`, every member and pinned App of the project is refused once spend reaches the ceiling (at once for a ceiling of 0). Mixed currencies refuse, as team budgets do.
- **Edges**: the Enterprise edge blocks add the App IDs of a blocked project's member and pinned Apps to the existing blocks map, as team blocks do, so edges of any version enforce ceilings. Allocations reach edges as App budgets.
- **Alerts**: the ceiling alerts at 80% and 100% (or its own thresholds), once per period per amount, to administrators, Leads and Coordinators, by email and in-app (`templates/project_budget_alert.tmpl`), with the event `budget.project.threshold` and a SYSTEM audit entry. `budget.project.over_allocated` fires when allocations first exceed the ceiling after a change.
- **Report**: `GET /api/v1/projects/:id/budget` returns the ceiling, period, spend (API and chat, split by currency), allocated and unallocated, the flags `over_budget`, `blocking` and `over_allocated`, and per-member rows (`projects.BudgetReport`). `POST /api/v1/projects/:id/budget/reset` starts a new period now.

## 7. Personal keys

- Off by default (Settings > Projects, `personal_keys_enabled`). A user is eligible when the setting is on and they have at least two active memberships. Creating one requires choosing a default project among them.
- One per user: create, show (per the existing credential rules), rotate, revoke. Stored as a credential with `kind = 'personal'` and `user_id`, hashed like App keys.
- Suspended (refused like a revoked key) when the setting is turned off (`personal_keys_disabled`) or the user has fewer than two active memberships (`too_few_memberships`). It resumes automatically when both hold again. When the user leaves their default project, the default falls back to none (400 `project_required` without a header).
- **Edges**: credential sync carries personal keys (`user_id`, `kind`, `default_project_id`), and the App config carries `project_id` and `project_code`. The edge resolves the header to the user's active member App with that code. Edges that predate this find no App for a personal key and refuse it (fail closed). Only edges with `projects_v1` read, validate and strip `X-Tyk-Project`. Older edges ignore it, forward it to the vendor, accept another project's code and do not apply `require_project` (DESIGN section 7). Edges report `projects_v1` when they register, and `personal_keys_v1` too when they run full credential sync (`EDGE_CREDENTIAL_SYNC=full`, Enterprise). A personal key has no App of its own, so only an edge with the synced list can resolve it: an edge that validates on demand (the default) refuses it with 403 `personal_keys_unavailable`. The admin UI (the project page and Settings > Projects) warns, in separate lists, about edges serving project Apps without `projects_v1` and edges without `personal_keys_v1`.

## 8. Community Edition

`services/projects.NewService` returns the community stub unless the Enterprise factory is registered (`RegisterEnterpriseFactory`, from `enterprise/features/projects`):

- Every management and portal call answers `ErrEnterpriseFeature` (402 `enterprise_required`).
- `RequireProject` and `PersonalKeysEnabled` are false; `ProjectForApp` finds nothing, so records carry no project.
- `ResolveRequest`: an App key with no header resolves to no project (unchanged behavior). A personal key is refused (`enterprise_required`), and an App key with `X-Tyk-Project` is refused with 400 `enterprise_required` (`ErrHeaderNeedsEnterprise`), so attribution never goes missing silently.
- `MatchEmailInvites` and `UserDeactivated` do nothing.

## 9. Permissions and project roles

- New authz resource **`projects`** (scope kind `workspace_full`: hidden outside the caller's Workspaces; actions read, write, delete; privileged). Budget and asset changes need write. Governance reads need read, or a Lead or Coordinator role on that project.
- **Project roles** (`project_roles`). Two built-in, fixed system roles define what each may do, on the assigned project only:

| Action on the assigned project | Coordinator | Lead | Administrator (`projects` write) |
|---|---|---|---|
| Read the project, members, invites, budget, governance, exports | yes | yes | yes |
| Invite, resend, revoke invites | yes | yes | yes |
| Suspend, reactivate, remove members | yes | yes | yes |
| Edit assets (add only assets they could use in their own App; remove any) | no | yes | yes (any asset the Workspace allows) |
| Default and per-member allocations | no | yes | yes |
| Budget ceiling, period, enforcement, reset | no | no | yes |
| Name, budget code, Workspace, archive, delete | no | no | yes |
| Assign or remove Leads and Coordinators | no | no | yes |
| Push to edges, Settings > Projects | no | no | yes |

- Both roles are registered with the RBAC catalogue and evaluator and listed read-only on the Roles page with their exact permissions. They cannot be edited, cloned or bound through role bindings (refused with a clear error); they are assigned only from the project's page (`projects` write).
- Predictability rules: a project role adds only its fixed set, on the assigned project only, as a union with whatever the user's role bindings grant (never a restriction). It makes the assigned project visible even outside the user's Workspace bindings, but nothing else in that Workspace. Service accounts cannot hold project roles. Disabling or deleting the user, or removing the role, ends it at once on every replica. Every action is audited with the user as the actor.
- The user's effective-permissions view lists "Project Lead of <project>" and "Project Coordinator of <project>" next to their role bindings.
- Portal endpoints (`/common/...`) act only on the caller's own invites, memberships and personal key.

## 10. User interface

**Portal** (Projects section, D15): a **Projects** nav item with a badge for pending invites; **Invites** (project, budget code, invited by, assets, allocation, expiry; Join or Decline); **My projects** (name, budget code, my spend against my allocation this period, status); a **project page** with the key (copy, rotate, last used), a quick-start snippet (base URL, key, the project's LLM slugs, OpenAI and Anthropic SDK examples), what you can use, my usage (never other members' spend) and Leave. The page never says "App" or "credential". A **personal key panel** appears only when the user is eligible: key, default project, header example with SDK default headers. The Apps list excludes member Apps. Chat has a per-session project selector in the chat header.

**Admin**: a Workspace-scoped **Projects** page with the governance overview on top and the list below; a create wizard; project detail tabs **Overview** (governance), **Members**, **Invites**, **Assets** (impact preview), **Budget**, **Activity** (audit filtered to the project) and **Settings** (with the expected agent types). Assets and allocation controls are editable for Leads and read-only for Coordinators. The App form has a "Charge to project" pin field on ordinary Apps (administrators only); member Apps show a read-only "Managed by project X" banner. The user page has a Projects tab. **Settings > Projects** holds `personal_keys_enabled` and `require_project`.

## 11. Governance

One set of numbers everywhere: the same period rules as budgets, the same mixed-currency handling (a mixed period shows the per-currency split and a warning) and the same "one request, one project" rule. **Totals reconcile**: for any range, the sum over projects plus unattributed spend equals total spend.

- **Organization overview** (top of Projects): spend in projects this month against unattributed spend; projects over budget or blocking; a row per project (budget code, Workspace, spend against ceiling, forecast, allocated against ceiling, active and total members, tokens, requests, 30-day trend, flags).
- **Project Overview tab**: spend against ceiling with the period dates, forecast, allocated and unallocated, active members, cost per active member; spend over time by model or by member (top 5 and other); token mix (prompt, response, cache read, cache write); members table; spend by model and LLM; API against chat; the assets with their privacy level and how many members hold each.
- **Member drill-down**: one member's spend and tokens over time in the project, models used, current allocation.
- **User view** (admin user page, Projects tab): the user's spend in each project and outside projects, for any range.
- **Exports**: a chargeback CSV (period by budget code, optionally by member, with a currency column) and a record-level CSV (time, request id, budget code, project, member, App, LLM, model, prompt, response and cache tokens, cost, currency, API or chat, Studio or edge). Streamed, with a bounded range (at most 366 days). Leads and Coordinators get their own projects only.
  - Chargeback columns: `period_start`, `period_end`, `budget_code`, `project_id`, `project_name`, (`member_id`, `member_email` by member), `currency`, `requests`, `prompt_tokens`, `response_tokens`, `cache_read_tokens`, `cache_write_tokens`, `total_tokens`, `cost`. The period is `month` (default), `week` (ISO, Monday) or `day`. Each row's budget code is the records' own snapshot, so a renamed code keeps its old rows.
  - Record-level columns: `record_id`, `request_id`, `time`, `budget_code`, `project_id`, `project_name`, `member_id`, `member_email`, `app_id`, `app_name`, `llm_id`, `llm_name`, `model`, the token columns, `cost`, `currency`, `interaction` (API or chat) and `source` (`studio` or `edge`). `request_id` and `source` are empty on records written before they were kept.
- **Forecast**: spend so far divided by the elapsed fraction of the period, shown only after 48 hours of the period and labeled as an estimate.
- **Data**: records are read through `idx_llm_chat_records_project_time`. Member figures are the member Apps' figures. Period-to-date tiles use the Enterprise spend tracker, so they equal what enforcement refuses on.

The service types are `projects.OrgOverview`, `ProjectOverview`, `MemberUsage` and `UserProjects`; the governance bead adds their figures.

## 12. Projects and teams (TAS-80)

Projects do not change team attribution. An App is still stamped with one team when it is created (see [TeamBudgets.md](TeamBudgets.md#attribution-which-team-an-app-belongs-to)), and a spend record is still stamped with one `team_id` when it is written. A project request adds one `project_id` and `budget_code` to the same record. So:

- Team totals sum by `team_id`, project totals by `project_id`. A record is counted once in each dimension and never in two teams or two projects.
- A member App gets its team from its owner, as any App does. Team budgets and project ceilings both apply to it, independently: whichever refuses first refuses the request.
- With team budgets on, member allocations come out of the team's budget. `ApplyMemberAppBudgets` (`services/project_member_budgets.go`) checks a change for all members against each team together, then writes the Apps in the transaction that changes the project, the member's allocation or the budget reset: all or nothing. What does not fit is a 400. It names the team and the amounts for callers with read on `groups`; everyone else is told whom to ask (`teamBudgetRefusal`, `api/project_handlers.go`), and the log has the amounts. When joining is refused, the invite stays pending. The Apps of removed members and of archived projects hold none of the team's budget; rejoining and unarchiving are refused (400) when their allocations no longer fit ([TeamBudgets.md](TeamBudgets.md#decommissioning)).
- Moving an App to another team, or re-pinning an ordinary App, does not move its past spend.

### One project per coding agent (TAS-107)

Coding agents have no budget object of their own in a project. To give one a budget code, a ceiling and per-person allocations, create a project for it, such as "Claude Code", and list its agent type as expected. Nothing in the code knows this pattern; it follows from the rules above:

- **The credential decides the project, not the agent.** The ceiling holds for whatever client uses the project's keys. The expected agent types find the others, and stop them if their type is verified.
- **A person has one member App per project,** so an allocation limits one person in one agent. All their member Apps keep the owner's team, so the team budget still covers the agents together.
- **The project dimension is used up.** A request has at most one project, so spend charged to "Claude Code" can't also be charged to a customer's project.

An identity budget for the agent type (`models.IdentityBudgetAgentType`) avoids the last point: it covers the type across all projects. But it has no budget code, members or reports, and it is no substitute for traffic with keys:

- **It counts and refuses verified types only** (`BudgetIdentity`): from a sign-in token (`token`) or a registered agent (`registry`). A coding agent with a personal key or a person's App key has a detected type, so it neither counts nor is refused.
- **Hub-managed Microgateways only.** Studio's embedded gateway takes no sign-in tokens and doesn't resolve agents (`AuthHooks.ResolveAgent` is unset), so no type is verified there and its requests don't count.
- **A user's budget is different:** a personal key and a member App's key name their verified user, on the embedded gateway too. That spend counts, but only Microgateways refuse.

| Limit on | Object | Counts | Refuses in |
|---|---|---|---|
| An agent with its own budget code | project ceiling | every request of the project's Apps, and chat | both gateways |
| A person in a project | allocation (member App budget) | that App's requests | both gateways |
| A team | team budget | every App of the team, and its members' chat | both gateways |
| A verified agent type, over all projects | identity budget, `agent_type` | sign-in tokens and registered agents, through Microgateways | Microgateways |
| A verified user, over all projects | identity budget, `user` | requests of the verified user, not chat | Microgateways |

They are independent: the first one that refuses, refuses the request. Chat is never refused (D14).

## 13. API

Admin (Enterprise; Community Edition answers 402):

| Endpoint | Purpose |
|---|---|
| `GET/POST /api/v1/projects`, `GET/PATCH/DELETE /api/v1/projects/:id` | CRUD (`projects.ProjectInput`; `clear_monthly_budget` and `clear_default_member_allocation` set those to none) |
| `POST /api/v1/projects/:id/archive`, `/unarchive` | Archive |
| `PUT/GET /api/v1/projects/by-external-id/:eid` | Operator/Terraform apply and read (no DELETE by external ID) |
| `GET/PUT /api/v1/projects/:id/assets`, `POST /api/v1/projects/:id/assets/impact` | Asset set, preview |
| `GET /api/v1/projects/:id/members`, `PATCH/DELETE /api/v1/projects/:id/members/:user_id` | Members (`status`, `allocation`, `use_default`) |
| `GET/POST /api/v1/projects/:id/members/agents`, `PATCH/DELETE /api/v1/projects/:id/members/agents/:app_id` | Agent members |
| `GET/POST /api/v1/projects/:id/invites`, `POST /api/v1/project-invites/:id/resend`, `DELETE /api/v1/project-invites/:id` | Invites |
| `GET /api/v1/projects/:id/budget`, `POST /api/v1/projects/:id/budget/reset` | Budget report and reset. The ceiling, period, enforcement and default allocation are set with `PATCH /api/v1/projects/:id` (a Lead may send only the default allocation fields) |
| `GET /api/v1/projects/:id/older-edges`, `GET /api/v1/project-settings/older-edges` | Edges serving the project's (or any project's) Apps that refuse personal keys: `data` (no `projects_v1`) and `without_personal_keys` (`projects_v1` without `personal_keys_v1`). `without_agent_types` lists those that ignore the expected agent types |
| `GET/PUT /api/v1/projects/:id/roles` | Leads and Coordinators |
| `GET/PUT /api/v1/project-settings` | `personal_keys_enabled`, `require_project` |
| `GET /api/v1/analytics/projects/overview`, `/analytics/projects/:id/overview`, `/analytics/projects/:id/members/:user_id`, `/analytics/users/:id/projects`, `/analytics/projects/export/chargeback`, `/analytics/projects/export/records` | Governance and exports |

App create and update accept `project_id` (pin; administrators only). App responses carry `project_id`, `budget_code` and `managed_by_project`.

Portal: `GET /common/project-invites`, `POST /common/project-invites/:id/accept`, `/decline`, `GET /common/projects`, `GET /common/projects/:id`, `POST /common/projects/:id/leave`, `GET /common/projects/:id/key`, `POST /common/projects/:id/key/rotate`, `GET /common/projects/:id/usage`, `GET /common/projects/:id/agent-setup`, `GET/POST/DELETE /common/personal-key`, `POST /common/personal-key/rotate`, `PUT /common/personal-key/default-project`. Chat session create and update accept `project_id`; `GET/PUT /common/chat-sessions/:session_id/project` read and set it.

The generated API reference (`make swagger`) is authoritative for request and response shapes.

**Errors** (`services/projects/errors.go`): request refusals `project_mismatch` (403), `project_not_applicable` (403), `project_not_allowed` (403), `project_archived` (403), `membership_suspended` (403), `project_required` (400), `personal_keys_unavailable` (403: a personal key on an edge without full credential sync), `user_tokens_unavailable` (403: the same for a token that acts as its user), `agent_type_not_expected` (403), `managed_by_project` (409), `enterprise_required` (402; 400 for the header in Community Edition). Management errors map validation to 400, not found to 404, a duplicate budget code, a state conflict or a closed invite (declined, revoked or expired: "the invite is no longer open") to 409, and forbidden to 403; creating a personal key when not eligible is refused.

**Events**: `system.project.created`, `system.project.updated`, `system.project.deleted`, `budget.project.threshold`, `budget.project.member_threshold`, `budget.project.over_allocated`, `system.project_settings.changed`.

## 14. Compatibility

| Area | Impact | Handling |
|---|---|---|
| Existing Apps, Teams, team budgets, SSO, token auth | Unchanged unless projects are used or `require_project` is on | — |
| Schema | Additive tables and columns, one bump (56) | `MinReaderSchemaVersion` unchanged; older code ignores them |
| Proto | Additive fields on `SyncedCredential` and the App config | Old edges ignore them; checksums unchanged for Apps without a project |
| Old edges | Member and pinned App keys work fully (attribution at the hub, ceilings as App blocks, allocations as App budgets) | Personal keys refused (fail closed); `X-Tyk-Project` ignored and forwarded, `require_project` not applied; capability flag and admin warning |
| `X-Tyk-Project` | Now read, validated and stripped | Release note |
| Community Edition | The header is refused instead of forwarded | Release note |
| Access reviews | Project membership is a new path to assets | No access-review view lists project paths yet; the admin guide (`docs/site/docs/projects-admin.md#access-reviews`) says to check the projects' Assets and Members tabs and the user's Projects section |
| Rate limits | Per-App rules apply per membership | Documented (D12) |

## 15. Code map

| Path | What |
|---|---|
| `models/project.go` | Tables, statuses, budget code rules (`NormalizeBudgetCode`, `BudgetCodeKey`), `SetAppProject`, `KeepProjectID`, the App project guard, settings, partial unique indexes |
| `models/app.go`, `models/credentials.go`, `models/user.go`, `models/analytics.go`, `models/history.go`, `models/native_resource.go` | The new columns |
| `models/schema_version.go` | Version 56 entry |
| `services/projects/interface.go` | `Service`, request/response types, `HeaderProject`, event topics |
| `services/projects/errors.go` | Error codes, statuses and sentinels |
| `services/projects/agent_types.go`, `proxy/project_agent_type.go`, `grpc/snapshot_projects.go` | Expected agent types: the rule, its check and the snapshot |
| `services/projects/agent_members.go` | Agent members and pending agents |
| `services/projects/community.go` | Community Edition stub |
| `services/projects/factory.go` | Enterprise factory registration, `Deps` |
| `services/service.go` | `Service.Projects`, `ProjectsService()` (built in `InitBudgets`) |
| `services/hook_manager.go` | Object hooks cannot change an App's project |
| `pkg/authz/catalogue.go` | The `projects` resource |
| `enterprise/features/projects/` | Enterprise implementation |
| `enterprise/features/budget/` | The project ceiling checker and period spend |
| `api/project_*handlers.go`, `api/app_project_handlers.go`, `api/chat_session_project_handlers.go` | Admin, portal and chat routes |
| `analytics/project_export.go` | Chargeback and record-level CSV |
| `templates/project_invite*.tmpl`, `templates/project_budget_alert.tmpl` | Invite and budget alert emails |
| `ui/admin-frontend/src/admin/pages/projects/`, `.../components/projects/` | Admin UI |

## 16. Out of scope (follow-ups)

- Project as a spend anomaly scope (event schema v2); a shared scope-to-owners resolver. A project is already a [contributor and a filter](SpendAnomalies.md#contributors).
- Joining users to projects by IdP role.
- Open projects (request to join, with approval).
- Enforcing project ceilings in chat.

## 17. Tests

See [TESTING.md](../TESTING.md#projects-tas-787980) for the test layout, the Postgres tests and the live checks on a dev stack with a Microgateway.
