## Budget Control System

> Team-level budgets (a ceiling and allocation pool per team) build on this system; see [TeamBudgets.md](TeamBudgets.md).
>
> **Budget values changed with team budgets:** `null` is "no limit" and 0 is a budget of zero (requests refused). Earlier, any budget at or below 0 meant "no limit"; `models.ClearLegacyZeroBudgets` migrates stored zeros once. Edges learn about zero budgets from the budget sync's `blocks`, and alerts now also fire for edge spend. See TeamBudgets.md.

**1. Overview & Purpose**

The core goal of the Budget Control System is to enable organizations to set and enforce spending limits per budget period (monthly, weekly or daily) on AI usage, specifically for:

*   **Applications (Apps):** Individual applications utilizing LLMs via the Midsommar proxy, linked to specific owners (`app.UserID`).
*   **Large Language Models (LLMs):** Specific models (e.g., GPT-4) across all consuming applications.

**Key Objectives:**

*   **Cost Control:** Prevent budget overruns by enforcing defined caps per period (`apps.monthly_budget`, `llms.monthly_budget`, whatever `budget_period` is). Usage is blocked (HTTP 403) when the limit is reached.
*   **Governance & Audit:** Track all LLM usage costs in the `llm_chat_records` table for transparency and compliance. This data serves as input for broader **Analytics**.
*   **Proactive Alerts:** Notify relevant stakeholders (App owners, Admins identified via **User Management**) when usage reaches predefined thresholds (by default 80% - Warning, 100% - Critical; Enterprise: per budget, see [Behaviour of a budget](#behaviour-of-a-budget-enterprise-tas-113-tas-115)) using the **Notification Service**.
*   **Reporting:** Provide API endpoints and UI components to monitor current usage against budgets, leveraging data aggregated potentially by the **Analytics** module.

**User Roles & Interactions:**

*   **Administrator (via User Management):** Sets/manages budgets (via **App/LLM Management** APIs/UI), monitors usage (via **Analytics** APIs/UI), receives LLM/Admin notifications (via **Notification Service**), defines **Pricing** for models.
*   **AI Developer/App Owner (via User Management):** Integrates apps, monitors app-specific budget usage (via **Analytics** APIs/UI), receives App notifications (via **Notification Service**).
*   **End User (Chat):** Interacts indirectly; may encounter a "Budget Exceeded" block enforced by the **Proxy** based on `BudgetService` checks.

**2. Architecture & Data Flow**

**Core Components & Interactions:**

*   **Proxy (`proxy/proxy.go`):** The gatekeeper for LLM requests.
    *   *Dependency:* Calls `BudgetService.CheckBudget` before forwarding requests.
    *   *Dependency:* Uses **Pricing** data (`model_prices`) to calculate request cost after receiving the LLM response.
    *   Logs usage (`LLMChatRecord`) to the Database, providing raw data for budget checks and **Analytics**.
*   **BudgetService (`services/budget_service.go`):** Central hub for budget logic.
    *   `CheckBudget`: Verifies App/LLM budget status (uses cache/DB).
    *   `GetMonthlySpending`/`GetLLMMonthlySpending`: Calculates spending from `llm_chat_records`.
    *   `AnalyzeBudgetUsage`: Checks notification thresholds.
    *   `NotifyBudgetUsage`: Dispatches notifications.
    *   *Dependency:* Calls the **Notification Service** (`notificationSvc`) to send alerts.
    *   Manages an in-memory `usageCache`.
*   **Database (`models/`):** Stores configuration and operational data.
    *   `apps`, `llms`: Store budget settings, linked via **App/LLM Management**.
    *   `users`: Stores user information, including Admins status, used by **User Management** and for notifications.
    *   `llm_chat_records`: Stores usage details (cost, timestamp, app/llm IDs). Primary data source for budget calculations and **Analytics**.
    *   `model_prices`: Stores cost data, managed via **Pricing** features, used by the **Proxy**.
    *   `notifications`: Stores sent alert records for deduplication by the **Notification Service**.
*   **NotificationService (`services/notification_service.go`):**
    *   *Dependency:* Called by `BudgetService`.
    *   Handles formatting (using templates like `budget_alert.tmpl`) and delivery of alerts.
    *   Uses **User Management** data to identify recipients (owner email, admin list).
    *   Ensures notifications are sent only once per threshold/period by checking/writing to the `notifications` table.
*   **Analytics (`analytics` package, `api/analytics_handlers.go`):**
    *   Consumes data from `llm_chat_records`.
    *   Provides aggregated views of budget usage via API endpoints (e.g., `/analytics/budget-usage` calls `analytics.GetBudgetUsage`).
*   **App/LLM Management (`api/app_handlers.go`, `api/llm_handlers.go`):**
    *   Provides APIs/UI for creating/updating Apps and LLMs, including their budget settings.
*   **User Management (`auth` package, `api/user_handlers.go`):**
    *   Manages users and their roles (Admin status). Provides user details needed for notifications.
*   **Pricing (`api/prices_handlers.go`, `models/model_price.go`):**
    *   Manages `model_prices` used by the **Proxy** for cost calculation. Includes fallback for missing prices.

**Data Flow (Simplified & Revised):**

```mermaid
flowchart LR
    A["LLM Request (App -> Proxy)"] --> B{Proxy};
    B -- "1: CheckBudget(app, llm)" --> C[BudgetService];
    C -- "2: Get Spending (Cache/DB)" --> D[(Database - llm_chat_records)];
    subgraph Budget Check
        C -- "3a: Usage < 100%?" --> E{Forward Request};
        C -- "3b: Usage >= 100%?" --> F[Return HTTP 403];
    end
    E -- "Dependency: Pricing" --> P([Database - model_prices]);
    E --> G["LLM Vendor API"];
    G -- "4: LLM Response (with token usage)" --> B;
    B -- "5: Calculate Cost (using Pricing)" --> P;
    B -- "6: Log Cost" --> D;
    C -- "7: AnalyzeBudgetUsage (periodically/post-request)" --> D;
    C -- "8: Threshold Crossed? (80%/100%)" --> H[NotificationService];
    H -- "Dependency: User Mgmt" --> U([Database - users]);
    H -- "9: Send Alert (Owner/Admin)" --> I["Email / UI"];
    H -- "10: Log Notification" --> N([Database - notifications]);

    style F fill:#f9f,stroke:#333,stroke-width:2px
```

**Flow Explanation:**

1.  Request hits the Proxy.
2.  Proxy calls `BudgetService.CheckBudget`.
3.  `CheckBudget` gets the current period's spend (in-memory tracker; see Spend tracking).
4.  If budget is okay, Proxy prepares to forward. If exceeded, Proxy returns 403.
5.  Proxy fetches **Pricing** data (`model_prices`).
6.  Proxy forwards request to LLM Vendor.
7.  Vendor responds with token usage.
8.  Proxy calculates cost using token usage and **Pricing** data.
9.  Proxy logs the `LLMChatRecord` (including cost) to the Database.
10. `BudgetService.AnalyzeBudgetUsage` runs, recalculating usage.
11. If thresholds (80%/100%) are newly crossed, `BudgetService` calls the **Notification Service**.
12. **Notification Service** fetches recipient details (Owner/Admins) from **User Management** data.
13. **Notification Service** sends the alert (Email/UI) using templates.
14. **Notification Service** logs the sent notification to the `notifications` table for deduplication.

**3. Implementation Details**

*   **Budget Period:** Defined by `budget_period` and `budget_start_date` on App, LLM and team budget (TAS-46; managed via **App/LLM Management** and the team budget API). `budget_period` is `monthly`, `weekly`, `daily` or `''` (unset); unset and any unknown value are monthly. One core helper, `services/budget` (`PeriodKind`, `Period(kind, ref, now)`, `PeriodStart`, `SyncPeriod`), computes the period for the Enterprise budget service, the hub budget sync, analytics and the edges, so they agree.
    *   **Monthly** (unchanged): periods run from the day of month of `budget_start_date` (the 1st when null), at midnight in the server's location (`now.Location()`); an anchor day past the end of a short month falls on its last day (anchor 31: Jan 31, Feb 28, Mar 31, Apr 30).
    *   **Weekly:** seven-day steps from 00:00 UTC on `budget_start_date`'s UTC date, or from Monday 1970-01-05 (ISO weeks) when null. The anchor may be in the future (the period then steps back from it).
    *   **Daily:** 00:00 UTC to 00:00 UTC; `budget_start_date` matters only through the reset rule.
    *   Weekly and daily instants are UTC whatever the server's location, so hub, edges and the UI agree (D2; a display or anchor time zone can be added later without changing what is stored).
    *   `SyncPeriod` (the hub sync and the edges) ends a period at its last second (inclusive) and, when `budget_start_date` falls inside the period (a reset part way through it), starts it at that instant truncated to the second, for every kind. The Enterprise budget service keys spend by `PeriodStart` (the period's start, the reset day's midnight), so after a reset it counts from the start of the reset day while hubs and edges count from the reset itself. `POST /apps/:id/reset-budget` sets `budget_start_date` to now, so a weekly App's weeks start on the reset day from then on.
    *   The hub's sync queries count rows up to the next period's start (`time_stamp < end + 1s`), so the period's last second is not dropped. If `monthly_budget` is NULL, budget checks are skipped.
*   **Cost Calculation:** Performed by the **Proxy**. Relies on `model_prices` (managed by **Pricing** feature). Cost stored as integer (actual_cost * 10000) in `llm_chat_records`. `BudgetService` reads this value and divides by 10000.0 for checks. Fallback creates 0-cost `model_price` if missing.
*   **Spend tracking (Enterprise, embedded gateway):** `BudgetService` keeps each budgeted App's and LLM's spend for its current period in memory, keyed by {EntityType, EntityID, PeriodStartDate} (`enterprise/features/budget/spend.go`, `periodSpend`). `CheckBudget`, `AnalyzeBudgetUsage` and current-period `GetMonthlySpending`/`GetLLMMonthlySpending` read it; other windows are summed from the database.
    *   **First use:** the period is summed from `llm_chat_records`. If that read fails, `CheckBudget` returns an error wrapping `services.ErrBudgetCheckUnavailable` (the proxy answers 503); it no longer assumes nothing was spent.
    *   **Spend recorded by this node** counts at once: after recording a chat record the proxy calls `RecordSpend` (`budget.SpendRecorder`) with the request's cost, so the next check sees it without waiting for the buffered analytics write. The proxy and the API must share one budget service (`Service.InitBudgets`, `main.go`).
    *   **Spend stored elsewhere** (other Studio nodes, edge analytics pulses, the budget sync's per-App figure via `AnalyzeAppSpend`) is picked up by re-reading, at most every 2 s per App/LLM, only the rows added since the last read (by id, with a one-minute settle window for rows whose transactions commit out of id order, as in `models.TokenTotals`).
    *   **Never double-counted, never lowered:** the figure is the larger of the database total and the previous figure plus the spend recorded since. Until this node's own rows reach the database, spend other nodes stored meanwhile can be under-counted by at most the smaller of the two.
    *   **Bound:** on one node, a request is refused once the spend recorded before its check reaches the budget; requests whose analysis has not finished yet (in flight at the same time) can overshoot. Across several Studio nodes, add up to the refresh interval plus the other nodes' analytics flush delay. A failed re-read keeps enforcing the last figure. Idle trackers are evicted after 5 minutes.
    *   Until 2026-09-27 the check cached a figure for 5 minutes, treated a cold cache as $0 spent and never added new spend to a cached figure, so an App on a $1 budget could spend several dollars before being refused.
*   **LLM budgets on edges (Enterprise, ap6):** Microgateways enforce an LLM's own `monthly_budget`, not only App budgets. The budget sync (`grpc/budget_sync_service.go`, leader only, with an `EdgeBudgetSource`) tracks each budgeted LLM's spend in its own period from `llm_chat_records` by `llm_id` (a second `budgetUsageTracker`, so Studio, embedded and edge traffic together) and sends `llm_budgets` ({llm_id: usage, period_start, period_end, limit}, for every budgeted LLM, unspent ones included, so a new period or a budget reset reaches edges and starts their local spend again) and `llm_blocks` (a budget of 0, or spend at or over the budget; the complete set, with `blocks_included`). The edge (`microgateway/internal/services`) persists the LLM blocks in `llm_budget_blocks` (a restarted edge keeps refusing) and counts each LLM's spend in memory (`LLMBudgetSpend`), stored in `budget_spends` (see *Stored spend on edges* below): a sync raises it to the control plane's figure, and what the edge records is added. `CheckBudgetStatus` refuses a blocked LLM, then one whose spend plus the estimate reaches its budget (`>=`, as Studio) (`budget exceeded: LLM monthly budget exceeded: current=…, estimated=…, limit=…`; a weekly or daily LLM's refusal and its `llm_blocks` reason name that period instead, e.g. `LLM weekly budget exceeded`), after the App's checks, through the same 403 path and bridge envelopes as an App refusal. Before an LLM's first sync, the period its config gives stands in for it (`LLMConfig.budget_period` and `budget_start_date`, through `SyncPeriod`; the calendar month for a monthly LLM with no start date). Enterprise only, as Studio's own LLM check is: the CE control plane sends no LLM budgets and CE edges enforce none. The fields are additive and marked by `llm_included`: an edge leaves its LLM blocks and spend alone on a sync without it (a control plane before 2.3), so `blocks_included` replaces only the App set. An edge whose control plane is downgraded to one before 2.3 therefore keeps its last LLM blocks, persisted, and keeps refusing those LLMs (failing closed) until a 2.3 control plane sends the set again; an edge before 2.3 ignores them. A budget of 0 is refused only through `llm_blocks`; the edge's LLM config reads 0 as no limit. Once a sync with LLM budgets has arrived, the edge takes each LLM's budget from it (`limit`) rather than from its LLM config, which changes only with a config push: raising, lowering or removing an LLM's budget in Studio takes effect at the next sync (an LLM the sync leaves out has no budget). Before the first such sync (a fresh or restarted edge) the LLM config applies. App budgets still come from the App config. After a restart the edge counts on from the stored spend. A failure to compute LLM budgets leaves `llm_included` unset for that cycle (edges keep their LLM state) without holding back the App blocks, and vice versa. Budget amounts print two decimals from $1 up and six significant digits in plain decimals below (`limit=0.0005`, `0.00005`, `0.99999`, not `0.00`).
*   **Stored spend on edges:** the spend of LLM budgets and of the budgets per user and agent type is kept in memory and stored in the edge table `budget_spends` (`microgateway/internal/services/budget_spend_store.go`), one row per scope, key and period, with the analytics writer's batches and only when it changed; no request waits for a write. **Start:** `budgetSyncHandler.restoreBudgets` reads the App blocks, the LLM blocks and the identity limits first, then the spend, so limits and blocks hold when the spend can't be read. What fails is tried again every 5 s in the background until it works, a sync brings it or the gateway stops; nothing is stored before it was read. An LLM's row counts only in the period its config gives now, in any time zone. **Shared database:** a write only raises the figure of its period, except after a price recalculation, when the control plane's figure stands against what was stored before. Rows go two days after their period ended. **Refused rows:** each is written on its own and is never dropped; after 10 minutes it is tried once a minute. A flush stops at an error of the database itself (full, locked, gone) or after 10 refused rows in a row. Without the table (`DB_AUTO_MIGRATE=false`) storing is tried once a minute. **Lost:** the spend since the last batch when the process is killed.
*   **Dashboards use the enforcement period:** `GET /analytics/budget-usage` (`analytics.GetBudgetUsage`) reports each App's and LLM's `spent`/`usage` as its spend in its current budget period (`budget.Period` of its `budget_period` and `budget_start_date`, from the period start with no upper bound), the figure `CheckBudget` blocks on, rather than the UTC calendar month; `totalCost` still covers the requested date range. `GET /analytics/budget-usage-for-app` and the portal's `GET /common/apps/usage-summary` count spend from the same period start (they used to count everything since `budget_start_date`) and return it as `start_date` / `budget_start_date`. `GET /analytics/budget-usage` also returns each entity's `period_start` and `period_end` (the next period's start), and the app endpoint `period_end`; the admin UI (`budgetFormatter.js`) shows that period ("for Feb 28 - Mar 30"); callers without it (the LLM page) work out the same clamped current period in JS (UTC).
*   **Budget currency (implied by spend, fail closed on a mix):** App, LLM and team budgets carry no currency and costs are not converted. A budget's currency is implied by its spend: when all of its spend in the period is in one currency (rows with no currency count as USD; currencies compare case-insensitively, `budget.CurrencySQL`), the budget counts it as it is, so EUR-only setups are enforced in EUR. When the period mixes currencies the spend cannot be added up: `CheckBudget` refuses the App or LLM budget (wrapping `budget.ErrMixedCurrency`: `budget cannot be enforced across currencies: the app monthly budget's period has spend in EUR, USD, which is not converted; price its models in one currency`; a weekly or daily budget names its period, `the app weekly budget's period ...`), and the hub sends the same reason to edges in `blocks` / `llm_blocks`. A hard-blocking team budget whose period mixes currencies refuses each of the team's Apps (`team budget's period ...`), on Studio and through edge blocks, and raises no threshold alerts. The Enterprise spend tracker, the team spend and the hub budget sync keep spend by currency to detect this. `GET /analytics/budget-usage` returns `currency` (the one currency of `spent`) or, on a mix, `mixed_currency_spend` ({currency: amount}) with `spent`/`usage` 0; the admin Analytics budget tables show amounts in that currency and a mixed-currency warning. `GET /analytics/budget-usage-for-app` (`currency`, `mixed_currency_spend`, `current_usage` 0 on a mix) and the portal's `GET /common/apps/usage-summary` (same fields, `current_spend` 0 on a mix) read the same way through `budget.SplitCurrency` over `analytics.GetAppSpending` (spend by currency); the admin App page and the portal dashboard and App page show the currency or the warning. `totalCost` for the date range and the team cost report are cost reports and sum as before.
*   **Price recalculation:** `PATCH /model-prices/{id}/recalculate` rewrites the cost of stored `llm_chat_records`, which every in-memory spend figure was summed from (and those figures only grow). After the recalculation commits, `services.Service.spendRecalculated` (`services/price_recalc_budgets.go`) clears this replica's `Budget` and `TeamBudget` caches, sends `replicas.SignalSpendRecalculated` to the other replicas through the cluster event log (they clear theirs, `pkg/studio/replicas.go`), and delivers it locally. Each replica's hub budget sync (`grpc/budget_sync_service.go`) then starts its App and LLM `budgetUsageTracker`s again at its next cycle (at most the sync interval), and that cycle's `budget.sync` carries `spend_recalculated` with every App named (unspent ones too). Edges take that sync's App figures (`budget_usages.total_cost` and the ledger) and LLM figures as they are, even when lower, and drop the LLM spend they recorded locally at the old prices; normally they only raise. So a raised price is enforced and a lowered one releases a blocked App or LLM without a restart. Spend an edge recorded but had not yet delivered to the hub is dropped by that one sync; an edge offline for that sync, or on a version without the field, keeps only raising until the next period. 80%/100% alerts follow the refreshed figure at the next analysis (a raise can trigger them; a lowering sends nothing, and a threshold already alerted in the period is not alerted again).
*   **Notification Deduplication:** Handled by the **Notification Service**. It checks the `notifications` table using a `baseNotificationID` (incorporating entity, period, budget, threshold) before sending and logs the notification upon successful sending.
*   **Notification Recipients:** App alerts go to Owner (`app.UserID` lookup via **User Management**) + Admins (`models.NotifyAdmins` flag, checked against **User Management** data). LLM alerts go only to Admins.
*   **Concurrency:** Requests checked at the same moment can all pass before any of them is recorded, so a burst of concurrent requests can overshoot by what those requests cost (see Spend tracking for the bound).
*   **API Endpoints:**
    *   `GET /analytics/budget-usage`: Aggregated view, uses `analytics.GetBudgetUsage` (part of **Analytics**).
    *   `GET /analytics/budget-usage-for-app?app_id=X`: Specific app view, uses `BudgetService.GetMonthlySpending`.
    *   `PATCH /v1/apps/:id`, `PATCH /v1/llms/:id`: Set budget config (part of **App/LLM Management**). On an App PATCH, an omitted `monthly_budget` or `budget_start_date` keeps the current value; send `null` to clear it.
    *   `budget_period` (TAS-46) is accepted on App create, PATCH and PUT by external_id and the portal's App create (omitted keeps the stored period), on LLM create, PATCH (an absent key keeps it) and PUT by external_id (a full replace: omitted resets it to `''`), and on `PUT /groups/:id/budget` (the body sets the whole team budget). Values are `monthly`, `weekly`, `daily` or `''`; anything else is 400. Responses return the stored value; `GET /analytics/budget-usage-for-app` and the portal usage summary return it with the period's dates. Stored in `apps.budget_period`, `llms.budget_period` and `team_budgets.budget_period` (`size:16`, not null, default `''`; schema version 52).
*   **Edges (TAS-46):** the hub sends `AppConfig.budget_period`, `StoreAppRequest.budget_period`, and `LLMConfig.budget_period` and `budget_start_date`; the budget sync's `AppBudgets` and `LLMBudgets` carry each owner's period. Unset is sent as `""`, so monthly LLMs' snapshot checksums do not move; an LLM with a start date changes the checksum once after the hub upgrade. The microgateway stores them (`apps.budget_period`, `llms.budget_period`, `llms.budget_start_date`) and computes every period with `SyncPeriod` for the configured kind (`calculateBudgetPeriod`): the Enterprise budget check, usage recording and status, Community Edition's usage recording, and the LLM pre-sync placeholder; an empty or unknown value is monthly. The edge's budget summary keeps `total_spent_this_month` as a calendar-month total; its `apps_over_budget` reads each App's current period. `mgw app|llm create|update --period` sets it. Edges before 2.4 ignore the fields and enforce monthly (D3: no compensation), and so does a Studio replica before 2.4 during a rolling upgrade (D5): upgrade every replica and edge before switching a budget to weekly or daily.

**4. Use Cases & Behavior** (Remains largely the same as previous version, implicitly involving the dependent features)

*   **Setting a Budget:** Admin uses **App/LLM Management** UI/API.
*   **Normal Usage:** **Proxy** intercepts, calls `BudgetService`, calculates cost using **Pricing**, logs record.
*   **Reaching 80%:** `BudgetService` detects, calls **Notification Service**, which uses **User Management** data to alert Owner/Admins.
*   **Reaching 100%:** `BudgetService` detects, calls **Notification Service**. `CheckBudget` starts failing.
*   **Exceeding Budget:** **Proxy** calls `CheckBudget`, gets failure, returns HTTP 403.
*   **New Budget Period:** `BudgetService` calculations reset based on `budget_start_date`.

**5. Potential Considerations & Future Enhancements**

*   **Cache Staleness:** Manual DB changes may have delayed reflection.
*   **Concurrency Overrun:** Minor overspending possible.
*   **Database Scalability:** `llm_chat_records` growth needs monitoring. Consider archiving strategies (potentially part of **Analytics** or platform operations).
*   **Pricing Complexity:** Assumes single currency from `model_prices`. Multi-currency budgets would require changes in **Pricing**, **BudgetService**, and **App/LLM Management**.
*   **Future Ideas:** Daily digests, sub-budgeting (would require changes to models and potentially **Analytics**).

## Behaviour of a budget (Enterprise, TAS-113, TAS-115)

**User docs:** `docs/site/docs/budgeting.md#alerts`, `docs/site/docs/budget-cheaper-model.md`.

`models.BudgetBehaviour` (table `budget_behaviours`, one row per scope and id) changes how a budget behaves; without a row it alerts at 80% and 100% and refuses. Scopes: `app`, `llm`, `team`, `project`, `project_member`, `identity`.

- **Thresholds:** `budget.AlertThresholds`, 1 to 100, at most 10. Every budget service asks it, and so do identity budgets (`services/identity_budget_alerts.go`, event `budget.identity.threshold`). Identity alerts are raised with the budget sync from the spend of current periods, so spend that arrives after the period raises none. Whether one was sent is read from the notifications, so with no recipient a restart or leader change can raise the event again.
- **Mode:** `enforce` or `log_only`, not for teams and projects, which have an enforcement setting.
- **On exhaustion:** `block`, or `downgrade` with a model and a hard limit. Session caps have it; for budgets it needs an Enterprise budget service that implements `budget.DowngradeSource`, else the API answers 409. The proxy changes the model on the native route, before the post-auth plugins (`proxy/budget_downgrade.go`), and asks the budgets again afterwards. Prices are compared by output token, then input token; a model without both prices is never cheaper and can't be the cheaper model. A 400, 413 or 422 of the vendor that says the request is invalid becomes the budget's refusal (`proxy/budget_downgrade_refused.go`), because the vendor's error says nothing about a budget or another model.
- **Events:** compliance events `budget.downgrade` and `budget.downgrade_refused`, at most the vendor's status, error type and code, never its message. For a session cap, `session_cap` names it and `budget_scope` is empty.
- **Edges** get the settings in the budget sync. One that predates them refuses instead of switching, if it enforces that budget. A Community build enforces no budgets, so it serves requests also past the hard limit. The API and the forms name both.
- **API:** `GET` and `PATCH .../budget-settings` (`api/budget_behaviour_handlers.go`). `applied: false` means the settings are only stored.

## Session caps (Enterprise, TAS-115)

**User docs:** `docs/site/docs/coding-agent-session-caps.md`.

`models.SessionCap`: what one coding session may spend, per project and per agent type, for every session and for autonomous ones. Hub-managed Enterprise Microgateways enforce them (`microgateway/internal/services/session_spends.go`), after all budgets. Studio's embedded gateway does not.

- **Runaway protection, not a limit.** The client names the session, its parent, its agent type and its autonomy class. They never grant or raise a limit; they may stop a session earlier.
- **Key:** App, verified user, session ID. Without a session or a verified user nothing is capped (`aistudio_session_cap_skipped_total`).
- **Counting** runs for every session while there is any cap, so the first cap counts from zero. A count is kept for 24 hours after the last request, up to an hour longer. It is stored in `session_spends`; the autonomy class is not.
- **Parents:** a request has to be within the caps of its session and of those above it, at most 16 levels, each with its own agent type and class. A session keeps the first parent and agent type that it spent with.
- **Several caps:** each acts when it is reached. One that refuses holds over one that switches the model.
- **API:** `GET` and `PUT /projects/{id}/session-caps` and `/agent-types/{id}/session-caps` (`api/session_cap_handlers.go`).

This revised document incorporates the dependencies and interactions with other Midsommar features, providing a more holistic understanding of the Budget Control system within the larger application context.
