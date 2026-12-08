# Spend Anomaly Detection

Budgets alert at 80% and 100% of a fixed limit. A looping agent, a switch to a pricier model or a leaked key can run at several times normal spend for days and still stay under budget, and Apps with no budget are never checked at all. Spend anomaly detection compares each scope's spend with its own recent history and raises an anomaly when spend runs well above it.

Detection runs in AI Studio from the usage every gateway already reports. Nothing changes on the request path or on edge gateways. It is off by default while the feature is in development; see [Switching it on](#switching-it-on).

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

An administrator can override either floor for a currency. An override replaces the computed floor until it is cleared; it must be greater than 0.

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

In a mass event with more than 200 scopes flagged in the same window, the Apps with the smallest excess are recorded without contributors, to keep the check fast. Their contributor list is empty.

### Related scopes

When one App explains most of a larger scope's spike, only the App is flagged. If an App carries at least 80% of the excess of its Team, its LLM or the organization, and that App has an anomaly, the larger scope does not get its own; it is listed under the App anomaly's **related scopes**. An LLM whose spike is spread across many Apps, none of them anomalous, is flagged on the LLM.

## Warming up

When detection is first switched on, AI Studio builds hourly totals for the last 35 days from the usage records it already holds. This runs in the background, a little at a time, so start-up does not wait for it. Detection waits for it, though: the first check finishes it before judging anything, and the detector reports that it is warming up until then.

Because the totals come from existing usage, scopes with 3 weeks or more of history get the full 4-week comparison as soon as the backfill is done. On a new installation, scopes start with the [shorter history](#the-usual-level) and move to the 4-week comparison as their history grows.

A price recalculation rebuilds the totals the same way, since it changes past costs.

## Switching it on

Set `SPEND_ANOMALIES_ENABLED=true` (see [Configuration](./configuration.md#spend-anomaly-detection)). An administrator can then switch detection off and on again in its settings without a restart. While detection is off in the settings, the hourly totals keep being built, so baselines stay complete. No anomalies are raised for the time it was off: when it is switched on again, checking resumes from the most recent hour and day, and the windows in between are skipped.

## Related

*   [Events and notifications](./spend-anomaly-events.md)
*   [Budget Control](./budgeting.md)
*   [Analytics & Monitoring](./analytics.md)
*   [Observability](./observability.md)
