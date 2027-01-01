# Spend Anomaly Detection

Budgets alert at percentages of a fixed limit, by default 80% and 100%. A looping agent, a switch to a pricier model or a leaked key can run at several times normal spend for days and still stay under budget, and Apps with no budget are never checked at all. Spend anomaly detection compares each scope's spend with its own recent history and raises an anomaly when spend runs well above it.

Detection runs in AI Studio from the usage every gateway already reports. Nothing changes on the request path or on edge gateways. It is on by default; see [Switching it off and on](#switching-it-off-and-on).

## What it checks

Each of these is a **scope**, checked on its own:

| Scope | Edition |
|---|---|
| Each App | Community and Enterprise |
| Each LLM | Community and Enterprise |
| The organization (all spend in the installation) | Community and Enterprise |
| Each Team | Enterprise, with a valid license |

Without Enterprise Teams and a valid license, Teams are not checked, and open Team anomalies are resolved. Chat usage with no App (Studio Chat) counts towards its LLM, Team and the organization.

Each currency is checked separately: spend in different currencies is never added together.

## How detection works

AI Studio adds up every scope's spend by hour. Once an hour has ended (and 5 more minutes have passed, for late usage records), it compares that hour with the scope's usual spend for that hour. Once a day has ended, it does the same for the day. All hours and days are UTC.

### The usual level

The usual level, or **baseline**, comes from the scope's own history:

*   For an hour: the same hour of the same weekday in each of the previous 4 weeks (Tuesday 14:00 is compared with the previous four Tuesdays at 14:00).
*   For a day: the same weekday in each of the previous 4 weeks.

The **expected** spend is the median of those samples. Using the median means one unusual week in the history does not move it much.

A newer scope uses a shorter history:

| History | What happens |
|---|---|
| Under 24 hours | Only the [new spender](#new-spender) check runs. |
| 24 hours to 3 weeks | The same hour on each of the last 7 days (or each of the last 7 days, for a daily check). Anomalies are marked **low confidence**. |
| 3 weeks or more | The previous 4 weeks, as above. Normal confidence. |

Under 14 days of history always uses the 7-day comparison. The 4-week comparison needs at least 3 usable weeks, which in practice means 3 weeks of history.

### When spend is flagged

Spend is flagged when it reaches the **upper band**:

```
upper band = expected + the largest of:
               the expected spend itself,
               z × 1.4826 × the spread of the samples,
               the floor
```

So an hour or day is only flagged when all three hold:

*   Spend is at least double the expected spend (100% above it).
*   Spend is unusual for this scope. The spread is the median absolute deviation of the samples, with a minimum of 10% of the expected spend, so a scope whose spend usually swings a lot needs a bigger jump than a steady one.
*   Spend is above expected by at least the [floor](#floors), so small scopes do not alert over cents.

Only increases are flagged; a drop in spend never is.

A scope that usually spends nothing (every sample is 0) is flagged only when it spends at least twice the floor. Its anomaly is reported as new activity instead of a percentage.

Example: an App's last four Tuesdays at 14:00 cost $8, $10, $10 and $12. The expected spend is $10, and the spread is $1 (which is also the 10% minimum). At medium sensitivity the score term is 3.5 × 1.4826 × $1 ≈ $5.19, the expected spend is $10, and say the floor is $1. The largest is $10, so the upper band is $20: this Tuesday at 14:00 is flagged at $20 or more.

### Sensitivity

The sensitivity sets z in the formula above. It changes how unusual spend must be; the 100% rule and the floor stay the same.

| Sensitivity | z |
|---|---|
| Low | 5.0 |
| Medium (default) | 3.5 |
| High | 2.5 |

### Severity and confidence

The **excess** is spend minus expected spend; the **deviation** is the excess as a percentage of expected spend.

| Severity | When |
|---|---|
| Critical | Excess is at least 10 times the floor, or deviation is at least 1000% |
| High | Excess is at least 4 times the floor, or deviation is at least 400% |
| Medium | Otherwise |

**Confidence** is low when the anomaly was judged on the 7-day comparison, and for every new spender. Otherwise it is normal.

### Windows that are left out

So that one spike does not become the new normal, some windows are left out of the baselines that follow:

*   a window flagged as an hourly or daily anomaly;
*   a window an administrator marked as expected (that window is not checked either);
*   a window when the scope was muted.

They are left out only while they are at most 8 days older than the window being checked. A flagged hour is therefore missing from the next week's comparison and from the 7-day comparisons, then counts again, so lasting growth becomes the new normal after a week.

## Floors

The floor is the smallest excess that can raise an anomaly. Each currency has an hourly floor and a daily floor, recomputed from the organization's own spend:

| Floor | Value |
|---|---|
| Hourly | The larger of 1 and 5% of the organization's median hourly spend over the last 7 days |
| Daily | The larger of 5 and 5% of the organization's median daily spend over the last 7 days |

The amounts are in the currency's units: $1 and $5 for USD. A larger organization therefore gets higher floors, and a quiet one keeps the minimums.

An administrator can override either floor for a currency in the [settings](#settings). An override replaces the computed floor until it is cleared; it must be greater than 0.

Scopes with no cost at all (no prices set for their models) are checked on tokens and on requests instead, with fixed floors:

| Metric | Hourly floor | Daily floor |
|---|---|---|
| Requests | 50 | 1,200 |
| Tokens | 50,000 | 1,200,000 |

When a scope breaches on more than one metric, one anomaly is raised: cost first, then tokens, then requests.

## Anomaly types

| Type | Checks | When |
|---|---|---|
| Hourly | One UTC hour against its baseline | Every hour, 5 minutes after the hour ends |
| Daily | One UTC day against its baseline | Every day, 5 minutes after the day ends |
| Early signal | The day in progress, projected to its end | Every 15 minutes |
| New spender | A scope seen for the first time | Every hour |

### Early signal

The early signal warns about a bad day before it ends. Every 15 minutes it projects the day's total from its spend so far, using the scope's usual hour-by-hour pattern for that weekday: if 30% of a usual Tuesday's spend happens by 10:00, and $60 was spent by then, the projected day is $200.

*   It waits until at least 15% of the day's usual spend should have happened, so a few early requests cannot project a huge day.
*   It is raised when the projected day reaches the daily upper band and the spend so far is at least the hourly floor.
*   When the day ends, the daily check settles it: if the day breached, the early signal becomes the daily anomaly; if not, it is resolved as "projection not met".

Scopes with no cost, and scopes with under 24 hours of history, get no early signal.

### New spender

A scope seen for the first time (a new App, say) has no history to compare with. If it spends at least the daily floor within its first 24 hours, it raises a new spender anomaly, once per scope and currency, with low confidence.

## Contributors and drivers

Each anomaly explains what changed.

The **driver** says which part of the cost moved most against the baseline. Cost is requests × tokens per request × cost per token, so the driver is one of:

| Driver | Meaning | Typical cause |
|---|---|---|
| Volume | More requests | A looping agent, a retry storm, a leaked key |
| Size | More tokens per request | Longer prompts or context, larger outputs |
| Mix | Higher cost per token | A switch to a pricier model |

When nothing rose, or it cannot be worked out, there is no driver.

**Contributors** are the top 3 values that grew the most against their own usual level, across these dimensions: model, App, LLM, token type (prompt, response, cache read, cache write), user, on behalf of, acting agent, interaction type and service tier. An App anomaly does not list Apps, and an LLM anomaly does not list LLMs. Chat usage with no App shows as "Studio Chat". Dimensions with a single value (every request used the same model, say) explain nothing on their own, so they are listed only when there is room.

An "on behalf of" name is marked when any of that user's calls in the window was not verified, as [agent traces](./agent-tracing.md#sessions) mark theirs. "(verification not recorded)" means that AI Studio doesn't know how the name was established, for example because the calls were recorded before 2.4.

After these come the **project** and the **agent type** that grew the most, if there are any. They are listed apart because each covers several of the values above. An App anomaly has no project. Agent types are those of the [catalog](./coding-agents.md#agent-types), whether verified or only recognized.

In a mass event with more than 200 scopes flagged in the same window, the Apps with the smallest excess are recorded without contributors, to keep the check fast. Their contributor list is empty.

### Related scopes

When one App explains most of a larger scope's spike, only the App is flagged. If an App carries at least 80% of the excess of its Team, its LLM or the organization, and that App has an anomaly, the larger scope does not get its own; it is listed under the App anomaly's **related scopes**. The same holds when that App is [muted](#mutes) for the window: the larger scope gets no anomaly, and it is listed under the App's anomaly only if the App has an open one. An LLM whose spike is spread across many Apps, none of them anomalous, is flagged on the LLM.

## Warming up

When detection is first switched on, AI Studio builds hourly totals for the last 35 days from the usage records it already holds. This runs in the background, a little at a time, so start-up does not wait for it. Detection waits for it, though: the first check finishes it before judging anything, and the detector reports that it is warming up until then.

Because the totals come from existing usage, scopes with 3 weeks or more of history get the full 4-week comparison as soon as the backfill is done. On a new installation, scopes start with the [shorter history](#the-usual-level) and move to the 4-week comparison as their history grows.

A price recalculation rebuilds the totals the same way, since it changes past costs.

## In the admin UI

**Spend anomalies**, after Analytics in the admin menu, lists the anomalies the signed-in administrator may see (see [Who can see what](#who-can-see-what)). It has three tabs: **Anomalies**, **Mutes** and **Settings**. A notice at the top says when detection is switched off in the settings, or still [warming up](#warming-up).

### Anomalies

The list shows each anomaly's scope, type, window, actual and expected spend, deviation, severity and status, newest first. Filter it by status, severity, type, scope, project (Enterprise), agent type and a date range (UTC), and sort it by when it was opened or last updated, by its window, or by its excess. Filters, sort and the open anomaly are kept in the address, so a filtered view or an anomaly can be shared as a link.

The **project** and **agent type** filters find the anomalies that show this project or agent type among their contributors. Anomalies from before this release don't have these. The project filter also finds the anomalies of the Apps that are in the project now. Without a global read of Apps, it finds only those.

Select an anomaly to open its details:

*   **The figures**: actual spend (and the projected day total, for an early signal), expected spend, the upper edge of the expected range, deviation, severity, confidence, and the resolve reason once resolved. "Some requests had no model price" means part of the spend could not be costed.
*   **Hourly values**: a chart (or a table) of the scope's hourly spend for the 48 hours either side of the window, against the expected spend and the upper edge, with the anomalous hours marked.
*   **Top contributors** and the **driver** (see [Contributors and drivers](#contributors-and-drivers)).
*   **Also explains**: the [related scopes](#related-scopes) that did not get anomalies of their own.
*   **Budget**: for a cost anomaly of an App, LLM or Team, how much of its budget was used, with a link to the budget.
*   **Links** to the analytics dashboard and, for an App or LLM, its request logs, set to the anomaly's window, and to the App, LLM or Team itself. The request logs cover the whole UTC days of the window, with a note giving the exact window.

With write permission, the details also offer the [actions](#statuses-and-actions): **Acknowledge**, **Resolve** and **Mark expected**, each with an optional reason. For an App anomaly, anyone who may publish Apps can also **Suspend App**: the App's requests are refused until it is activated again on its page. The anomaly is left as it is.

A link of the form `/admin/spend-anomalies/{id}`, as used in notifications, opens that anomaly.

### Mutes tab

Lists the upcoming and active mutes, or all of them. With write permission, **Mute a scope** creates one (pick the scope, start now or later, an end and a reason), and a scheduled or active mute can be edited or cancelled. See [Mutes](#mutes).

### Settings tab

Switches detection on and off, sets the sensitivity, and shows the **alert floors** for each currency: the floor in effect, hourly and daily, and an override field for each. Leave an override empty to use the scaled floor. **Add a currency** sets overrides for a currency that has no floors yet. Without write permission, the settings are read-only. See [Settings](#settings).

### Team owners (Enterprise)

A Team's owners are set in the **Team owners** section of the Team's page. Only members of the Team can be owners, and removing someone from the Team also removes them as an owner.

## In the Portal

Owners (see [Owners](#owners)) find **Spend anomalies** in the Portal menu, after Apps and, where it is shown, Projects. It lists the anomalies of the Apps and Teams they own, by status, with the same columns as the admin list. Opening one shows its figures, hourly values and top contributors. **Acknowledge**, with an optional note, tells the administrators that the owner is looking into it.

## Statuses and actions

An anomaly is **open** when it is raised. It stays open, and keeps being updated by later checks, until it resolves. Who can act on it, and what each action does:

| Action | Who | From | Result |
|---|---|---|---|
| Acknowledge | Administrators; the owners of its App or Team | Open | **Acknowledged**: someone is looking at it. Detection keeps updating it and still resolves it when spend is back to normal. |
| Mark expected | Administrators | Open or acknowledged | **Expected**: the spend was planned (a load test, a migration). The anomaly is closed, no further alerts are sent for it, and its window is left out of later baselines. |
| Resolve | Administrators | Open or acknowledged | **Resolved** by hand (reason "manual"). |

Each action records who took it and an optional reason (up to 1,000 characters), and raises an event. Detection resolves an anomaly by itself after three checks in a row back in band, and for the other reasons listed in [Events and notifications](./spend-anomaly-events.md#topics). It does not resolve it while that day's spend is still over its daily range (the completed day, or the day so far as projected): the anomaly then resolves on the first quiet hour after the day is back in range.

## Mutes

A mute silences one scope (an App, an LLM, a Team or the organization) for a period, for example during a planned load test:

*   The scope is not checked for any hour or day the mute overlaps, and those windows are left out of later baselines.
*   Muting an App also keeps its Team, its LLM and the organization from being flagged for the App's spend: a larger scope whose spike the muted App carries (at least 80%) gets no anomaly, as under [Related scopes](#related-scopes). A larger scope whose spike comes mostly from other Apps is still flagged.
*   An open anomaly of the scope is left as it is during the mute. Creating the mute raises a status change event for it, with the mute's reason and period.
*   A reason is required. The start may be up to one minute in the past (left out, it is now), and the end must be after the start.
*   A mute's scope cannot change. Its period and reason can, until it is cancelled; a running mute keeps its start. Cancelling ends it now: the scope is checked again from the next window. A cancelled mute is kept, and still covers the time it was in force.

A mute is **scheduled**, **active**, **ended** or **cancelled**.

## Settings

Detection has one set of settings for the installation:

| Setting | Default | |
|---|---|---|
| Enabled | On | Switches checking off and on without a restart (see [Switching it off and on](#switching-it-off-and-on)). |
| Sensitivity | Medium | See [Sensitivity](#sensitivity). |
| Floor overrides | None | Per currency, an hourly floor, a daily floor or both, in currency units. Each must be greater than 0. Clearing one restores the computed floor. |

The settings also show the **floors in effect** for each currency, with their source: *scaled* (computed from the organization's spend) or *override*, and whether detection is still [warming up](#warming-up).

## Who can see what

### Administrators

The `spend-anomalies` permission covers anomalies, mutes and settings: **read** lists and opens them, **write** also acts on anomalies and manages mutes and settings. In the Enterprise built-in roles, Owner and Administrator have read and write, and Editor, Viewer and Auditor have read.

`spend-anomalies` is a global permission, like `analytics`: it counts only when it is given globally, so a role given only within a [Workspace](./workspaces) cannot use spend anomalies at all. To let a Workspace administrator see that Workspace's anomalies, give them a global role with `spend-anomalies:read` (or write) as well as their Workspace role. Each anomaly is then shown only where its scope is visible:

| Anomaly | Shown to someone who can |
|---|---|
| App | Read the App (in its Workspace) |
| LLM | Read LLMs |
| Team, organization | Read Apps globally (these span Workspaces) |

A hidden anomaly answers as if it did not exist.

An LLM anomaly sums traffic from every Workspace. For someone without a global read of Apps, its contributors leave out the ones that name an App, a user, an agent (on behalf of, acting agent) or a project; the details then say that some contributors are hidden, and the API sets `contributors_redacted`. An App anomaly's contributors are its own traffic and are always shown, and so are those owners see in the Portal.

### Owners

People who are not administrators see the anomalies of the scopes they own, in the Portal:

*   An App's owner, and the owners of its Team, see the App's anomalies.
*   A Team's owners see the Team's anomalies (Enterprise, with a valid license).

Owners can acknowledge an open anomaly; marking it expected and resolving it are for administrators. Owners also receive its [notifications](./spend-anomaly-events.md#notifications). A Team's owners are set on the Team (they must be members of it), or by [declarative management](./declarative-management.md#teams-enterprise).

## Editions

| | Community | Enterprise with a valid license |
|---|---|---|
| App, LLM and organization anomalies | ✓ | ✓ |
| Team anomalies, Team mutes, Team owners | | ✓ |
| Mutes, settings, floors, actions | ✓ | ✓ |
| Owners' view in the Portal (App owners) | ✓ | ✓ |
| Roles with `spend-anomalies` permissions | (administrators only) | ✓ |

When the license lapses, Team scopes stop being checked, open Team anomalies are resolved, and Team anomalies are no longer listed.

## API

All routes are under `/api/v1` and answer 404 while `SPEND_ANOMALIES_ENABLED` is off. Amounts are in currency units for cost, and in tokens or requests otherwise. The full reference is in the API documentation (Swagger), under the spend-anomalies tag.

| Method and path | Permission | |
|---|---|---|
| `GET /spend-anomalies` | read | List. Filters: `scope_type`, `scope_id`, `type`, `severity`, `status`, `from` and `to` (RFC 3339; anomalies whose window overlaps them), `project_id` and `agent_type_id` (see [Anomalies](#anomalies)). `sort` by `opened_at` (default, newest first), `updated_at`, `window_start`, `excess` or `id`, `-` for descending. `page`, `page_size`. |
| `GET /spend-anomalies/{id}` | read | One anomaly with its hourly series (actual, expected and upper band) for its window ±48 hours, and links to its analytics and request logs. |
| `PATCH /spend-anomalies/{id}` | write | Body `{"data": {"attributes": {"action": "acknowledge", "reason": "..."}}}`; `action` is `acknowledge`, `resolve` or `expected`. 409 when the anomaly's status does not allow it. |
| `GET`, `PUT /spend-anomaly-settings` | read, write | The settings. A PUT replaces them: `enabled` is required, and any other field left out takes its default. |
| `GET`, `POST /spend-anomaly-mutes` | read, write | List (filters `scope_type`, `scope_id`, `status`, `external_id`) and create. |
| `GET`, `PATCH`, `DELETE /spend-anomaly-mutes/{id}` | read, write | One mute. PATCH changes `starts_at`, `ends_at`, `reason` or `external_id`; DELETE cancels it. |
| `GET /common/spend-anomalies`, `GET /common/spend-anomalies/{id}` | owner | The owners' view: anomalies of the Apps and Teams the caller owns. |
| `POST /common/spend-anomalies/{id}/acknowledge` | owner | Acknowledge, with an optional reason. |

Settings:

```json
PUT /api/v1/spend-anomaly-settings
{
  "data": {
    "attributes": {
      "enabled": true,
      "sensitivity": "medium",
      "floor_overrides": { "USD": { "hourly": 2, "daily": null } }
    }
  }
}
```

A mute:

```json
POST /api/v1/spend-anomaly-mutes
{
  "data": {
    "attributes": {
      "scope_type": "app",
      "scope_id": 42,
      "starts_at": "2026-12-10T08:00:00Z",
      "ends_at": "2026-12-10T20:00:00Z",
      "reason": "Load test"
    }
  }
}
```

`scope_type` is `app`, `llm`, `team` or `org`; the organization's `scope_id` is 0.

### Declarative management

The settings and mutes can be applied by `external_id`, like the other [declaratively managed](./declarative-management.md) types: `PUT`, `GET` and `DELETE` on `/api/v1/spend-anomaly-settings/by-external-id/{external_id}` and `/api/v1/spend-anomaly-mutes/by-external-id/{external_id}`, with the bodies above.

*   **Settings** are one set per installation: the first apply takes them over, and an apply under another `external_id` is refused (409). DELETE removes them, and the defaults apply again.
*   **Mutes**: an apply declares the whole mute. An update may keep a start in the past, cannot change the scope, and brings back a cancelled mute. DELETE cancels it.

## Switching it off and on

Detection is on by default. `SPEND_ANOMALIES_ENABLED=false` switches the whole feature off: nothing is rolled up or evaluated, the API answers 404 and the admin page is hidden (see [Configuration](./configuration.md#spend-anomaly-detection)). With the feature on, an administrator can switch detection off and on again in its settings without a restart. While detection is off in the settings, the hourly totals keep being built, so baselines stay complete. No anomalies are raised for the time it was off: when it is switched on again, checking resumes from the most recent hour and day, and the windows in between are skipped.

## Related

*   [Events and notifications](./spend-anomaly-events.md)
*   [Roles and Permissions](./rbac.md)
*   [Declarative Management](./declarative-management.md)
*   [Budget Control](./budgeting.md)
*   [Analytics & Monitoring](./analytics.md)
*   [Observability](./observability.md)
