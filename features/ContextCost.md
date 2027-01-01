# Context Cost, Screening Hits, Insights and What-if (Enterprise)

What the context of coding agent sessions cost, by category and tool, what filters flagged in it, where fixed rules find waste, and what the same calls would have cost with something changed. **Jira:** TAS-105, TAS-106. **User docs:** `docs/site/docs/coding-agent-context-cost.md`.

Everything here is computed from the [context ledger](ContextLedger.md), without content. Coverage, retention, rollups and their limits are described there.

## Parts

| Part | Where |
|---|---|
| Dividing a call's tokens and cost | `pkg/contextledger/split.go`, `divide` in `services/ledger/rollup.go` |
| Sessions, turns, calls, tool results | `services/ledger/attribution.go` |
| Totals of a period | `services/ledger/totals.go` |
| Screening hits | `services/ledger/hits.go`; tool references in `scripting/filter_runner.go`, `proxy/stream_toolcalls.go` |
| Insights: engine and first two rules | `services/ledger/insights.go` |
| Insights: cache, MCP and model rules | `services/ledger/insight_rules.go`, `mcptools.go` |
| What-if: engine and levers | `services/ledger/whatif.go`, `whatif_levers.go` |
| What-if: saved runs and their job | `services/ledger/whatif_runs.go` |
| API | `api/coding_session_ledger_handlers.go`, `ledger_totals_handlers.go`, `ledger_insights_handlers.go`, `whatif_handlers.go` |
| UI | `ui/admin-frontend/src/admin/pages/CodingSessionDetail.js`, `ContextCost.js`, `WhatIfRuns.js`, `WhatIfRun.js`, `components/coding-agents/`, `components/what-if/` |

## Attribution

