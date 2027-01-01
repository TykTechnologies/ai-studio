# Agent Traces and Coding Sessions

AI Studio shows the work of coding agents on two pages of the **Agents** menu. **Coding sessions** shows what the work cost and whose it was. **Agent traces** shows what happened, step by step. If you have access to both, each page links to the other.

## Which page to use

| Question | Page |
|---|---|
| What did this session, person, agent type or repository cost? | [Coding sessions](./coding-agents.md#coding-sessions) |
| Which agent version made the calls, and do you accept it? | Coding sessions |
| What was the context made of, and where was money wasted? | Coding sessions ([Enterprise](./coding-agent-context-cost.md)) |
| Why did the agent do that? Which tool failed, and what happened next? | [Agent traces](./agent-tracing.md#reading-traces) |
| Which provider attempt answered, and what did a guardrail or filter do? | Agent traces |
| What did the prompt and the answer say? | Agent traces, if [content capture](./agent-tracing.md#content-capture) was on for the call |
| What did an agent do that sends no session ID? | Agent traces |

## How they differ

| | Coding sessions | Agent traces |
|---|---|---|
| **Edition** | Community and Enterprise | Enterprise |
| **Switched on** | Always | [With `AGENT_TRACING_ENABLED`](./agent-tracing.md#turning-it-on), off by default |
| **Content** | Never | Off by default |
| **Context cost** | With the [context ledger](./context-ledger.md) (Enterprise, off by default, calls through Microgateways only) | – |
| **Permission** | `analytics` read | `traces` read, and `trace-content` read for content |
| **People** | Named, when the call's user is known | Shown as pseudonyms without `trace-content` read. AI Studio users, such as the App owner, are named |
| **What is one session** | The calls with one session ID, in one App and for one user | The calls with one session ID in one App. Calls without an ID are grouped by credential |
| **Which session ID counts** | The agent's own, then `X-Tyk-Session-Id` | `X-Tyk-Session-Id`, then the agent's own |
| **Kept for** | As long as the usage records | 30 days, content 7 days, unless you change it |

## Go from one to the other

You need both `analytics` read and `traces` read, and the Enterprise Edition with tracing on. Without them you see no links.

**From a coding session:**

- **Agent trace** in the overview has **Open trace**. If the calls are in several traces, it lists the latest ones.
- The **Trace** column has **Open trace** for each call, which opens the trace at that step.

**From an agent trace:**

- **Open coding session** at the top opens the session, or a list if there are several.
- **Open coding session** in the details of a model call opens the session at that call. If the gateway tried several providers, it opens the last attempt.

A trace has no link if none of its calls belong to a coding session. That is normal for calls without a session ID. Coding sessions lists every client that sends one, not only coding agents.

You can share a link to a step: the address of a trace takes `?span=` with the step's ID, 16 lowercase hexadecimal digits. This also works in sessions with more than 5,000 steps. If it doesn't open the step, the page says why:

| Message | What it means |
|---|---|
| **The link to a step in this session is not valid.** | The ID is malformed |
| **The linked step is not in this session, or it has expired.** | The step was deleted, or it is part of another session |
| **Could not look up the linked step. Reload the page to try again.** | The request failed |

### When a trace is missing

The **Trace** column says why a call has no link:

| Shown | Meaning | API |
|---|---|---|
| **Not traced** | Agent tracing did not record the call, for example because it was off at the time | `not_traced` |
| **No longer kept** | The call is older than traces are kept | `expired` |
| **Not found** | No trace was found. A recent call can take a minute to appear. Otherwise the trace may have been erased, or left out by [sampling](./agent-tracing.md#retention-sampling-and-purge) | `unavailable` |

The overview gives a reason for the whole session in the same way. **Agent tracing is off** (`tracing_off`) means that it is off now, whatever it was when the calls were made. The calls then have no **Trace** column.

Some calls can't be linked:

- **Calls from before the upgrade to 2.4** have no coding session, so their traces link to nothing.
- **Calls through a Microgateway older than 2.4** can have a trace, but no coding session. Upgrade the Microgateway to get one for later calls.
- **Calls whose usage records were deleted** because they reached the end of their retention.

## Why the two can show different things

Calls are matched one by one, not by session ID. So one coding session can have several traces, and one trace several coding sessions.

| Difference | Reason |
|---|---|
| **The trace appears later** | A call is added to its trace after 30 seconds or more. Microgateways send their traces every 10 seconds |
| **Fewer tokens in the trace** | Coding sessions includes tokens read from and written to the prompt cache in the total. The trace header doesn't. For the same session, Coding sessions showed 196,620 and the trace 5,589 |
| **Several people in one trace** | Coding sessions keeps users apart. A trace doesn't, if they use the same App and session ID |
| **OpenCode sub-agents** | Each has a coding session of its own, but is part of the main session's trace |
| **OpenCode turns** | Coding sessions has none. In a trace, each trace ID that OpenCode sends is a turn, so there can be more turns than prompts: 2 prompts with one background sub-agent gave 4 |
| **Codex sub-agents** | Coding sessions marks their calls as **Sub-agent**, in the turn of the user's prompt. The trace shows them under the main agent, in a turn of their own |
| **Codex's name** | `codex` in Coding sessions, `codex_cli` in traces |
| **GitHub Copilot and Goose** | By default, only Coding sessions reads their own session IDs (`X-Client-Session-Id` and `Agent-Session-Id`) |
| **Claude Code turns** | Nearly the same as **Turns** under [Context cost](./coding-agent-context-cost.md#look-at-a-session), with [a few exceptions](./agent-tracing.md#turns-of-claude-code). In the list of calls, compaction and side requests have no turn |

## Privacy

**Pseudonyms in traces don't hide people from everyone who can read traces.** Without `trace-content` read, a trace shows end users, the users that agents acted for and external session IDs as pseudonyms. These permissions are enough to find out who is behind one:

| Permissions | How |
|---|---|
| `traces` and `analytics` read | The links connect a trace to a coding session, which names the user |
| `traces` and `proxy-logs` read | A proxy log has the ID of its trace step. It names the user, or the user the agent acted for |
| `traces` read alone | Someone who already knows a person's ID, email address or session ID can filter by it, and so find that person's sessions and pseudonym |

The built-in roles Viewer, Editor and Auditor have both `traces` and `analytics` read, and Auditor has `proxy-logs` read too. A role of your own without `analytics` and `proxy-logs` read closes the first two ways, but not the third. Anything else that shows a user next to a call's request ID or session ID can also connect the two.

**Erasing a trace doesn't erase the coding session.** If you [erase a session or an end user](./agent-tracing.md#erasing-one-end-user) in Agent traces, these stay: coding sessions, usage records, proxy logs (without their bodies), the context ledger, tool decisions and compliance events.

Usage records and proxy logs also keep the call's IDs next to the user: step, request and session, and on a proxy log the trace. With one of them, a call that was already [exported over OpenTelemetry](./agent-tracing.md#opentelemetry-export) can still be matched to the person. That also shows which pseudonym in `user.id` is theirs, and so their other exported calls. If you export traces, delete the person's data in your tracing backend too.

## API

All of these need both `analytics` read and `traces` read, except the calls of a session, which need `analytics` read and leave out the trace fields without `traces` read.

| Request | Returns |
|---|---|
| `GET /api/v1/analytics/coding-sessions/{id}/traces` | The traces of a coding session, latest first, or why there are none |
| `GET /api/v1/analytics/coding-sessions/{id}/calls` | The calls, each with `trace_session_id` and `trace_span_id`, or `trace_missing_reason` |
| `GET /api/v1/agent-tracing/sessions/{id}/coding-sessions` | The coding sessions of a trace |
| `GET /api/v1/agent-tracing/spans/{span_id}/coding-calls?app_id=` | The usage records of a model call in a trace |

To match other systems with a trace, use the [request ID and trace ID](./proxy.md#request-ids).
