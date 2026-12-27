# Team Budgets (Enterprise)

Team budgets add two things on top of the per-App and per-LLM budgets described in [Budgeting.md](Budgeting.md):

1. **Team cost reporting**: spend per team (`models.Group`, shown as "Teams" in the UI) over any date range, for every team, whether or not it has a budget.
2. **Team budget setting**: a budget per team, for each monthly, weekly or daily period, that works as both
   - a **ceiling** on the combined spend of the team's Apps, and
   - an **allocation pool** that new Apps draw their App budget from.

Team budgets are an Enterprise feature. Community Edition still attributes Apps and spend to teams (so history is in place after an upgrade), but it allocates and enforces nothing, and the team budget endpoints answer 402.

## Budget values: no limit versus zero (breaking change)

This applies to every budget: App, LLM and team.

| Value | Meaning |
|---|---|
| `null` (empty) | **No limit.** |
| `0` | **A budget of zero.** Nothing may be spent, and requests are refused. |
| `> 0` | The monthly limit. |

Before this change, any budget at or below 0 meant "no limit".

**Upgrade:**
- A one-time migration (`models.ClearLegacyZeroBudgets`, recorded in `team_budget_settings.zero_budgets_cleared`) rewrites stored App and LLM budgets of 0 to `null`, so nothing starts blocking.
- API clients that send `monthly_budget: 0` to mean "no limit" must send `null` instead. On create, an omitted field is also no limit. On `PATCH /api/v1/apps/:id`, an omitted `monthly_budget` (or `budget_start_date`) keeps the App's current value, and only an explicit `null` clears it (fixed 2026-09-24; before that, an omitted key lifted the App's limit).

**Creating Apps:**
- A new App with no budget (`null`) gets whatever default applies: the team's allocation when its team has a pool, else `DEFAULT_APP_BUDGET`, else no limit.
- An explicit 0 is kept as 0.

**UI:** budget fields are an explicit choice. On a new App it is "Default" or a fixed amount; everywhere else it is "No limit" or a fixed amount. Displays show "No limit" and "$0.00 (requests are refused)" as different things.