- **Cost of a block:** the recorded cost of its call, divided by tokens and today's price relations (input, cache read, cache write, output). The parts add up to the recorded cost exactly. Without a price, the usual relations are used (`usualRates`).
- **Cache reads go to the start of the prompt,** in the vendor's order: tools, system prompt, messages. Writes follow, the rest is uncached.
- **Carried** is what content came to in the calls after the one that first sent it.
- **A tool result** is known by its place in its thread (the hash of all messages up to it), not by its content. The same content from two tool calls is two results. After a compaction, a result that was kept is a new one.
- **The step of an agent trace** shows the same rows for its tool call, without `screening_hits` (`ledger.ReadToolCall`): see [AgentTracing.md](AgentTracing.md#read-export-ui).
- **Turns** have the harness's ID. If it sends none, one starts with each call of the main thread that brings a new prompt (`studio-<call id>`).
- **Sub-agent sessions** have their own figures and are never included in those of the session that started them.

## Screening hits

A hit is what compliance events with the same filter, event type, action and tool result have in common.

- **Events of a session** are found by the request IDs of its chat records and, for blocked requests, of its proxy logs. The last 5,000 are read.
- **`request_id` is in every guardrail event.** A script has to write it to the metadata itself.
- **Several things in one event:** a guardrail writes one event per detector and action, with the `kinds` of what it found. The event counts for the hit of each tool call in `tool_refs` and, if `kinds` has anything but `tool_call` and `tool_result`, for the hit without a tool call. An event without `tool_refs` always counts for that one, for example one of a script filter. One with `tool_refs` but no `kinds` (`guardrail.unredactable`, `guardrail.error`) counts only for the tool calls.
- **UI:** `SessionScreeningHits.js` links a hit to the call that first sent the result, as insights do, if that call is known.
- **Tool calls:** a guardrail's event has `tool_refs`, the ledger's keyed hashes of the tool call IDs. No content is stored to make the join. If the ledger doesn't have the request, as when it was blocked, the hit goes to the nearest result with the same reference, or to none if several threads have one.
- **Needs `compliance` read** in addition to `analytics` read. Without it, `screening_hits` of a tool call is null.

## Insights

- **When:** with the session's rollup, from the same rows. Insights are written after the rollup, in a transaction of their own, so a failure never costs a rollup. They are final when the session is.
- **Deterministic:** the same rows give the same insights. A change to what a rule finds needs a new version of it. `cache_miss` has version 2, the others 1.
- **Bounds:** 50 insights per rule and session, those that waste most; 20 calls named as evidence, with the total in `calls`; 10 seconds per rule and session.
- **A rule that fails or takes too long** leaves its own insights out. It is logged and counted in `aistudio_ledger_rule_failures_total` (`rule`, `reason`); a failed write has the rule `all` and the reason `store`.
- **Kept** until 13 months after their last call.
- **UI:** the **Insights** tab of a session (`SessionInsights.js`) and the last section of the context cost page (`InsightsSection.js`), both with `InsightTable.js`. It shows any rule and detail the server sends, so a new rule needs no UI change. Its calls link to `/admin/coding-sessions/{id}?call={call_id}`, which opens the call's breakdown.
- **No setting:** the thresholds are constants, and an insight can't be dismissed.

| Rule | Threshold | Waste |
|---|---|---|
| `resent_tool_result` | 5,000 tokens, 10 later calls | Tokens and cost in the later calls |
| `tool_call_loop` | 3 times in a turn, with no new step in between | The calls that asked again, each counted once |
| `cache_miss` | 2,000 tokens | Missed tokens, and their cost above a cache read |
| `mcp_tool_definitions` | 5 calls, and 10,000 tokens of a call or 2,000 of tools never called | Definitions of tools never called |
| `top_model_small_turns` | 3 turns under 1,000 tokens in and 300 out, and a model at a third of the price | None claimed |

### How a cache miss gets its cause

The rule compares a call with the one whose messages it continues, and with the last call that used the same cache:

1. Another provider, vendor or model: `other_model`.
2. The hash of the tools and system prompt, of the settings or of the prompt cache key differs: `prefix_changed`. If the request was already different when the gateway received it, the harness caused it, else the gateway.
3. The messages differ although the caller sent the same ones: `prefix_changed` by the gateway. It is claimed only if the stored hashes prove it, for one of the last 4 calls to the same cache. The ledger has one chain hash of the messages as received. The rule continues that of the earlier call with the fingerprints of the messages added since, using the ledger's key, and compares the result with that of the later call. If the gateway changed the added messages too, their received fingerprints are not known and nothing is claimed.
4. Longer than the cache's lifetime since its last use: `expired`, or `probably_expired` if the call had no marker with a lifetime.
5. Else there is no insight. A changed credential behind a provider leaves no trace in the ledger.

A call after a compaction is a new prompt and not a miss.

`vendorRun` in `mcptools.go`: servers the vendor connects to by itself (`mcp`, `mcp_toolset`) are left out, because it isn't known whether their tools were called.

## What-if

A run recalculates recorded calls from the database alone. A test runs the engine with the network refused.

- **Scope:** up to 20 sessions, or up to 90 whole UTC days, optionally of one project or agent type. One currency per run, the one with the most covered calls. What is left out is in `left_out`, with the reason.
- **Levers are independent.** Each has its own `baseline` and `projected`, as one that needs raw rows can cover fewer calls than the run. Savings must not be added up.
- **Limits:** 1 to 10 levers, and 255 characters for a text parameter.
- **`skipped`** says why a lever has no figures. It must never look like a saving of 0.
- **Prices:** `whatif_results.prices` has the model prices that costs were divided or calculated with, as they were then. Only the answer for one run returns them (`prices`), and only to callers who also have `model-prices` read, the run's own user included. For others `prices` is empty, and `prices_withheld` is true if the run has any. The list leaves them empty. The rows are as stored: a cache price of 0 was not set, and `model_routing` uses the input price instead.
- **Levels** (`level`; the result page has them in words): `rollup` works for sessions and periods, `ledger` needs raw rows and so sessions, `payload` needs request bodies.

| Lever | Level | How |
|---|---|---|
| `unused_mcp_tools` | `rollup`, `ledger` if all sessions have their raw rows | Without definitions of servers (`rollup`) or tools (`ledger`) that no call in the scope used. `no_mcp_tools` if there were none |
| `truncate_tool_results` | `ledger` | A cut result costs in proportion to what is left of it, in every call |
| `cache_lifetime` | `ledger` | All cache writes get the price of the chosen lifetime. Per thread, model and provider, after a pause of 5 to 60 minutes: with 60, what a call shares with its parent is read, if the last write had a part for 5 minutes. With 5, everything is written again, if the thread had written for an hour |
| `model_routing` | `rollup` | List price of the other model for the same tokens. If that model has its own price for 1-hour cache writes, their number comes from the rollups (`cache_write_1h_tokens`, since schema 98). Where that is NULL, it comes from the scope's `llm_chat_records` with a session. It is `cache_split` if those records have fewer tokens written to the cache than the covered calls, or if they have more and only a part is for 1 hour. No covered call of the model is `model_not_used`. `quality_unknown` is set. A price that gives a cost of 0 is `no_price` |
| `budget` | `rollup`, periods only | The day on which the budget is reached counts in proportion to its cost |
| `compression` | `payload` | Always skipped with `not_available` |

**The job** (`StartWhatIf`) runs on the leading replica, one run at a time, oldest first. A run that was interrupted starts again.

- At most 15 minutes for a run. One that isn't done an hour after it was asked for fails.
- A user has one unfinished run at a time (409).
- Runs are kept until they are deleted.

**Who sees a run:** its user, and once it is shared everybody with `analytics` read. That permission always covers all Apps, so a shared run shows nobody more than the other analytics do. Only its user can change it. A full administrator can also delete a shared one.

**The summary lags.** The run's baseline comes from the rollups, those of levers with the level `ledger` from raw rows. Right after a call, the levers can have more calls than the run.

## API

| Route | Permission |
|---|---|
| `GET /analytics/coding-sessions/{id}/breakdown`, `/turns`, `/calls/{call_id}/breakdown`, `/tool-calls`, `/insights` | `analytics` read |
| `GET /analytics/coding-sessions/{id}/screening-hits` | `analytics` and `compliance` read |
| `GET /analytics/ledger`, `/analytics/insights` | `analytics` read |
| `GET`, `POST /analytics/what-if`; `GET`, `PATCH`, `DELETE /analytics/what-if/{id}` | `analytics` read |

- Every answer with figures says how many calls were covered.
- Amounts are per currency and never added up.
- Figures can be filtered by user, but there are none by user.
- The Community Edition answers 402.
