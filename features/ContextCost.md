# Context Cost, Screening Hits and Insights (Enterprise)

What the context of coding agent sessions cost, by category and tool, what filters flagged in it, and where fixed rules find waste. **Jira:** TAS-105. **User docs:** `docs/site/docs/coding-agent-context-cost.md`.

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
| API | `api/coding_session_ledger_handlers.go`, `ledger_totals_handlers.go`, `ledger_insights_handlers.go` |
| UI | `ui/admin-frontend/src/admin/pages/CodingSessionDetail.js`, `ContextCost.js`, `components/coding-agents/` |

## Attribution

- **Cost of a block:** the recorded cost of its call, divided by tokens and today's price relations (input, cache read, cache write, output). The parts add up to the recorded cost exactly. Without a price, the usual relations are used (`usualRates`).
- **Cache reads go to the start of the prompt,** in the vendor's order: tools, system prompt, messages. Writes follow, the rest is uncached.
- **Carried** is what content came to in the calls after the one that first sent it.
- **A tool result** is known by its place in its thread (the hash of all messages up to it), not by its content. The same content from two tool calls is two results. After a compaction, a result that was kept is a new one.
- **Turns** have the harness's ID. If it sends none, one starts with each call of the main thread that brings a new prompt (`studio-<call id>`).
- **Sub-agent sessions** have their own figures and are never included in those of the session that started them.

## Screening hits

A hit is what compliance events with the same filter, event type, action and tool result have in common.

- **Events of a session** are found by the request IDs of its chat records and, for blocked requests, of its proxy logs. The last 5,000 are read.
- **`request_id` is in every guardrail event.** A script has to write it to the metadata itself.
- **Tool calls:** a guardrail's event has `tool_refs`, the ledger's keyed hashes of the tool call IDs. No content is stored to make the join. If the ledger doesn't have the request, as when it was blocked, the hit goes to the nearest result with the same reference, or to none if several threads have one.
- **Needs `compliance` read** in addition to `analytics` read. Without it, `screening_hits` of a tool call is null.

## Insights

- **When:** with the session's rollup, from the same rows. Insights are written after the rollup, in a transaction of their own, so a failure never costs a rollup. They are final when the session is.
- **Deterministic:** the same rows give the same insights. A change to what a rule finds needs a new version of it.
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
3. The messages differ although the caller sent the same ones: `prefix_changed` by the gateway. It is claimed only if the stored hashes prove it.
4. Longer than the cache's lifetime since its last use: `expired`, or `probably_expired` if the call had no marker with a lifetime.
5. Else there is no insight. A changed credential behind a provider leaves no trace in the ledger.

A call after a compaction is a new prompt and not a miss.

`vendorRun` in `mcptools.go`: servers the vendor connects to by itself (`mcp`, `mcp_toolset`) are left out, because it isn't known whether their tools were called.

## API

| Route | Permission |
|---|---|
| `GET /analytics/coding-sessions/{id}/breakdown`, `/turns`, `/calls/{call_id}/breakdown`, `/tool-calls`, `/insights` | `analytics` read |
| `GET /analytics/coding-sessions/{id}/screening-hits` | `analytics` and `compliance` read |
| `GET /analytics/ledger`, `/analytics/insights` | `analytics` read |

- Every answer with figures says how many calls were covered.
- Amounts are per currency and never added up.
- Figures can be filtered by user, but there are none by user.
- The Community Edition answers 402.
