# Spend anomaly detection

Status: 2.4 (TAS-64, stories TAS-63, TAS-65 and TAS-66; epic midsommar-clean-rnnk). On by default; `SPEND_ANOMALIES_ENABLED=false` switches it off. User documentation: [docs/site/docs/spend-anomalies.md](../docs/site/docs/spend-anomalies.md).

Code: `services/spendanomaly/detect` (the pure statistics: baselines, band, floors, projection, driver, severity), `services/spendanomaly` (roller, scheduler, evaluator, contributors and grouping, floors provider, settings, mutes, lifecycle store, outbox), `services/eventoutbox` (publishing from an outbox table, shared with coding-agent governance events), `models/spend_anomaly.go` (tables), `metrics/spend_anomaly.go`, `config/spend_anomalies.go`, `pkg/studio` (wiring).

Every number below comes from the code. Where it helps, the Go identifier is given so a maintainer can find it; the unexported tunables of the detector are in `services/spendanomaly/detect/params.go`.

## Overview

Budgets alert at percentages of a fixed limit, by default 80% and 100%. A looping agent, a switch to a pricier model or a leaked key can run at several times normal spend for days and stay under budget, and Apps with no budget are never checked. Spend anomaly detection compares each scope's spend with its own recent history and raises an anomaly when it runs well above it.

It runs on the hub (AI Studio), on the leader replica, from the chat records every gateway already reports (`llm_chat_records`). Nothing changes on the request path or on edges. The detector writes an anomaly row and a `cost.anomaly.*` event; notifications, audit, webhooks and plugins subscribe to the events.

### Scopes and editions

A scope is what an anomaly is about (`spendanomaly.ScopeType`):

| Scope | `scope_type` | Edition |
|---|---|---|
| App | `app` | Community and Enterprise |
| LLM | `llm` | Community and Enterprise |
| Organization (the whole installation, `scope_id` 0, named "Organization") | `org` | Community and Enterprise |
| Team | `team` | Enterprise with a valid license |

Team scopes are evaluated only while `spendanomaly.TeamScopeActive` holds: `group_access.IsFilteringEnabled()` (Teams are an Enterprise feature) and a valid license. Without it, Team rollups are still written, but Team scopes are not evaluated and cannot be muted, and open Team anomalies are resolved with reason `edition_changed` (`SweepEdition`).

Each scope is judged separately per currency: a scope with spend in two currencies is two series, and amounts are never added across currencies (`budget.CurrencySQL`). Chat traffic with no App (`app_id` 0) has no App scope; it counts towards its LLM, Team and the org, and shows as the contributor "Studio Chat" (`StudioChatName`).

## Architecture

```
llm_chat_records ──(leader, every 1 min)──► Roller ──► spend_rollup_hours
Scheduler (leader, 1 min tick, one run at a time)
  └─ Evaluator.RunAt(now): roll up, then evaluate due windows
       hourly · daily · early signal (every 15 min) · new spender
       detect (pure Go) → candidates → contributors and grouping
       → Lifecycle.Apply (one transaction: spend_anomalies, exclusions,
         watermark, spend_anomaly_outbox)
Outbox publisher (leader) → event bus (cost.anomaly.*) → subscribers
```

### Hourly rollups

The `Roller` (`services/spendanomaly/roller.go`) keeps `spend_rollup_hours`: every UTC hour's cost, prompt, response, cache-read and cache-write tokens and request count, per scope (App, LLM, Team, org) and currency. It runs on the leader every minute (`DefaultRollInterval`).

- **Incremental roll.** New chat records (by id, above `roll_cursor_id` in `spend_anomaly_state`) mark the hours their `time_stamp` falls in as dirty. Each dirty hour is recomputed in full from the raw records and replaced, never incremented, so a rollup always equals a sum over the raw rows. Late edge rows, replays (deduplicated upstream) and repricing go through the same path. The cursor passes an id only after it has been visible for `rollSettleCycles` (2) cycles, so a row whose transaction commits after rows with higher ids is still rolled.
- **Requests.** Every chat record counts as a request, including failed and zero-token calls. The tokens metric is prompt plus response tokens.
- **Backfill.** On first start, the roller backfills the retained 35 days (`RollupRetention`) from existing chat records, newest day first, one day (`backfillChunk`) at a time, with at most 20 seconds of backfill work per cycle (`defaultBackfillBudget`), so start-up never waits for it. `backfill_done_at` marks the end. A price recalculation (`replicas.SignalSpendRecalculated`) restarts the backfill, because stored costs were rewritten.
- **Late rows.** Records for an hour at or before the hour watermark (already evaluated) are rolled up, but that hour is not evaluated again. They are counted in `aistudio_spend_anomaly_late_rows_total` and logged. The count is kept in memory above the cursor, so a restart or leader change counts the late rows of the last two roll cycles (`rollSettleCycles`) again; the rollups themselves are exact.
- **Retention.** Every replica deletes rollups older than 35 days, at most once an hour (`pruneEvery`).

