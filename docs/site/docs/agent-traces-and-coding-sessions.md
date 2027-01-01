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
| Which policy, version rules and spend cap applied? | [Both](#the-rules-a-session-ran-under) |
| Did the agent get a changed tool, or an instruction file that hides text? | [Integrity alerts](./coding-agent-integrity-alerts.md), linked with [Agent traces](#integrity-alerts-in-a-trace) |
| What did the tool rules decide, and where in the session? | Agent traces ([Tool decisions](#tool-decisions-in-a-trace)) |

## How they differ

| | Coding sessions | Agent traces |
|---|---|---|
| **Edition** | Community and Enterprise | Enterprise |
| **Switched on** | Always | [With `AGENT_TRACING_ENABLED`](./agent-tracing.md#turning-it-on), off by default |
| **Content** | Never | Off by default |
| **Context cost** | With the [context ledger](./context-ledger.md) (Enterprise, off by default, calls through Microgateways only) | From the same ledger, [for single tool steps](#context-cost-of-a-tool-step) |
| **Permission** | `analytics` read | `traces` read, and `trace-content` read for content |
| **People** | Named, when the call's user is known | Shown as pseudonyms without `trace-content` read. AI Studio users, such as the App owner, are named |
| **What is one session** | The calls with one session ID, in one App and for one user | The calls with one session ID in one App. Calls without an ID are grouped by credential |
| **Which session ID counts** | The agent's own, then `X-Tyk-Session-Id` | `X-Tyk-Session-Id`, then the agent's own |
| **Kept for** | No limit by default. A full administrator can have old usage records deleted. The session stays in the list, but its figures then lack those calls | 30 days, content 7 days, unless you change it |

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

## The rules a session ran under

The overview of a coding session shows which rules applied to it. The header of an agent trace shows the same facts if the trace has exactly one coding session and you have `analytics` read. A trace with several coding sessions shows only their list, because their rules can differ.

| Fact | Shows |
|---|---|
| **Coding agent** | The agent type and version, and whether the type is verified. It is marked **Version too old** or **Version blocked** if a call came from a version you [don't accept](./coding-agents.md#version-rules), and **Not expected by the project** or **No agent type** if the project [expects other agent types](./projects-admin.md#expected-agent-types) |
| **Policy** | The [managed policies](./coding-agent-policies.md) that the calls named, with their version and whether that was verified. **Calls that named none** says how many calls came without one |
| **Repository** | The repositories that the client named. They are always marked as declared, because nobody checks them |
| **Session cap** (Enterprise) | The spend cap of the session, and how much of it was used |

- **Sub-agent sessions are included** in the marks, policies and repositories, as in the session's usage. Whether the agent type is verified is about the session's own calls only.
- **At most 5 policies and 5 repositories are listed.** **And others** says that there are more.
- **–** means that nothing is known, for example because the calls were deleted at the end of their retention.

### The session cap

A [session cap](./coding-agent-session-caps.md) limits what one coding session can spend. It is set on a project or on an agent type, and there can be a stricter one for autonomous sessions, which run without a person. The page shows the lowest cap that applies to the session, with **For autonomous sessions** if it is that one. [Each cap acts on its own](./coding-agent-session-caps.md#if-several-caps-apply), so a higher one can matter too.

To see the cap, you need to be allowed to read the settings it can come from:

- for a session in a project, `projects` read, for the whole installation or in the project's Workspace. Leads and Coordinators of the project see it too;
- for a session with an agent type, `agent-types` read.

Without them, the page says which permission is missing. It says so whether or not there is a cap.

**Read the amount with care:**

- **It is the cap that is set now,** not the one from the time of the calls.
- **Only Microgateways enforce it, each by its own count.** That count can be lower than the amount shown. AI Studio's own gateway doesn't enforce it.
- **A session without a known user has no cap,** for example one that uses only an App key. The page then shows none.
- **A sub-agent's session can be refused because of a session above it** that has reached its cap. The sub-agent's own page doesn't show that.
- **After an App moves to another project,** a session that goes on still shows the cap of the project it started in. Microgateways use the cap of the App's current project.
- **Once retention may have deleted calls of the session,** the amount used is no longer known, and the page says so.

## Context cost of a tool step

An agent sends the result of a tool to the model again with every later call, until a compaction or the end of the session. So a result can cost more later than in the call that first sent it. The details of a tool step show both under **Context cost**. The figures are those of the [Tool calls](./coding-agent-context-cost.md#what-a-tool-call-really-costs) tab of the coding session.

You need `analytics` read as well as `traces` read. Without it, the section is not there.

If the result came again in another place, for example after a compaction, there is a table for each time it was first sent.

If there are no figures, the page says why:

| Reason | What it means | API |
|---|---|---|
| **The step has no tool call ID** | Its result can't be found in the ledger | `no_tool_call_id` |
| **No coding session was found** | The model call that asked for the tool belongs to none | `no_coding_session` |
| **The context ledger is switched off** | It is off now, and has none of the session's calls | `ledger_off` |
| **The ledger covers none of the session's calls** | For example because they didn't go through a Microgateway | `not_covered` |
| **The details were deleted** | They are kept for 7 days by default, and for at most 3 days on SQLite. See [What is stored](./context-ledger.md#what-is-stored) | `expired` |
| **None of the covered calls has the result** | The agent never sent it to the model, or sent it in a call that the ledger doesn't cover | `no_result` |

Reading the ledger takes the server some work, so it does only a few of these requests at once. If it is busy, the page says so and has **Try again**.

## Tool decisions in a trace

A trace can show where your [tool rules](./coding-agent-tool-rules.md) denied a tool call or made the agent ask, and where a log-only rule would have. You need `tool-decisions` read as well as `traces` read.

**Writing tool rules is not enough to see decisions here.** The `tyk-ai` hook makes them, so they appear only once it runs on the developer's machine. Without it, a trace shows none. See [Tool Rules on Developers' Machines](./coding-agent-tool-rules-machines.md).

**The developer also has to sign in with `tyk-ai`.** The hook sends decisions to AI Studio only after [`tyk-ai login`](./coding-agent-tool-rules-machines.md#set-it-up), or `tyk-ai setup`, which signs in too. The agent's own sign-in, such as `/login` in Claude Code, doesn't count for this.

**For the complete list, use [Agents > Tool decisions](./coding-agent-tool-rules.md#the-decision-log).** It has every decision that AI Studio received, for [as long as decisions are kept](./coding-agent-tool-rules.md#how-long-decisions-are-kept). A trace shows only those that can be matched with it. That it shows none doesn't mean that nothing was decided.

**Tool rule decisions**, above the transcript and the timeline, counts them, and **Show** lists them. Calls that were allowed or that no rule matched are only in **Tool decisions**, not in the trace.

Three limits apply:

- **500 decisions:** at most the latest 500 are listed. In the API, `has_more` says that there were more.
- **100 coding sessions:** AI Studio searches only the newest 100 coding sessions of a trace. Nothing in the trace says that it has more, and `has_more` doesn't either.
- **24 hours:** decisions from more than 24 hours before the trace's coding sessions began are left out.

AI Studio places each decision as exactly as the IDs from the agent allow. The transcript and the timeline show it there, and the details of a step show its decisions:

| Placed at | When | API |
|---|---|---|
| **The step** | The decision and a tool step have the same tool call ID | `step` |
| **The turn** | They have the same turn, but no tool call ID in common. A call that was denied may have no step, because the tool never ran | `turn` |
| **The session** | Only the coding session is the same. The step can also be in another trace of that coding session | `session` |

AI Studio never guesses by time. What to expect:

| Agent | Placed at |
|---|---|
| **Claude Code** | The step or the turn. The turn needs Claude Code's [hint headers](./coding-agents.md#turn-on-claude-code-s-hint-headers). A policy switches them on only if it sets `hints` in its `headers` section. Without them, it is the step or the session, and the trace can show [more turns than prompts](./agent-tracing.md#turns-of-claude-code). Decisions around a compaction that the user starts with `/compact` are placed at the session |
| **Codex**, also its sub-agents | The turn. Codex gives its tool calls other IDs in its hooks than in its model traffic. An enforced ask rule [denies the call in Codex](./coding-agent-tool-rules-machines.md#what-the-developer-sees), but the decision is shown as **Ask** |
| **Grok Build** | Nothing, because its model traffic doesn't go through the gateway and so has no trace |

- **The IDs come from the agent and are no proof.** AI Studio compares them only within the same App, user, session and agent type. The user must also own the App. A match only decides where a decision is shown. It changes no outcome, count or alert.
- **A trace that [sampling](./agent-tracing.md#retention-sampling-and-purge) left out** has no steps or turns to place decisions at.
- **Deleted usage records** make a match less exact. If some of the trace's are gone, a decision can be placed at the session only, or not be shown.
- **A decision can arrive late,** because developers' machines [send them about once an hour](./coding-agent-tool-rules-machines.md#when-decisions-reach-ai-studio) and when a session starts. Reload the page to see new ones.
- **A decision never contains the command, the path or the arguments.** What the trace shows of them comes from [content capture](./agent-tracing.md#content-capture).
- **Before the first sign-in:** decisions made before the first sign-in are recorded for whoever signs in next for that agent on that OS account, which on a shared account may be someone else. This also applies after a sign-out, until someone signs in again.

### When a trace shows no decisions

Decisions can be matched if the developer [signed in from the coding tool](./coding-agent-sign-in.md) and the agent's model calls use that sign-in. They can't be matched in these cases:

| Case | API |
|---|---|
| **The model calls use an App key** instead of the developer's sign-in. A personal key and a project member's App key are exceptions, because they name their user | Usually `no_user` |
| **An auth plugin names the person** the calls were made for. That person is not known as an AI Studio user | `no_user` |
| **An agent with its own identity** makes the calls for a user. They belong to the agent's App, not to the one of the developer's sign-in | `not_found` |
| **The developer's App changed** before the decision was sent. The decision then belongs to the new App | `not_found` |
| **No stored call of the trace belongs to a coding session.** The agent isn't a coding agent, or the usage records were deleted | `no_coding_session` |

`not_found` is also the answer if the [hook](./coding-agent-tool-rules-machines.md) doesn't run, if its decisions haven't arrived yet, if the developer isn't signed in with `tyk-ai`, or if no call was denied or asked about. If the agent uses the vendor directly, there are decisions but no trace.

The page gives the reason and links to **Tool decisions**. For `no_coding_session`, it shows nothing.

The API answers `402` in the Community Edition, and `503` in the Enterprise Edition while agent tracing is off.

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
| **GitHub Copilot and Goose** | By default, only Coding sessions reads their own session IDs (`X-Client-Session-Id` and `Agent-Session-Id`). You can [change that for Copilot](./coding-agent-copilot.md#in-analytics) |
| **Claude Code turns** | Nearly the same as **Turns** under [Context cost](./coding-agent-context-cost.md#look-at-a-session), with [a few exceptions](./agent-tracing.md#turns-of-claude-code). In the list of calls, compaction and side requests have no turn |

## Integrity alerts in a trace

An [integrity alert](./coding-agent-integrity-alerts.md) is about a tool definition or an instruction file that an agent got. It and the trace link to each other. You need `agent-integrity` read and `traces` read, and agent tracing has to be on.

- **From the alert to the trace:** on the alert's page, **Open trace** next to a session opens the model call with which the session got the version.
- **From the trace to the alert:** the details of that model call show **Tool or instruction file with an alert**, with a link to each alert. At most the latest 100 are listed.

**An alert records one call of a session.** Other calls can have had the same version. So a step without the note doesn't mean that the agent didn't have it.

If an alert's session has no trace to open, the page says why:

| Shown | Meaning | API |
|---|---|---|
| **Not traced** | Agent tracing did not record the call | `not_traced` |
| **No longer kept** | The call is older than traces are kept | `expired` |
| **Not found** | No trace was found. A recent call can take a minute to appear. Otherwise it may have been left out by [sampling](./agent-tracing.md#retention-sampling-and-purge) | `unavailable` |

You will seldom see **No longer kept**, because an alert's sessions are [deleted after the same time](./coding-agent-integrity-alerts.md#what-is-stored) as traces. They are also deleted when their trace is erased. The alert itself stays.

## Privacy

**Pseudonyms in traces don't hide people from everyone who can read traces.** Without `trace-content` read, a trace shows end users, the users that agents acted for and external session IDs as pseudonyms. These are the known ways to find out who is behind one:

| Permissions | How |
|---|---|
| `traces` and `analytics` read | The links connect a trace to a coding session, which names the user |
| `traces` and `proxy-logs` read | A proxy log has the ID of its trace step. It names the user, or the user the agent acted for |
| `traces` and `tool-decisions` read | A tool decision belongs to a user, and its IDs lead to a place in the trace: for Claude Code usually the exact step, for Codex the turn |
| `traces` and `compliance` read | The [compliance event](./coding-agent-tool-rules.md#compliance-events) of a tool rule can have the session ID next to the user's ID. Only sessions with such an event are affected: a call was denied, would have been denied, or couldn't be fully checked. The event shows the user's ID only; the name needs `users` read |
| `traces` and `agent-integrity` read | An integrity alert names the user of each of its sessions and links to the step in the trace. Only sessions with an alert are affected. Without `users` read, it shows the user's ID only |
| `traces` read alone | Someone who already knows a person's ID, email address or session ID can filter by it, and so find that person's sessions and pseudonym |

The built-in roles Viewer, Editor and Auditor have `traces`, `analytics`, `compliance`, `agent-integrity` and `users` read, and Auditor has `proxy-logs` and `tool-decisions` read too. A role of your own without `analytics`, `proxy-logs`, `tool-decisions`, `compliance` and `agent-integrity` read closes the first five of these ways, but not the last. **There can be others:** anything that shows a user next to a call's request ID or session ID can connect the two. So don't rely on a role to keep people in traces anonymous.

**Erasing a trace doesn't erase the coding session.** If you [erase a session or an end user](./agent-tracing.md#erasing-one-end-user) in Agent traces, these stay: coding sessions, usage records, proxy logs (without their bodies), the context ledger, tool decisions and compliance events. [Integrity alerts](./coding-agent-integrity-alerts.md#what-is-stored) stay too, but what you erase is removed from their list of sessions.

Usage records and proxy logs also keep the call's IDs next to the user: step, request and session, and on a proxy log the trace. Tool decisions keep the session ID and the agent's IDs of the tool call and the turn next to the user, and compliance events of tool rules can keep the session ID. With one of them, a call that was already [exported over OpenTelemetry](./agent-tracing.md#opentelemetry-export) can still be matched to the person. That also shows which pseudonym in `user.id` is theirs, and so their other exported calls. If you export traces, delete the person's data in your tracing backend too.

## API

All of these need both `analytics` read and `traces` read, with three exceptions. A coding session and its calls need only `analytics` read; without `traces` read, the calls leave out the trace fields. Tool decisions need `traces` read and `tool-decisions` read. Integrity alerts need `traces` read and `agent-integrity` read.

| Request | Returns |
|---|---|
| `GET /api/v1/analytics/coding-sessions/{id}` | A coding session. `governance` has the [rules it ran under](#the-rules-a-session-ran-under), with `session_cap`, or `session_cap_needs` with the missing permissions. `incomplete` and `purged_before` say that calls may have been deleted |
| `GET /api/v1/analytics/coding-sessions/{id}/traces` | The traces of a coding session, latest first, or why there are none |
| `GET /api/v1/analytics/coding-sessions/{id}/calls` | The calls, each with `trace_session_id` and `trace_span_id`, or `trace_missing_reason` |
| `GET /api/v1/agent-tracing/sessions/{id}/coding-sessions` | The coding sessions of a trace |
| `GET /api/v1/agent-tracing/spans/{span_id}/coding-calls?app_id=` | The usage records of a model call in a trace |
| `GET /api/v1/agent-tracing/spans/{span_id}/context-cost?app_id=` | The [context cost](#context-cost-of-a-tool-step) of a tool step, or `missing_reason`. If the server is busy, it answers `503` with `Retry-After` |
| `GET /api/v1/agent-tracing/sessions/{id}/tool-decisions` | The [tool decisions](#tool-decisions-in-a-trace) of a trace, each with `match`, and `has_more` if there are more than 500. Without any, `missing_reason` [says why](#when-a-trace-shows-no-decisions). The answer leaves out the user and the IDs that the agent sent |
| `GET /api/v1/agent-tracing/spans/{span_id}/integrity-alerts?app_id=` | The [integrity alerts](#integrity-alerts-in-a-trace) that recorded a model call: at most the latest 100 in `data`, and how many there are in `total_count` |

To match other systems with a trace, use the [request ID and trace ID](./proxy.md#request-ids).