**Edges (microgateway):**
- The synced App config, and the microgateway's own App table, still read a budget at or below 0 as "no limit". Changing that inside the gateway would break its standalone management API, its CLI and its built-in admin App.
- A zero budget therefore reaches edges as a block (see [Edge gateways](#edge-gateways-microgateway)).
- Standalone microgateways (no Studio) keep their existing convention.

## Attribution: which team an App belongs to

Users can belong to many teams, are always in Default, and SSO rewrites their memberships at every login. So the team is **stamped on the App when it is created** (`apps.team_id`) and is never recomputed from live membership.

The team is resolved from the owner (`models.ResolveBudgetTeam`):

1. the owner's **budget team** (`users.budget_team_id`), while they are still a member of it (a stale choice left behind by an SSO rewrite is skipped);
2. otherwise the owner's first team other than Default, by lowest team ID;
3. otherwise the **Default** team.

Administrators can pick another team when creating or editing an App (`team_id` on the App API). A user's budget team is set on the user form, or with `PUT /api/v1/users/:id/budget-team`, and must be one of their teams. Deleting a team clears it as anyone's budget team; its Apps and past spend keep the attribution for reporting.

**Spend records** (`llm_chat_records.team_id`) are stamped by the analytics writer before they are stored. That writer is the path for embedded-gateway traffic, edge traffic arriving in the analytics pulse, and chat.

- Proxy and edge traffic take their App's team.
- Chat, which has no App, takes the chatting user's resolved team.

Because the team is stamped at write time, moving an App to another team does not rewrite its history.

The first boot after the upgrade backfills `apps.team_id` and `llm_chat_records.team_id` once (`models.BackfillTeamAttribution`).

Projects (Enterprise) add a second, independent dimension: a project request's record also carries `project_id` and `budget_code`, and its team is stamped as above. A record counts in exactly one team and at most one project. See [Projects.md](Projects.md#12-projects-and-teams-tas-80).

## Settings

| Setting | Where | Meaning |
|---|---|---|
| Global switch | `team_budget_settings.enabled`; Teams page; `GET/PUT /api/v1/team-budgets/settings` | Off by default. While off, nothing is allocated or enforced; attribution and reporting still work. Switching it on gives the Default team a budget of 0 unless it already has one. |
| Monthly budget | `team_budgets.monthly_budget` | `null`: the team is **unmanaged** (no pool, no ceiling). `0`: an empty pool and a zero ceiling. `> 0`: the pool and the ceiling. |
| Default App allocation | `team_budgets.default_app_allocation` | What a new App draws from the pool when it is created with no budget. It is capped at what is left unallocated, so it can be 0. |
| Enforcement | `team_budgets.enforcement` | `alert_only` (default): notify only. `hard_block`: refuse every App of the team once its spend reaches the budget. For a budget of 0 that is immediately. |
| Budget period | `team_budgets.budget_period` | `monthly`, `weekly` or `daily`; `''` (unset) is monthly (TAS-46). The period rules are those of App and LLM budgets (`budget.Period`; see Budget Period in `Budgeting.md`): monthly in the server's time zone as before, weekly and daily in UTC. |
| Budget start date | `team_budgets.budget_start_date` | The period's anchor: monthly periods run from this day of the month (the 1st when empty; anchor days past the end of a short month fall on its last day), weekly ones from this day's UTC date (Mondays when empty). A reset starts the period at the reset itself. |

With the switch on, the Default team's budget of 0 means:
- Apps created for users in no other team get 0 and are refused until an administrator allocates to them.
- An alert-only Default team also raises its 100% alert as soon as Apps it holds that have no limit spend anything.

## Allocation

**Period inheritance (D4, TAS-46).** When an App is created in a managed team (`AllocateForNewApp`) and has no `budget_period` of its own, it copies the team's, next to the existing copy of the team's `budget_start_date`. The copy is stored on the App row, so it reaches edges through the normal App sync. An App's own period wins. A later change to the team's period does not change Apps already in the team.

Allocation applies only while the switch is on and the App's team is managed.

- **New App, no budget requested:** the App gets `min(default allocation, unallocated pool)`. The team default takes precedence over `DEFAULT_APP_BUDGET`.
- **New App with a budget** (admin form, portal, SDK): the budget must fit the unallocated pool, or creation fails with 400.
- **Editing a budget, or moving an App to another team:** the new amount must fit the destination pool. Keeping or lowering an allocation always works, and so does setting "No limit". An App with no limit holds no share of the pool, but its spend still counts towards the team ceiling.
- **Allocated** is the sum of the budgets of the team's live Apps with a budget above 0. Budgets set before the switch count too.

### Decommissioning

- **Deleting an App** (soft delete) drops it out of the allocated sum, so its allocation returns to the pool at once. The spend it made this period stays in the team's spend, so deleting and recreating Apps cannot beat the ceiling.
- **Deleting a user** orphans their Apps. An orphaned App in a managed team gets a budget of 0, which releases its allocation; its credential is already deactivated.
- **Removing a project member, or archiving a project,** keeps the budget on the member Apps but leaves them out of the allocated sum, the allocation checks and the live rows of the report (`releasedApp` in the Enterprise `features/team_budget`, the one condition for it). Their keys are off, and their spend stays in the team's spend. Rejoining and unarchiving call `team_budget.CheckReturning` in the transaction that makes the Apps count again: 400 when they do not fit.

## Enforcement

### Embedded gateway (inside Studio)

`budget.Service.CheckBudget` (Enterprise) consults the team through the `budget.TeamChecker` hook (`Service.InitBudgets` wires it), so every call site of the embedded gateway enforces team budgets. A request is refused with 403 when:

- the App's or the LLM's own budget is 0, or has been reached; or
- the App's team is `hard_block` and its spend this period (all of its Apps including deleted ones, plus its members' chat) has reached the team budget.

The API and the embedded gateway share one budget service, so resets clear the spend figures the embedded gateway checks against (see Spend tracking in `Budgeting.md`), and the spend the embedded gateway records counts in the same figures. They used to be separate instances.

### Edge gateways (microgateway)

Edge traffic never passes Studio's budget check. Edges enforce App budgets locally from the synced App config and their own `budget_usage`.

The edge keeps each App's usage for the current period in an in-memory ledger (`BudgetLedger`, `microgateway/internal/services/budget_ledger.go`):
- **Recording:** each request adds to the ledger. The analytics writer applies the amounts to `budget_usage` as increments, in the same batched transaction as the analytics rows (at most `ANALYTICS_WRITER_FLUSH_INTERVAL`, 100 ms, later).
- **The check:** it reads stored usage plus the amounts not yet written, so a request's cost counts as soon as it is recorded.
- **Re-reading the store:** the ledger re-reads the stored total every 5 s. That picks up other gateways sharing the database, and the budget sync. Within a period spend only grows: a lower stored figure is not taken.
- **The budget sync:** it raises `budget_usage` to the control plane's figure with one `MAX`/`GREATEST` update, and raises the ledger to match.
- **Config pushes:** the snapshot's `current_period_usage` goes through the same raise (`raiseStoredUsage`). Until 2026-09-27 it was assigned, so a push landing before the analytics pulse lowered the edge's spend to the hub's stale figure and reopened spent budgets.
- **Unwritable usage:** when a batch fails, each App's usage is written in its own transaction, so one App the database refuses does not hold back the others. Usage of an App that no longer exists is dropped; usage the database keeps refusing for an existing App is retried for 10 minutes (`ledgerGiveUpAfter`), then no longer written but still counted until the period ends. Before, one failed entry failed every later flush, and no App's spend was persisted until restart.
- **LLM, user and agent type budgets** don't use the ledger: their spend is stored in `budget_spends` (see *Stored spend on edges* in [Budgeting.md](Budgeting.md)).

On top of that, the budget sync (`budget.sync`, every 30 s, `BUDGET_SYNC_INTERVAL`) now carries `blocks`: the complete map of App ID to reason for Apps that must be refused (`EdgeBlocks` on the Enterprise budget service). An App is listed when:

- its budget is 0, or
- its team is `hard_block` and has reached its budget.

**How edges handle the list:**
- It is sent even when empty, so edges release Apps that are allowed again, for example after a team reset or a budget raise.
- Edges replace their set on each sync, store it in their `budget_blocks` table (so a restarted edge keeps refusing), and refuse listed Apps in the Enterprise `CheckBudget` before any local check.
- Community Edition controls and older controls don't send `blocks`, so an edge keeps whatever set it has.

**Version compatibility:**
- The field is ignored by edges that predate it. A zero-budget App on an old edge is not refused until that edge is upgraded; everything else behaves as before.
- There is no protobuf change and no config checksum churn.

**Sequence numbers:** edges persist the highest `sequence_number` they have applied (`sync_states`) and drop anything lower. The hub draws the sequence from the database with its clock as the floor: `models.NextClusterCounter` sets the `budget.sync` row of `cluster_counters` to `max(stored + 1, now in ns)` and returns it, in one statement (`GREATEST` on Postgres, two-argument `MAX` on SQLite). The stored value makes the sequence rise from one leader to the next whatever their clocks say (a new leader whose clock is behind continues at `stored + 1`). The floor keeps values in the range of the clock, as every version sent them, so versions mix: an edge holding a sequence from an older hub accepts these, an older Studio that takes over (the not-yet-upgraded replica in a rolling upgrade, a rollback) is accepted in turn when its clock agrees, and a counter set back by a failover that lost its last commits (asynchronous replication) is above the lost values at once when the new leader's clock has passed them; if that clock is behind the old leader's by more than the time since the last lost draw, edges ignore syncs until it passes the highest lost value, at most the difference between the two clocks. When the counter cannot be drawn (database unavailable) no sync is sent that cycle. An edge that receives a sequence below its stored one ignores the sync, as before, and logs a WARN once per stream (`StreamStarted` re-arms it); a repeat of the last sequence is a duplicate and stays at debug. What remains: a leader older than 2.3 whose clock is behind the previous leader's is ignored until its clock catches up, as before, and so is the first 2.3 leader after an upgrade if the last older leader's clock ran ahead of it (once, for as long as the difference). History: until 2026-09-24 the sequence was an in-memory counter from 1, so after a Studio restart edges ignored every budget sync, blocks included, until the counter caught up; until 2.3 it was the leader's clock alone (`max(previous in memory + 1, now in ns)`), so edges ignored a new leader whose clock was behind the previous one's.

**Lag:** a new block reaches edges within one pulse interval plus one sync interval. Edge spend has to reach Studio in the analytics pulse, and then the next budget sync carries the block. With the defaults that's up to about 40 s.

**Pulse delivery across restarts:** team spend, alerts and blocks only see edge traffic that the pulse delivers. Two gaps closed on 2026-09-27:

- **Studio restarts.** The pulse used to keep the gRPC client of the edge's first connection. After any Studio restart the edge reconnected on a new connection, but every pulse still went to the closed one and failed ("the client connection is closing"). From then on no edge spend reached Studio until the edge itself was restarted. The pulse now asks the edge client for the current connection on every send (`PulseClientSource`), so it follows reconnects.
- **Edge shutdown.** A graceful edge shutdown used to drop what the pulse still buffered, up to one pulse interval. The edge now drains its requests, waits for their analysis, stops the plugins (the pulse sends its buffer then) and only after that closes its connection to Studio (`runShutdown` in `microgateway/cmd/microgateway/main.go`).

Edge App-budget enforcement itself is unchanged. In live testing an App overshot its own budget by a few requests before the edge refused it; that comes from the edge's existing usage accounting, not from this feature.

### Alerts for edge spend

Studio's alerts used to run only after embedded-gateway requests, so microgateway traffic never raised App, LLM or team budget alerts. Now, on every budget sync, Studio passes the Apps whose edge spend moved since the previous sync to `AnalyzeApps`. That re-reads their spend and raises any alerts due for the App, its LLMs and its team.

### Other notes

- **Caching (Studio):** the switch and team rows are cached for 30 s per node, and team spend for 30 s. Allocation is serialised per node only.
- **Chat** is still not budget-checked (unchanged); chat spend counts towards the team's spend and reports.
- **Currency:** team budgets assume one currency, as App budgets do.

## Knowing when a team overshoots

`GET /api/v1/groups/:id/budget` returns three signals, and the team page shows them:

- **`over_budget`:** spend this period ≥ the budget (any spend against a budget of 0). At 80% and again at 100%, once per period per budget amount:
  - an email and in-app notification goes to administrators (`templates/team_budget_alert.tmpl`);
  - a `budget.team.threshold` event is published on the local bus and is available to webhooks;
  - a SYSTEM audit record is written.
  - With a budget of 0 there is only the 100% alert.
- **`blocking`:** the team hard-blocks and its Apps are being refused right now.
- **`over_allocated`:** App allocations add up to more than the budget, for example after it was lowered. This is a warning, not a block. `budget.team.over_allocated` fires when a budget change causes it.

## API

| Method and path | Permission | Purpose |
|---|---|---|
| `GET /api/v1/team-budgets/settings` | groups read | Global switch |
| `PUT /api/v1/team-budgets/settings` | groups write | `{"enabled": bool}` |
| `GET /api/v1/groups/:id/budget` | groups read | Report: budget, period, spent, chat spent, allocated/unallocated, flags, per-App rows (including deleted Apps that spent this period) |
| `PUT /api/v1/groups/:id/budget` | groups write | `{monthly_budget, default_app_allocation, enforcement, budget_start_date, budget_period}`. The body sets the whole budget: an omitted `budget_period` is `''` (monthly). An unknown period is 400. |
| `DELETE /api/v1/groups/:id/budget` | groups delete | Make the team unmanaged |
| `POST /api/v1/groups/:id/budget/reset` | groups write | Start a new period now |
| `GET /api/v1/analytics/team-costs?start_date&end_date` | analytics read | Cost, tokens and requests per team (every live team, plus deleted teams that spent), plus unattributed spend |
| `PUT /api/v1/users/:id/budget-team` | users write | `{"team_id": id or null}` |

- App create/update accept `team_id`, and App responses carry it.
- The portal App detail response carries `budget_source: "team"` when the App's team hands out budgets from a pool, so the portal can say where the budget came from.
- User responses carry `budget_team_id`.

## UI

- **Teams page:** the global switch.
- **Team detail:** a Budget panel with the stats, spent and allocated bars, blocking/over-budget/over-allocated alerts and the per-App table (allocation, spend, and "No limit", "Budget $0: refused" or "Decommissioned"), plus an editor, reset and remove.
- **App form:** the budget mode field, a team picker with the pool summary, and the server's reason when an allocation is refused.
- **App detail:** the team, and a note when the team has a pool.
- **User form:** a budget team picker (shown when the user is in more than one team).
- **LLM form:** the budget mode field.
- **Dashboard:** a Team Costs table for the selected date range. A deleted team that spent in the range is listed with `deleted: true`, shown as "(deleted)" and not linked, since a new team may carry its name.

## Code map

- **Models:** `models/team_budget.go` (`TeamBudget`, `TeamBudgetSettings`, `ResolveBudgetTeam`, `BackfillTeamAttribution`, `ClearLegacyZeroBudgets`), plus fields in `models/app.go`, `models/user.go` and `models/analytics.go`.
- **Contract and CE stub:** `services/team_budget/`. Wiring: `Service.InitBudgets` (`services/service.go`). App lifecycle: `services/app_team_budget.go`, `services/app.go`, `services/user_service.go`, `services/group_service.go`.
- **Enterprise:** `enterprise/features/team_budget/`, and `enterprise/features/budget/service.go` (zero-budget enforcement, `EdgeBlocks`, `AnalyzeApps`, team hook).
- **Spend stamping:** `analytics/team_stamp.go`.
- **Edge sync:** `grpc/budget_sync_service.go` (`EdgeBudgetSource`, blocks, moved-spend analysis), `microgateway/internal/services/budget_blocks.go`, `budget_sync_handler.go`, `budget_service.go`, and `microgateway/internal/database/models.go` (`BudgetBlock`).
- **API:** `api/team_budget_handlers.go`.

## Follow-ups

- SSO profiles cannot yet set a user's budget team from a claim.
- Teams have no team-admin role; only platform roles with groups:write manage team budgets.
- Chat is not enforced against budgets (App, LLM or team).
- LLM budgets are not enforced on edges (unchanged; they are enforced in the embedded gateway).
- Edge App-budget enforcement can overshoot by a few requests under steady traffic (pre-existing; seen in live testing).