The settings report `warming_up` while `backfill_done_at` is not set (`SettingsStore.WarmingUp`).

### Scheduler and evaluator

The `Scheduler` ticks every minute (`DefaultSchedulerInterval`) on the leader and calls `Evaluator.TryRunAt(now)`. There is one run at a time: a tick that arrives while a run is in flight is skipped, logged and counted in `aistudio_spend_anomaly_skipped_runs_total` (EC-30). In harness mode (`SPEND_ANOMALIES_TEST_HARNESS`) the scheduler is not started and runs happen only through the evaluate endpoint; the roller keeps running.

A run at instant `at` (`Evaluator.RunAt`):

1. Loads the settings. If detection is switched off in the settings, it clears the watermarks and stops (see [Switching detection off and on](#switching-detection-off-and-on)).
2. Rolls up what is new (`Roller.CatchUp`, which also finishes the backfill in one call, ignoring the per-cycle budget). Detection therefore waits for the backfill on the first run.
3. Sweeps the anomalies of deleted scopes and, when Teams are not active, Team anomalies.
4. Evaluates every window due at `at` after its watermark, oldest first (`dueWindows`):
   - hour H when `at ≥ H + 1h + 5m` (`EvalGrace` is 5 minutes, so late rows of the last minutes are rolled up first);
   - day D when `at ≥ D + 24h + 5m`;
   - the early signal of the day containing `at`, when `at` is at least 15 minutes (`EarlySignalEvery`) after the last one.

   A nil watermark (fresh install, or after a switch-on) starts at the latest due window, so the first run never evaluates the history before it. No window older than the rollup retention is evaluated. Windows are UTC.
5. Hands each window's result to the lifecycle (`Lifecycle.Apply`), which commits it with the window's watermark in one transaction. A failed window stops the run and is retried on the next one; an evaluated window is never evaluated again.

Hourly and daily windows and their baselines read only rollup hours that ended before `at`. The early signal's spend so far is the day's rollup hours up to and including the hour containing `at`.

### Lifecycle and outbox

The states and transitions are in [Lifecycle](#lifecycle).

The lifecycle store (`Store`, `services/spendanomaly/lifecycle.go`) applies runs, administrator actions, mutes, scope removals and edition changes to `spend_anomalies`, and writes each resulting event to `spend_anomaly_outbox` in the same transaction. A scope has at most one open (or acknowledged) anomaly per currency. Constants: a breach within 24 hours of a resolve reopens the resolved anomaly (`reopenWithin`); an open anomaly escalates when a breach's excess reaches 2× the excess last alerted on (`escalateFactor`); 3 consecutive in-band windows resolve it (`resolveAfterInBand`), but not while its day is over its daily band (see [Lifecycle](#lifecycle)).

The outbox publisher (`Outbox`, leader only) claims events, publishes them on the bus with their `event_id` as the event ID, and marks them published. It polls every 5 seconds (`eventoutbox.Poll`) or when nudged after a commit, loads at most 100 events at once (`eventoutbox.Batch`), reserves a claimed event for 30 seconds (`outboxClaim`) and keeps published events for 14 days (`eventoutbox.Retention`). When publishing fails, the pass ends and the replica releases the event for the next pass, but only if it still holds the claim. A crash between publishing and marking publishes the same event again once the claim runs out, so delivery is at least once and consumers deduplicate on `event_id`. The topics are `cost.anomaly.opened`, `cost.anomaly.escalated`, `cost.anomaly.status_changed` and `cost.anomaly.resolved` (`spendanomaly.Topics`).

## Detection method

The statistics are in package `detect`, pure Go with no database access. `detect.Robust` implements the `detect.Detector` interface; another statistical model can replace it behind that interface.

Cost values are fixed point, currency × 10000 (`detect.CostScale`), as on `llm_chat_records` and `spend_rollup_hours`. Cost floors are in the same units internally; overrides are stored in currency units and converted in one place (`overrideFor`).

### Baselines

`detect.SelectBaseline` picks the samples for a window. All times are on the window clock; the run time plays no part.

| Baseline | Samples | Confidence |
|---|---|---|
| Primary (hourly window) | The same hour of week in the previous 4 weeks (`baselineWeeks`) | normal |
| Primary (daily window) | The same weekday in the previous 4 weeks | normal |
| Fallback (hourly window) | The same hour of day on each of the last 7 days (`fallbackDays`) | low |
| Fallback (daily window) | Each of the last 7 days | low |

- **History** is the evaluated window's start minus the start of the scope's first rollup hour (`FirstSeen`). Rollup retention bounds it at 35 days.
- **Under 24 hours** of history (`detect.MinHistory`): the window is not judged (`BaselineWarmingUp`); only the new-spender rule runs (EC-9).
- **Under 14 days** of history (`detect.FullHistory`), or fewer than 3 usable primary samples (`minPrimarySamples`): the 7-day fallback, confidence low (EC-10, EC-32). Since a primary sample must not start before `FirstSeen`, a scope needs at least 21 days of history for 3 same-slot samples; between 14 and 21 days it stays on the fallback.
- No sample starts before `FirstSeen`, so a window from before the scope existed, or a partial first day, is never read as 0.
- **No usable sample** (every fallback sample excluded): the window is not judged (`BaselineNoSamples`). An empty baseline is never treated as an idle scope; idle means real zero-valued samples.
- A window with no rollup reads as 0, so a scope that has history but spent nothing in some sample windows has zeros there.

### Band

`detect.Robust.Evaluate`, for the window's value `actual`, its baseline samples and the floor for the window's granularity:

```
expected   = median(samples)
MAD_eff    = max(MAD(samples), 0.1 × expected, ε)
band_upper = expected + max(z × 1.4826 × MAD_eff, expected, floor)
```

- MAD is the median absolute deviation around the median (`detect.MAD`). 1.4826 (`madToSigma`) scales it to a normal-consistent standard deviation. The lower bound 0.1 × median (`madMedianFraction`) keeps a very steady baseline from flagging small moves; ε is 1e-9 (`madEpsilon`).
- A window is a **candidate** when `actual ≥ band_upper`. One number carries the three conditions: the robust score, a deviation of at least 100% over expected, and the floor.
- **Idle scope** (expected 0, every sample 0): the band is at least 2 × floor (`idleFloorMultiple`), and the deviation is reported as new activity (`Verdict.NewActivity`) instead of a percentage. No division happens without a guard (EC-11, EC-37).
- Only upward moves are candidates (EC-14).
- `excess = max(0, actual − expected)`; `deviation_pct = excess / expected × 100` (not set for new activity).

### Sensitivity

The administrator's sensitivity sets z (`detect.Sensitivity.Z`). It changes only the score term of the band; the 100% and floor terms stay.

| Sensitivity | z | Identifier |
|---|---|---|
| Low | 5.0 | `detect.SensitivityLow` (`zLow`) |
| Medium (default) | 3.5 | `detect.SensitivityMedium` (`zMedium`) |
| High | 2.5 | `detect.SensitivityHigh` (`zHigh`) |

A stored value that is not one of the three is evaluated as medium.

### Severity

`detect.SeverityOf(excess, floor, deviation_pct)`:

| Severity | Rule |
|---|---|
| critical | excess ≥ 10 × floor, or deviation ≥ 1000% (`criticalFloorMultiple`, `criticalDeviationPct`) |
| high | excess ≥ 4 × floor, or deviation ≥ 400% (`highFloorMultiple`, `highDeviationPct`) |
| medium | otherwise |

New activity and new spenders pass a deviation of 0, so only the floor multiple grades them.

### Confidence

`detect.ConfidenceLow` for a window judged on the 7-day fallback baseline and for every new spender; otherwise `normal`.

## Floors

A floor is the minimum excess that can raise an anomaly, per currency (or unpriced metric), per hour and per day. It keeps small scopes from alerting on cents.

### Cost floors

`detect.CostFloors`, per currency, recomputed at the start of every run (`ScaledFloors.Refresh`) and cached for the settings API (EC-38):

| Floor | Formula |
|---|---|
| Hourly | max(1, 0.05 × median of the org's hourly totals over the last 7 days) |
| Daily | max(5, 0.05 × median of the org's daily totals over the same days) |

- The minimums are 1 and 5 units of the currency (`minHourlyCostFloor`, `minDailyCostFloor`); the fraction is 5% (`floorOrgFraction`).
- The org's hourly totals are every hour of the 168 hours before the current hour (`floorLookback`), 0 where nothing was spent. The daily totals are those same hours summed by UTC day, so the first and last day can be partial.
- A currency with no org spend in the last 7 days and no override gets the minimums.

### Overrides

An administrator can override a currency's hourly floor, daily floor or both (`spend_anomaly_settings.floor_overrides`, keyed by a three-letter currency code, values in currency units). A set value replaces the scaled floor and the source becomes `override`; a field left null keeps the scaled floor, and clearing an override restores it (AC6 to AC8). Values must be greater than 0 (EC-42); `ValidateSettings` rejects anything else, and the detector ignores non-positive values. The floors in effect carry one source per currency: `override` when either value is overridden, else `scaled` (`detect.FloorSource`).

### Unpriced floors

Tokens and requests are judged only for unpriced scopes (see below), with fixed floors that cannot be overridden (`detect.UnpricedFloors`):

| Metric | Hourly | Daily (24×, `unpricedDailyMultiple`) |
|---|---|---|
| Requests | 50 (`unpricedRequestsHourlyFloor`) | 1,200 |
| Tokens | 50,000 (`unpricedTokensHourlyFloor`) | 1,200,000 |

## Anomaly types

| Type | `type` | Run | Window |
|---|---|---|---|
| Hourly | `hourly` | hourly | one UTC hour |
| Daily | `daily` | daily | one UTC day |
| Early signal | `early_signal` | every 15 minutes | the UTC day in progress |
| New spender | `new_spender` | hourly | the evaluated hour |

### Hourly and daily

For each active, unmuted scope and currency whose window is not marked expected: select the baseline, then judge the window with the band above (`Evaluator.judge`).

- **Priced scope:** judged on cost.
- **Unpriced scope:** cost is 0 in the window and in every baseline sample (`detect.Unpriced`, EC-1). Judged on tokens and on requests, with the unpriced floors.

### Early signal

`detect.EvaluateEarly`, every 15 minutes, for the day containing `at`:

- `so_far` is the day's spend up to now. `expected_share` is the share of the day's expected spend that should have happened by now: the sum of the hour-of-day profile up to now (the current hour counted by its elapsed fraction) divided by the profile's sum for the whole day. The profile is, for each hour of the day, the median of that hour's same-hour-of-week samples from the previous 4 weeks (`detect.HourProfile`), leaving out hours before `FirstSeen` and excluded hours. An empty profile falls back to a linear share (elapsed hours / 24).
- No verdict while `expected_share < 0.15` (`minExpectedShare`, AC4).
- `projected = so_far / expected_share`, judged against the daily baseline and the daily floor.
- Candidate when `projected ≥ daily band_upper` and `so_far ≥ hourly floor`.
- Expected, band, excess, deviation and severity refer to the projected day total; the anomaly also carries `so_far` as its actual and `projected`.
- Only priced scopes with a ready daily baseline are checked: unpriced and warming-up scopes are skipped.

When the day completes, the daily run settles it: a daily breach of the same day turns the early signal into the daily anomaly silently (EC-22), and an in-band day resolves it with reason `projection_not_met`.

### New spender

`detect.NewSpender`, in hourly runs, for a scope and currency with under 24 hours of history:

- History and spend are on the run clock: history is `now − FirstSeen`, and spend is all cost since `FirstSeen` in rollup hours that ended before `now`.
- Candidate when history is under 24 hours and spend ≥ the currency's daily cost floor.
- At most once per scope and currency (EC-39): a scope that already has a `new_spender` anomaly in that currency never gets another.
- Confidence low; severity from the floor multiple (excess is the whole spend).
- Cost only, so an unpriced new scope never raises one.

## One candidate per scope, currency and window

The anomaly tables are keyed without the metric: a scope has one open anomaly per currency. A run therefore has at most one candidate per scope, currency, granularity and window start (`spendanomaly.CandidateKey`). When several metrics breach, `spendanomaly.MetricPrecedes` keeps one: cost, then tokens, then requests. Cost is only judged for priced scopes, so an unpriced scope breaching on tokens and requests reports tokens; the requests breach shows in the driver and contributors, not as a second row.

An open anomaly is updated only by candidates and in-band windows of its own granularity and metric (an early signal is a day window). A breach of another granularity while an anomaly is open is the same incident and raises nothing.

## Root cause

### Driver

`detect.ClassifyDriver` explains what moved. Cost = requests × tokens per request × cost per token, so it compares the window with the baseline (the median of each total over the baseline windows) on three ratios and picks the one with the largest log-ratio (AC2, AC3, EC-6):

| Driver | Ratio |
|---|---|
| `volume` | requests |
| `size` | tokens per request |
| `mix` | cost per token (for example a switch to a pricier model) |

A ratio with a zero on either side is skipped. If none can be computed, or none rose, the driver is unknown (empty). For an early signal, the window is the day so far, and each baseline day's totals are scaled by the expected share the projection divides by, so a volume surge early in the day is not understated; tokens per request and cost per token do not depend on the share.

### Contributors

Contributors are computed from the raw chat records, only for candidates (`Evaluator.breakdown`). For each dimension value, the metric is summed in the window and in each baseline window; its expected value is the median over the baseline windows, and its excess is actual minus expected. The anomaly keeps the top 3 (`maxContributors`) by excess.

Dimensions (`Dim*` in `contributors.go`): `model`, `app` (not for App scopes), `llm` (not for LLM scopes), `token_type`, `user`, `on_behalf_of`, `acting_agent`, `interaction_type`, `service_tier`. After the top 3 come `project` (not for App scopes) and `agent_type` (TAS-107).

An `on_behalf_of` contributor carries `verification` (TAS-119), from the `subject_verification` of the user's records in the window (`breakdown.addVerification`): one record that was not verified makes the user not verified, `verified` needs every record to say so, and otherwise it is absent. It is in the stored row, the API and the event.

- `token_type` splits cost into `prompt`, `response`, `cache_read` and `cache_write` at the model's price (`ModelPrice`); for the tokens metric it splits tokens into `prompt` and `response`. Requests have no token type.
- App and LLM values show their names; `app` 0 is "Studio Chat" (EC-17). `user` is left out for records with no user.
- A dimension with a single value (every request on the same model, say) carries the whole excess and explains nothing, so values of dimensions with several values rank first; single-value dimensions only fill the remaining places.
- **`project` and `agent_type`** take in several of the other values, so they don't compete with them: the value of each with the largest excess is appended (`appendLargest`), with its `id`. An agent type counts only if it is in the catalog, whatever its source; a declared one is matched by its catalog id. Judge calls count for none. Both are in the stored row and the API (`SpendAnomalyStoredContributor`), not in the `cost.anomaly` event, whose v1 contract is `SpendAnomalyContributor`.
- For an early signal the comparison is the day so far against the same span of each baseline day; for a new spender there is no baseline, so every value's expected is 0.

**Cap.** Each candidate's breakdown is a scan of raw records, so a window computes contributors for at most 200 candidates (`DefaultMaxContributors`). Parents (Team, LLM, org) always get theirs, since grouping needs them. Apps fill the remaining places, largest excess first. Apps past the cap (a mass event) are recorded with an empty, non-nil contributor list, meaning not computed; it is not filled later. They are counted in `aistudio_spend_anomaly_contributors_skipped_total` and logged.

### Budget

Each recorded candidate carries a budget block: whether its App, LLM or Team has a budget, the limit, and the share of it used in the current budget period (from the rollups, in the candidate's currency). The org has no budget block values.

## Grouping

Scopes are evaluated Apps first, then Teams, LLMs and the org (`sortedSeries`), so a parent can be compared with its Apps.

- **Parent suppression (EC-15).** A parent candidate (Team, LLM or org) whose top App in its contributor breakdown carries at least 80% (`groupShare`) of the parent's excess is suppressed when that App is a candidate in the same run, already has an open or acknowledged anomaly in the same currency, or is muted for the parent's window (the whole window, or the day so far for an early signal). The parent is not recorded; it goes into the App anomaly's related scopes instead. A muted App with no open anomaly keeps no record of it (the relation finds no anomaly), and as for every suppressed parent no `anomalous` exclusion is written. Studio Chat is never the top App, since it has no App scope.
- **Related scopes.** When the App is a candidate in the run, the parent is put on the App candidate, so the opened event carries it. The run also carries every relation (`RunResult.Related`), and the lifecycle appends it, deduplicated by type and ID, to the App's open anomaly in the same transaction, with no event. This covers an App whose open anomaly is not a candidate in this run.
- **Basis of the share.** The top App's excess is its actual minus its median over the baseline windows. It is measured against the parent's verdict excess for hourly, daily and new-spender candidates. For an early signal the verdict excess is on the projected day while the breakdown compares the day so far, so the parent's total App excess in the breakdown is used instead.
- An LLM whose spend is spread across Apps with no anomalous App stays on the LLM (EC-16).
- Parents are only suppressed into Apps, never into each other: a Team and the org explained by the same App both become its related scopes.

## Lifecycle

An anomaly is `open`, `acknowledged`, `resolved` or `expected` (`models.SpendAnomalyStatus*`). Open and acknowledged count as open: a scope has at most one of them per currency (`openStatuses`). All changes go through the lifecycle store (`services/spendanomaly/lifecycle.go`, `actions.go`, `sweeps.go`, `mutes.go`), and each event is written to the outbox in the same transaction as the change.

| From | On | To, event |
|---|---|---|
| none | a breach (candidate) | `open`, `cost.anomaly.opened` |
| `resolved`, the same window | a breach of that window | `open` again, `cost.anomaly.escalated` |
| `resolved` within 24 hours (`reopenWithin`) | a breach of another window | the latest such anomaly reopens on the new window, `cost.anomaly.escalated` (EC-21) |
| `expected`, the same window | a breach of that window | nothing |
| open or acknowledged | a breach whose excess is at least 2× `last_alerted_excess` (`escalateFactor`) | status unchanged, figures updated, `last_alerted_excess` raised, `cost.anomaly.escalated` |
| open or acknowledged | a smaller breach | figures updated, in-band count reset, no event |
| open or acknowledged | an in-band window | in-band count + 1; at 3 (`resolveAfterInBand`) `resolved` with `back_in_band`, `cost.anomaly.resolved`, unless the window is held (below) |
| open or acknowledged | a held in-band hour: its day is over its daily band | in-band count + 1, no resolve |
| open early signal | its day completes above the band | the same row becomes the daily anomaly, figures updated, no event (EC-22) |
| open early signal | its day completes in band | `resolved` with `projection_not_met`, `cost.anomaly.resolved` |
| `open` | Acknowledge (owner or administrator) | `acknowledged`, `cost.anomaly.status_changed` (action `acknowledged`) |
| open or acknowledged | Mark expected (administrator) | `expected`, an `expected` exclusion, `cost.anomaly.status_changed` (action `expected`) |
| open or acknowledged | Resolve (administrator) | `resolved` with `manual`, `cost.anomaly.resolved` |
| open or acknowledged | a mute created over its scope | status unchanged, `cost.anomaly.status_changed` (action `muted`) (EC-40) |
| open or acknowledged | its App, LLM or Team deleted | `resolved` with `scope_removed`, `cost.anomaly.resolved` (EC-18) |
| open or acknowledged Team | Team scopes not active | `resolved` with `edition_changed`, `cost.anomaly.resolved` (EC-34) |

Rules:

- **One unit per incident.** An open anomaly is changed only by candidates and in-band windows of its own granularity and metric; an early signal is a day window. A breach of another granularity or metric while it is open is the same incident: it raises nothing and only sets `last_evaluated_at`. Escalation and the in-band count therefore stay in one unit.
- **Window.** An anomaly keeps the window it opened on; a reopen moves it to the new breach's window and clears the actor, action reason, contributors and related scopes of the resolved window.
- **Figures on a breach** (`setNumbers`): the verdict replaces the stored figures. Contributors, budget and scope name snapshots are kept when the candidate carries none (an empty contributors list past the cap means "not computed"); related scopes are merged, deduplicated by type and ID.
- **In band.** In-band windows of an early-signal run never count (a day on track is not back in band). Any breach of the anomaly's unit resets the count.
- **Not while the day breaches.** Before it applies any window, a run works out which scopes' days are over their daily band (`dayBreaches`): a completed day by its daily verdict, when its daily window is due in the run (hour 23 and the day are both due at 00:05), and the day in progress by its early-signal projection. Only the verdicts are computed, not contributors. An in-band hour of such a day is held (`InBand.Held`): it counts but does not resolve, so the daily or early-signal run of the same instant cannot reopen a just-resolved anomaly. The anomaly resolves on the first in-band hour after its day is back in band. The projection is recomputed for each hourly run, since the early-signal run (every 15 minutes) rarely shares one.
- **Acknowledged** is a note for administrators, not a silence: detection keeps updating, escalating and resolving the anomaly. Acknowledging is allowed only from `open`. Every administrator action on a `resolved` or `expected` anomaly, or a second acknowledge, is refused (`ErrInvalidTransition`, 409 from the API). An action stores its actor and reason on the anomaly and carries them in the event's change.
- **Removed scopes.** The `system.app.deleted`, `system.llm.deleted` and `system.group.deleted` subscriber resolves at once on the replica that deleted the object (relayed copies are skipped); every run also sweeps open anomalies of Apps, LLMs and Teams that no longer exist (`SweepRemovedScopes`), in case an event was lost. The name snapshots are kept. Every run also resolves open Team anomalies while Team scopes are not active (`SweepEdition`).
- **Duplicates.** A run with two candidates for one scope, currency and window is refused before anything is written (`ErrDuplicateCandidate`); the evaluator keeps one (`MetricPrecedes`).
- **Concurrency.** The scheduler, administrator actions, the deletion subscriber, mutes and the sweeps write the same rows from different replicas. Each transaction row-locks the anomalies it may change (`SELECT ... FOR UPDATE` on Postgres; SQLite serialises writers), in ascending ID order so two writers cannot deadlock. A row resolved by a concurrent writer is skipped, so an anomaly gets one `cost.anomaly.resolved`.
- **Watermarks.** A run's watermark (hour, day or last early signal) advances in the same transaction as its anomalies, and never moves back.

## Exclusions from baselines

A window that should not count as normal is left out of later baselines (`spend_anomaly_exclusions` and the mutes):

- **Anomalous:** every hourly or daily candidate the lifecycle records writes an `anomalous` exclusion for its window and granularity. It excludes only samples of the same granularity and start. Early signals and new spenders write none. A suppressed parent is not recorded, so it writes none either.
- **Expected:** marking an anomaly expected writes an `expected` exclusion for its window, which wins over `anomalous`. An expected window excludes every sample it overlaps, of either granularity (an expected day excludes its hours). An expected window is also not evaluated itself.
- **Muted:** a sample overlapping a mute of the scope is excluded.

Exclusions apply only while the excluded window starts at most 8 days before the evaluated window's start (`detect.ExclusionWindow`, EC-13), so the baseline adapts to lasting growth. Sample ages are exact multiples of a day or a week on the window clock, so the window drops out of exactly the next same-slot baseline (hour of week or weekday) and of every 7-day fallback sample, then re-enters (TAS-63 AC13, TAS-66 AC3). Any cutoff from 7 up to 14 days behaves the same; one under 7 days would never exclude a same-slot sample.

## Mutes

A mute silences one scope (App, LLM, Team or the org) for a period (`spend_anomaly_mutes`, `services/spendanomaly/mutes.go`):

- A scope muted for any part of a window is not evaluated in it (EC-20), and muted windows are left out of baselines (see above).
- A muted App's Team, LLM and the org are still evaluated, but a parent whose excess the muted App carries (at least 80%) is suppressed as in [Grouping](#grouping). So a mute on the App covers planned load (EC-39) without moving the alert to its parents, and a parent spike carried mostly by other Apps still alerts.
- An open anomaly is left as it is during the mute (EC-40). Creating a mute over a scope with open anomalies emits `cost.anomaly.status_changed` with action `muted`, the mute's reason, creator and period, for each of them; a scope with none emits nothing.
- Validation (`ValidateMute`): a reason is required, at most 1000 characters (`muteReasonMax`); start and end are required and the end must be after the start; a new start may be at most one minute in the past (`muteStartSlack`, EC-41); the scope must exist (the org is scope ID 0); Team mutes need Teams to be active.
- A mute's scope cannot change. Cancelling a mute sets `cancelled_at`: it no longer silences the scope, but still covers the time it was in force, for evaluation and for baselines. A cancelled mute cannot be edited, except when an external-ID apply declares it anew.

## Switching detection off and on

There are two switches:

- `SPEND_ANOMALIES_ENABLED` (default `true`) switches the whole feature. Off (`false`), the roller is not started, nothing is evaluated, and the routes answer 404.
- The administrator's setting (`spend_anomaly_settings.enabled`, default on; no row means the defaults: enabled, medium, no overrides) switches evaluation only. The rollups keep running.

No alerts are raised for the time detection was off (EC-23):

- While the setting is off, every run clears the hour, day and early-signal watermarks and evaluates nothing.
- On a switch-on (false to true), the settings store clears the watermarks again in the same transaction and records `enabled_since`.
- After a switch-on, no window that starts before `enabled_since` is evaluated: hourly and daily windows start at the first hour or UTC day boundary at or after it (`dueWindows`), so the day that contained the switch-on gets no daily run. Early signal waits for the first UTC day that starts after `enabled_since`, and a new-spender check is skipped for a window whose UTC day starts before it, since the spend since first seen includes the off period. The evaluator keeps `enabled_since` when it clears its own watermarks (`clearWatermarks`), so a concurrent switch-on is not lost.

Baselines still include the off period, since the rollups kept running.

## API and access

Routes (`api/api.go`; all 404 while `SPEND_ANOMALIES_ENABLED` is off, `requireSpendAnomaliesEnabled`). The user-facing reference, with bodies, is the [docs page](../docs/site/docs/spend-anomalies.md#api).

| Routes | Handler | Gate |
|---|---|---|
| `GET /spend-anomalies`, `GET /spend-anomalies/:id`, `PATCH /spend-anomalies/:id` (acknowledge, resolve, expected) | `api/spend_anomaly_handlers.go` | `spend-anomalies` read / write, then object visibility |
| `GET`/`PUT /spend-anomaly-settings` | `api/spend_anomaly_settings_handlers.go` | read / write |
| `GET`/`POST /spend-anomaly-mutes`, `GET`/`PATCH`/`DELETE /spend-anomaly-mutes/:id` | `api/spend_anomaly_mute_handlers.go` | read / write |
| `PUT`/`GET`/`DELETE` `/spend-anomaly-settings/by-external-id/:external_id`, same for `/spend-anomaly-mutes` | `api/spend_anomaly_external_id_handlers.go` | read / write |
| `GET /common/spend-anomalies`, `GET /common/spend-anomalies/:id`, `POST /common/spend-anomalies/:id/acknowledge` | `api/spend_anomaly_handlers.go` | ownership (`spendanomaly.ScopeOwners`, `Owned`) |

`spend-anomalies` (`pkg/authz/catalogue.go`; read, write) is a global resource, like `analytics`: a binding scoped to a Workspace grants nothing on it, so a Workspace administrator needs a global role with `spend-anomalies:read` or `write` besides the Workspace role. After the route gate, each anomaly is visible where its scope is (`spendAnomalyAdminScope`, `spendAnomalyVisible`): an App anomaly where the caller may read the App (its Workspace), an LLM anomaly with LLM read, and Team and org anomalies, which span Workspaces, only with a global read of Apps. A hidden anomaly answers 404, like a missing one. Contributors are redacted across Workspaces (`spendAnomalyRedaction`, .111): for a caller without a global read of Apps, every anomaly other than an App's leaves out the contributors of dimensions `app`, `user`, `on_behalf_of`, `acting_agent` and `project` (`spendAnomalyIdentifyingDims`), and `contributors_redacted` is true when any were left out; the drawer then says some contributors were hidden. In practice this is LLM anomalies, since Team and org anomalies need a global read of Apps to be seen. App anomalies (their own traffic) and the `/common` owner routes are not redacted. Nothing stored changes. Team anomalies exist only while Team scopes are active (EC-33). Enterprise system roles: Owner and Administrator have the wildcard; Editor, Viewer and Auditor read (`enterprise/features/rbac/seed.go`, Editor through `editorReadOnly`). On Community, the admin routes are for administrators.

The admin list also filters by `project_id` and `agent_type_id` (`spendAnomalyContributorFilters`); the owner routes don't. Both find anomalies with that contributor, so not those from before the dimensions existed. `project_id` also finds the anomalies of the Apps that are in the project now. A caller without a global read of Apps gets only these, since the project contributor is hidden from them.

Owners (portal, `/common`): an App's owner and the owners of its Team see and acknowledge the App's anomalies; a Team's owners (`group_owners`, Enterprise with a valid license) the Team's. Resolving and marking expected are for administrators. Team owners are set on the Team form (`GroupOwnersSection`) or by `owner_ids` on the Team's declarative apply, and must be members.

Settings and mutes take an `external_id` (`ExternalRefInput`). They have no `deleted_at`, so they are outside the external-ID registry and resolve it in their own handlers: the settings are one row (a PUT creates it or takes over a row without an `external_id`, another `external_id` is a 409, DELETE removes the row and the defaults apply); a mute PUT declares the whole mute, cannot change its scope and revives a cancelled mute, and DELETE cancels it.

## Admin UI and portal

- Admin: `ui/admin-frontend/src/admin/pages/SpendAnomalies.js` at `/admin/spend-anomalies` (nav after Analytics, shown with `feature_spend_anomalies` and `spend-anomalies:read`), tabs Anomalies, Mutes (`MutesTab`, `MuteDialog`) and Settings (`SettingsTab`) in `components/spend-anomalies/`. Filters, sort, page, tab and the open anomaly (`?anomaly=`) live in the URL (`anomalyFilters.js`); `/admin/spend-anomalies/:id`, the link in events and notifications, redirects to it (`AnomalyLinkRedirect`). The drawer (`AnomalyDrawer`) shows the figures, the hourly series (`AnomalyChart`, chart or table), contributors and driver, related scopes, budget, deep links and, with `spend-anomalies:write`, the actions (`ActionDialog`); App anomalies also offer Suspend App (`apps:publish`).
- Deep links (`spendAnomalyLinks`): analytics `/admin/dash?start_date&end_date[&app_id|llm_id]` (the dashboard's usage chart filters to the App or LLM), request logs `/admin/apps/:id` or `/admin/llms/:id` with `logs_from`/`logs_to` (RFC 3339, `logs_to` exclusive; the logs cover the window's whole UTC days and say so, `utils/logWindowParams.js`).
- Portal: `/portal/spend-anomalies` and `/portal/spend-anomalies/:id` (`MySpendAnomalies`, `MySpendAnomalyDetail`), shown with `feature_spend_anomalies`; status tabs, the same columns, figures, series and contributors, and Acknowledge with an optional note while open.

## Configuration

The `SPEND_ANOMALIES_*` environment variables (`config.SpendAnomaliesConfig`) are documented in [configuration.md](../docs/site/docs/configuration.md#spend-anomaly-detection): `SPEND_ANOMALIES_ENABLED` (default `true`), `SPEND_ANOMALIES_NOTIFICATIONS` (default `true`) and `SPEND_ANOMALIES_TEST_HARNESS` (default `false`, never in production).

## Metrics

The detector's metrics (`metrics/spend_anomaly.go`) are listed in [Observability.md](Observability.md#ai-studio-metrics). The `kind` label is the job: `roll`, `hourly`, `daily` or `early_signal`.

## Data model

Schema version 55 (`models.SchemaVersion`), additive (`MinReaderSchemaVersion` unchanged):

| Table | Holds |
|---|---|
| `spend_rollup_hours` | Hourly usage per scope, hour and currency |
| `spend_anomaly_exclusions` | Windows left out of baselines (`anomalous`, `expected`) |
| `spend_anomaly_state` | One row: roll cursor, backfill progress, watermarks, `enabled_since` |
| `spend_anomalies` | The anomalies |
| `spend_anomaly_outbox` | Events written with their anomaly, until published |
| `spend_anomaly_mutes` | Mutes |
| `spend_anomaly_settings` | One row: enabled, sensitivity, floor overrides |
| `group_owners` | Team owners (who may act on a Team's anomalies) |
