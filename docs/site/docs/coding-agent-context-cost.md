# Context Cost and Insights for Coding Agents (Enterprise)

A coding agent sends its whole context with every call: system prompt, tool definitions, files, command output and all earlier messages. This page shows how to see what that context was made of, what each part cost, and where money was probably wasted.

You can answer questions such as:

- Which part of a session cost most?
- What did one large tool result cost, including all the later calls that sent it again?
- Which tool results did a guardrail flag?
- Which categories and tools cost most, for each agent type, in the last month?

## What you need

- The [context ledger](./context-ledger.md) switched on. It records only calls through hub-managed Microgateways.
- The `analytics` read permission. Screening hits need `compliance` read as well.

The ledger stores no prompts, answers or tool output, so these pages don't show any.

## Look at a session

Open **Coding agents → Coding sessions** and choose a session. The Enterprise Edition has these tabs:

| Tab | Shows |
|---|---|
| **Calls** | Every call. Choose its cost to see what the context of that call was made of |
| **Context cost** | The session by category, or by category and tool with **Show tools**. Below it are the session's turns |
| **Tool calls** | Every tool result the model got, those that cost most first |
| **Screening hits** | What filters and guardrails flagged in the session |
| **Insights** | Where money was [probably wasted](#insights) in the session |

**Calls** also lists the calls of the sub-agent sessions that the session started, with a link to each session. The other tabs leave them out, so open those sessions separately. The **Totals** above the tabs include them, so the numbers can differ.

### Read the tables

| Column | Meaning |
|---|---|
| **New content** | Size of the content, counted once |
| **Input tokens** | Tokens of that content in all calls that sent it |
| **From cache** | The part of the input tokens that the vendor read from its prompt cache |
| **Output tokens** | Tokens the model wrote |
| **Cost** | Cost of all of it, in every call |
| **Of that, sent again** | The part of the cost from calls after the first one that had the content |
| **Share** | Part of all costs in the same currency |

- **`~` marks numbers that are partly estimated.** A vendor reports tokens for a call, not for each part of its context. See [How exact the figures are](./context-ledger.md#how-exact-the-figures-are).
- **Classified by** is only in the table of a single call. It says how the content got its category: by a rule, by the [classifier model](./context-ledger-taxonomies.md) with its confidence, or with an earlier answer of that model (**Reused answer**). It also names the taxonomy version.
- **Compare covered calls with all calls.** A call the ledger doesn't cover is counted, but what its context was made of is not known. Its cost is missing from the tables, and the page says so. See [Coverage](./context-ledger.md#coverage).
- **Don't add up currencies.** Each has its own row and its own shares.

### How the cost is divided

AI Studio divides the recorded cost of each call among the parts of its context, so the parts add up to the cost of the call:

- Every part counts with the price of its tokens: read from the cache, written to the cache, uncached, or output.
- A vendor's cache always holds the start of a prompt. So the tokens read from it belong to the first parts of the context: tool definitions, then the system prompt, then the oldest messages.
- The [model prices](./model-prices.md) of today decide only how the cost is divided, not how high it is. For a model without a price, AI Studio uses the usual ratio between these prices.

### Turns

A turn is a user's prompt and the calls that followed. Claude Code reports turns only with its [hint headers](./coding-agents.md#turn-on-claude-code-s-hint-headers). If an agent reports none, AI Studio starts a turn at each call that brings a new prompt.

## What a tool call really costs

A tool result is paid for more than once. The agent sends it to the model, and then again with every later call, until a compaction or the end of the session. The **Tool calls** tab shows both parts:

| Column | Meaning |
|---|---|
| **Result**, **Tokens** | Size of the result |
| **First cost** | Its cost in the call that first sent it |
| **Sent again** | How many later calls sent it again |
| **Cost of that** | What it cost in those calls |
| **Flagged** | How many [screening hits](#screening-hits) it has, if you may read compliance events |

**A cheap first call can hide an expensive result.** A large file that is read early in a long session can cost more in the later calls than when it was read, although the prompt cache makes each of them cheaper.

- **First cost: Not known** means that the ledger doesn't cover the call that first sent the result.
- **Tool** is the name the client sent. If the client didn't say, it is **Unknown**.
- The cost is that of the result. What the model wrote to call the tool is in the category *Tool calls*.

## Screening hits

The **Screening hits** tab lists what [filters](./filters.md) and [guardrails](./guardrails.md) flagged in the session, latest first. **View event** opens the [compliance event](./compliance-events.md).

- **One finding is one hit.** The agent sends its whole context every time, so a guardrail flags the same result again in each later request. **Requests** says in how many.
- **For a tool result, the hit names the tool** and when the result was sent. The **Tool calls** tab then shows it as flagged.
- **Blocked requests are included,** although the model never got them.
- **Script filters:** an event is listed only if the script copies `input.context.request_id` to the event's metadata, as `request_id`. Guardrails always do.
- **In a session with more than 5,000 events,** the oldest are left out. The page says so.

## Context cost of all agents

**Coding agents → Context cost** shows a whole period, by agent type, category and tool. You can filter by agent type, project, team, App and user. You see only the filters whose lists you may read.

- Days are UTC days.
- The tools of an MCP server are one row. At most 200 tools are named, those that cost most. The rest is `(other tools)`. The same limit applies to each session and each day, so `(other tools)` can include a tool that is also named.
- An agent type without a covered call has the cost **Not known**, not 0.
- **There is no comparison of users.** You can filter by a user, but not group by users.

## Insights

After each change to a session, AI Studio applies fixed rules to it that look for waste. The same calls always give the same insights. No model is asked, and no content is needed.

| Rule | Finds | Estimated waste |
|---|---|---|
| **Resent tool result** | A tool result of 5,000 tokens or more that 10 or more later calls sent again | What it came to in those later calls |
| **Tool call loop** | The same tool call with the same result, 3 times or more in one turn, with nothing new in between | The calls that asked for it again |
| **Cache miss** | Calls that read at least 2,000 tokens less from the vendor's prompt cache than they could have | What the missed tokens cost above the price of a cache read |
| **Mcp tool definitions** | An MCP server whose tool definitions went with 5 or more calls, and took 10,000 tokens or more of a call, or 2,000 or more for tools that were never called | The definitions of the tools that were never called |
| **Top model small turns** | 3 or more turns with a short question (under 1,000 tokens), a short answer (under 300) and no tool, by a model for which the vendor has one at a third of the price or less | None. **Details** shows what the turns cost |

The limits are fixed.

### Find insights

- **For one session,** open its **Insights** tab. Those that waste most come first.
- **For all agents,** go to **Insights** at the end of **Coding agents → Context cost**. The first table has the totals of each rule. Choose a rule to list only its insights, and **Show every rule** to go back. The second table lists the insights, latest first, with a link to the session. The period and filters of the page apply. An insight belongs to the day of its last call.

| Column | Meaning |
|---|---|
| **Rule** | The rule and its version. The version changes when the rule finds something else than before |
| **Details** | What the rule found, for example the tool, the MCP server or the cause |
| **Calls** | The first 20 calls it is about, and how many there are. Choose one to see what its context was made of |
| **Wasted tokens**, **Wasted cost** | The estimated waste. **–** means that the rule claims none. **Not known** means that the calls have no cost, or costs in more than one currency |

### What to do about an insight

| Rule | Try this |
|---|---|
| **Resent tool result** | Let the agent read parts of a file, or filter command output. Compact the session, or start a new one for a new task |
| **Tool call loop** | Look at the calls. The agent may be stuck on an error, or it polls something that takes long |
| **Cache miss** | See [Why the cache was missed](#why-the-cache-was-missed) |
| **Mcp tool definitions** | Remove MCP servers that the project doesn't use, for example with a [policy](./coding-agent-policies.md) |
| **Top model small turns** | Consider a cheaper model for short questions |

### Read insights with care

- **All waste figures are estimates.** They are not a promise of what you would save.
- **Don't add up different rules.** Two rules can count the same tokens. A large result in a loop is in both.
- **Polling looks like a loop.** A tool that answers "still running" three times in a turn counts as one. An edit between two builds does not make a loop.
- **Top model small turns is not a saving.** Whether the cheaper model answers as well is not known.
- **Only covered calls are looked at.** No insight doesn't mean no waste.

### Why the cache was missed

**Details** names the cause:

| Cause | Meaning |
|---|---|
| **prefix changed** | A part of the request changed that the cache depends on. **Changed** names it: *tools or system*, *settings*, *prompt cache key* or *messages*. **Caused by** says whether the agent (*harness*) or the *gateway* changed it, for example with a filter |
| **other model** | The session went on with another model, provider or vendor |
| **expired** | The pause was longer than the lifetime the agent asked for, 5 minutes by default for Anthropic models |
| **probably expired** | The pause was longer than 10 minutes, and the vendor names no lifetime |

**A miss without one of these causes is not listed.** Vendors sometimes miss their cache for no visible reason. AI Studio also can't see that the API key behind a model provider changed, which empties the cache too.

## API

All of these need `analytics` read. `{id}` is the session's `id` from [the list of sessions](./coding-agents.md#coding-sessions), not its `session_id`.

| Request | Returns |
|---|---|
| `GET /api/v1/analytics/coding-sessions/{id}/breakdown` | A session by category and tool |
| `GET /api/v1/analytics/coding-sessions/{id}/turns` | Its turns, by category |
| `GET /api/v1/analytics/coding-sessions/{id}/calls/{call_id}/breakdown` | One call. `classified_by` of a row has the source (`rule`, `model` or `cache` for a reused answer), the taxonomy version and the model's lowest and highest confidence |
| `GET /api/v1/analytics/coding-sessions/{id}/tool-calls` | Its tool results |
| `GET /api/v1/analytics/coding-sessions/{id}/screening-hits` | Its screening hits. Needs `compliance` read as well |
| `GET /api/v1/analytics/coding-sessions/{id}/insights` | Its insights |
| `GET /api/v1/analytics/ledger` | A period by `group_by`: `agent_type`, `category` or `tool` |
| `GET /api/v1/analytics/insights` | The insights of a period, with totals for each rule |

```
GET /api/v1/analytics/ledger?start_date=2026-12-01&end_date=2026-12-31&group_by=category&project_id=7
GET /api/v1/analytics/insights?start_date=2026-12-01&end_date=2026-12-31&rule=cache_miss
```

Both also filter by `agent_type_id`, `app_id`, `project_id`, `team_id` and `user_id`. For the last three, `0` means none.

The values of `rule` are `resent_tool_result`, `tool_call_loop`, `cache_miss`, `mcp_tool_definitions` and `top_model_small_turns`.

- **`calls` and `covered_calls`** are in every answer about a session, a turn or a period, except screening hits.
- **503 with `Retry-After`:** the breakdown of a call, tool calls and screening hits are calculated when you ask, for two sessions at a time. Try again after some seconds.

## How long you can look back

| What | Kept for |
|---|---|
| Single calls and tool calls, and the tool call of a screening hit | The [retention of the detailed records](./context-ledger.md#what-is-stored), 7 days by default, 3 at most with SQLite |
| Turns | 90 days |
| Sessions and their insights | 13 months |
| Context cost of all agents | 25 months |

- **New calls appear after a few minutes** in the session's context cost, its insights and the page for all agents.
- **When the first detailed records of a session expire,** its context cost and insights no longer change, and its calls and tool calls can't be looked up any more. This also applies to a session that is still running.

## See also

- [Context Ledger](./context-ledger.md): switch it on, disk space, privacy, how exact it is
- [Taxonomies and Classifier Model](./context-ledger-taxonomies.md): your own categories
- [Coding Agents](./coding-agents.md): recognised agents and sessions
- [Compliance Events](./compliance-events.md)
