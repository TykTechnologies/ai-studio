# Coding Agents

AI Studio recognizes coding agents, such as Claude Code and Codex, by the headers they send. It records which agent made each call, its version, and the session the call belongs to. You use this to:

- see what each coding agent and each coding session costs;
- see [what each repository costs](./coding-agent-repository-cost.md), if the clients name it;
- find calls from agent versions you don't accept;
- find the calls of one session in the proxy logs.

This works in both editions, for calls through AI Studio's own gateway and through Microgateways. There is nothing to turn on, and [Agent Call Tracing](./agent-tracing.md) can stay off.

> **It is information, not access control.** A client can send any header. A detected agent is never treated as verified, and detection never allows a call or raises a limit. It can stop a session earlier, if you set a [session cap](./coding-agent-session-caps.md). To have a verified agent type, use a [registered agent](./agent-identity.md#agents) or [sign-in from coding tools](./coding-agent-sign-in.md) (Enterprise).

## What is recognized

| Agent | Agent type ID | Version | Session headers read |
|---|---|---|---|
| Claude Code | `claude_code` | Yes | From 2.1.0 |
| Codex | `codex` | Yes | From 0.160.0 |
| OpenCode | `opencode` | Yes | From 1.18.0 |
| Goose | `goose` | No | Yes |
| GitHub Copilot CLI | `copilot` | Yes | From 1.0.129 |
| Gemini CLI | `gemini_cli` | Yes | None: it sends no session ID |

An older version is still recognized, but AI Studio doesn't read its session headers. We checked these headers with Claude Code 2.1.304 and 2.1.355, Codex 0.160.1 and 0.179.0, OpenCode 1.18.23, 1.19.6 and 2.6.6, Goose 1.64.0, and Copilot CLI 1.0.129. Gemini CLI was checked with 0.74.1. Calls of Copilot in VS Code are not recognized yet.

**If you added an agent type of your own for Copilot CLI or Gemini CLI,** it gets no more calls: they now count for the built-in type. Set your version rules and assign your policies there. Only a type with a wildcard, such as `copilot*`, still names other clients that match.

### What you see for each agent

| | Claude Code | Codex | OpenCode | Goose |
|---|---|---|---|---|
| Session | Yes | Yes | Yes | Yes |
| Turn (one user prompt) | With [hint headers](#turn-on-claude-code-s-hint-headers) | Yes | No | No |
| Sub-agents | In the main session | In the main session | In their own session, linked to the one that started it | In their own session, **not linked** |
| Kind of call | Sub-agent; the others with hint headers | Main, sub-agent, compaction | Sub-agent only | No |
| Interactive or unattended | Yes | Unattended only (`codex exec`) | No | No |

- **OpenCode:** we checked the link between a sub-agent and the session that started it with 1.19.6 and 2.6.6.
- **OpenCode 1 with Google models can retry without a visible limit.** If Google sends an error inside a stream that had already started, OpenCode 1.19.6 repeats the request at once: 41 requests in about 17 seconds in our test, until the test stopped it. The gateway is not the cause; it also happens without one. A stream that ends in unreadable data has the same effect with every model format. OpenCode 2 waits longer between retries in both cases. We ran each case once.
- **Claude Code:** compaction and side requests have no turn here, even with hint headers. An [agent trace](./agent-tracing.md#turns-of-claude-code) shows them in the turn that started last before them.
- **Goose:** the cost of a sub-agent is not included in the session that started it. Goose numbers its sessions per installation and day, so one user with two installations and one App can have two sessions shown as one.
- **Codex:** a sub-agent's calls carry the turn of the user's prompt that led to them.
- **Codex tells the model provider where it works.** In its header `x-codex-turn-metadata`, it sends the path of the folder, the address of the repository's remote and the commit. AI Studio's gateway and Microgateways pass the header on. AI Studio takes only IDs and the kind of call from it, and doesn't store the rest. To keep the header from the provider, set `PROXY_STRIP_CLIENT_HEADERS=x-codex-turn-metadata` on AI Studio and on each Microgateway: see [Gateway request limits](./configuration.md#gateway-request-limits). AI Studio still gets the turn and the kind of call, because the gateway reads the header first. We haven't tested whether Codex works the same when the provider doesn't get this header.

### Other agents

Cursor, Warp, Amp and Windsurf are not among the recognized agents, and AI Studio reads no session headers from them. **They cannot be governed per session.** For calls of theirs that reach the gateway, use the App: its key, budget, rate limits and filters apply as to any client.

If a client lets you add request headers, you can name the agent and the session yourself:

| Header | Value |
|---|---|
| `X-Tyk-Agent-Type` | An agent type ID: lowercase letters, digits, `_`, `-` and `.`, at most 64 characters |
| `X-Tyk-Session-Id` | An ID that is the same for the whole session: at most 200 printable ASCII characters, no spaces |

You can also [add an agent type](#agent-types) that recognizes the client by its `User-Agent`.

Don't send `X-Tyk-Agent-Type` from an agent that AI Studio recognizes anyway. With an App key, the header replaces the detected type and the version is lost, so [version rules](#version-rules) never flag the call. Calls with a sign-in token keep their version.

A [policy pack](./coding-agent-policies.md) makes the agent send this header if `headers.agent_type` is `true`. Leave that setting off for agents that use an App key.

## Which agent type wins

If a call has more than one agent type, AI Studio uses the first of these:

| Source | Set by | Verified |
|---|---|---|
| `registry` | The [registered agent](./agent-identity.md#agents) whose credential made the call | Yes |
| `token` | The [sign-in token](./agent-identity.md#sign-in-tokens-from-coding-tools-enterprise) | Yes |
| `declared` | The `X-Tyk-Agent-Type` header | No |
| `detected` | The headers the agent sends by itself | No |

The version always comes from the client. A verified type gets the detected version if both name the same type.

For the session, the agent's own session ID comes first, then `X-Tyk-Session-Id`.

## Turn on Claude Code's hint headers

**We recommend this for every Claude Code user.** Without it, AI Studio sees a session's calls but not its turns, and can't tell a compaction or a side request from a normal call.

Claude Code sends its [gateway hint headers](https://code.claude.com/docs/en/llm-gateway-protocol#gateway-hint-headers) to a custom base URL only if you turn them on. The [setup from the Portal](./coding-agent-setup.md) does that, unless an assigned policy leaves out `hints` in its `headers` section. To set it yourself, add this variable to the `env` block of the managed settings or of your own `~/.claude/settings.json`:

```json
{
  "env": {
    "CLAUDE_CODE_GATEWAY_HINT_HEADERS": "1"
  }
}
```

The headers need Claude Code 2.1.273 or later, and the one that identifies the turn needs 2.1.283 or later. According to Anthropic, they never contain prompt text or file contents.

## Coding sessions

**Agents → Coding sessions** shows what coding agents cost. It needs `analytics` read.

- **Cost by agent type** adds up all calls in the period that have an agent type.
- **Cost by repository** adds up the calls that name a [repository](./coding-agent-repository-cost.md), for every App, user and agent.
- **Sessions** lists the sessions whose first call was in the period, latest first. You can filter by agent type, by session ID and by unknown user.

Open a session for its totals and its calls: kind, turn, tool calls, tokens, cost and duration. A call from a version you don't accept is marked **Version too old** or **Version blocked**. One whose agent type its project doesn't expect is marked **Not expected by the project**, and one without an agent type **No agent type**, if the project expects certain types ([Expected agent types](./projects-admin.md#expected-agent-types)).

The overview also shows [the rules the session ran under](./agent-traces-and-coding-sessions.md#the-rules-a-session-ran-under): whether the agent type is verified, the managed policies, the repositories and the session cap.

In the Enterprise Edition, each call links to its step in the [agent trace](./agent-traces-and-coding-sessions.md), if tracing is on. A session also shows [what its context cost, its tool calls and its screening hits](./coding-agent-context-cost.md).

What you see depends on your permissions:

| Permission | Adds |
|---|---|
| `analytics` read | The page: sessions, totals and calls, without their content, and the ID, version and verification of managed policies |
| `proxy-logs` read | The session ID the client sent, and the filter on it |
| `proxy-logs` and `apps` read | **View log**, which opens the call in the App's proxy logs |
| `traces` read (Enterprise) | **Open trace**, for the session and for each call |
| `agent-types` read | The names of agent types instead of their IDs |
| `projects` and `agent-types` read (Enterprise) | The [session cap](./agent-traces-and-coding-sessions.md#the-session-cap) |

### Reading the figures

- **Don't add up the sessions in the list.** A session's figures include the sub-agent sessions it started, and those are listed too. Turns are the session's own.
- **Any client that sends a session ID is listed**, not only coding agents. Its agent is shown as unknown if the type is not known.
- **A session belongs to one App and one user.** If the App's callers are not signed in, the user is unknown, and callers who send the same session ID share one session. Don't read such a session as one person's.
- **Nothing says that a session is over.** AI Studio shows the first and the last call.
- **Guardrail judge calls are left out.** They are not the agent's own calls.
- **Tool calls** are counted from version 2.4.0 on. Earlier calls show 0. Calls through Amazon Bedrock's Converse API always show 0.
- **Reasoning tokens** (in the API) are not recorded for Bedrock's Converse API.
- **Delay:** calls through AI Studio's own gateway appear after about a second. Microgateways send theirs in batches.
- **After a crash of AI Studio,** up to a second of session updates can be missing, such as a session's last call time. Spend and budgets don't depend on them.

### API

| Request | Returns |
|---|---|
| `GET /api/v1/analytics/coding-sessions` | Sessions, with their usage per currency |
| `GET /api/v1/analytics/coding-sessions/{id}` | One session, with the [rules it ran under](./agent-traces-and-coding-sessions.md#the-rules-a-session-ran-under) in `governance` |
| `GET /api/v1/analytics/coding-sessions/{id}/calls` | Its calls, without content |
| `GET /api/v1/analytics/coding-sessions/{id}/traces` | Its [agent traces](./agent-traces-and-coding-sessions.md#api) (Enterprise; also needs `traces` read) |

```
GET /api/v1/analytics/coding-sessions?start_date=2026-12-01&end_date=2026-12-31&agent_type_id=claude_code
```

You can also filter by `app_id`, `user_id` (`0` for an unknown user), `project_id` and `session_id` (needs `proxy-logs` read). A page has 25 sessions unless you set `page_size`, up to 100. For totals per agent type, use the [identity usage report](./agent-identity.md#identity-in-analytics). For the cost of a repository, a revision or one session, see [Cost by Repository](./coding-agent-repository-cost.md).

## Proxy logs

The proxy logs on an App's or a model provider's page show the agent type, its version and source, and the session under the time of each call. They also show the [managed policy](./coding-agent-policies.md) the client was set up with: its ID, its version and whether that was verified. Hover over the policy to see its checksum.

A call from a version you don't accept is marked **Version too old** or **Version blocked** ([Version rules](#version-rules)). If the call's project [expects certain agent types](./projects-admin.md#expected-agent-types), a call of another type is marked **Not expected by the project**, and one without a type **No agent type**.

You can filter by agent type, agent type source and session ID. Two more filters keep only marked calls, also those without a session: **Only agent versions too old or blocked**, and **Only agent types unexpected or missing**. In the API, the filters are `agent_type_id`, `agent_type_source`, `session_id`, `agent_version_flagged=true` and `agent_type_mismatch=true`.

**Not every call has the marks and the checksum.** They come with the usage that is recorded for a call. This goes for the version marks and for **Not expected by the project** and **No agent type**. Most calls that a budget, a rate limit or a guardrail refused, or that failed at the model provider, are recorded with zero usage, so they can have them too. These calls have no marks and no checksum, and the two filters don't find them:

- Requests that only count tokens, with Anthropic and OpenAI.
- Refused or failed calls to OpenAI's Responses API, which Codex uses.
- Streaming calls in Amazon Bedrock's own API format that failed at Bedrock.
- Failed calls whose answer the gateway can't read, such as an HTML error page.
- Calls refused because of their key, their App or their agent type.

**The log export ignores these filters.** It exports the calls of every agent and session that match the rest of the export.

## Agent types

**Agents → Agent types** is the catalog of agent types. The `agent-types` permission has read, write and delete. It also covers the budgets of agent types.

| Status | Meaning | You can change | You can delete |
|---|---|---|---|
| **Built-in** | Comes with AI Studio: the recognized agents, Grok Build, and `generic` for other tools that [sign in](./coding-agent-sign-in.md) | The version rules | No |
| **Custom** | Added by an administrator | Everything but the ID | Yes |
| **Discovered** | Seen in calls only | Everything but the ID, which makes it custom | Yes |

An unknown client is listed as discovered when a model call of its is recorded. The name comes from `X-Tyk-Agent-Type`, or else from the `User-Agent`. Common HTTP clients, SDKs and browsers are left out.

### Add an agent type

1. Choose **Add agent type**.
2. Enter an **ID**: lowercase letters, digits and `_`. You can't change it later. Calls that declare `acme-bot` or `acme.bot` belong to `acme_bot`.
3. Enter a **Name**.
4. Optional: under **User-Agent product**, enter the name at the start of the client's `User-Agent`. For `acme-bot/1.4 (linux)`, that is `acme-bot`. To match several names, enter at least three characters followed by `*`, such as `acme-*`.
5. Optional: set [version rules](#version-rules).
6. If you set or changed a **User-Agent product**, push the configuration to your Microgateways.

The `User-Agent` product:

- **works on hub-managed Microgateways only,** not in AI Studio's own gateway;
- can't be a common client's or a built-in agent's name, or one that another agent type uses;
- finds the agent and its version, but no session. For sessions, the client has to send `X-Tyk-Session-Id`.

If several match, the whole name wins, then the longest beginning.

### Version rules

Set a **Minimum version**, or list exact **Blocked versions**, to flag calls of versions you don't accept. **Flagged calls are not stopped.** The flag is on the calls of a coding session and in the [proxy logs](#proxy-logs) (`agent_version_flag` in the API: `below_min` or `blocked`). If the call has a verified user, for example from a sign-in, it also opens a [bypass finding](./coding-agent-bypass-findings.md) (Enterprise).

- A new rule takes up to a minute to apply. Earlier calls are not flagged.
- A pre-release suffix is ignored for the minimum: `2.1.0-beta` counts as `2.1.0`.
- **A call without a version is never flagged.** That includes Goose, types that are only declared with `X-Tyk-Agent-Type`, and registered agents whose agent type is a label of your own, such as `coding`.

### Limits

- There can be 100 custom and 200 discovered types. When the discovered list is full, a new type is added only if one not seen for 30 days can make room. The page warns you.
- A discovered type is removed after 30 days without a call, unless a [policy pack](./coding-agent-policies.md) is assigned to it or it has a [session cap](./coding-agent-session-caps.md).
- You can't delete a type while a policy pack is assigned to it. A deleted type that is still in use comes back as discovered. Usage records keep its ID.
- **Calls (about)** is approximate. For exact numbers, use the coding sessions page or the identity usage report.
- **Latest call's version** is not the highest version seen, but the one the latest call sent.

### API

`GET` and `POST /api/v1/agent-types`, and `GET`, `PUT` and `DELETE /api/v1/agent-types/{id}`. In the list, `meta.discovered_full` says that the discovered list is full.

## Traces and metrics

- **Spans:** the gateway's request span carries the [agent's session, turn, sub-agent and repository](./observability.md#coding-agents-on-spans).
- **Metrics:** `aistudio_agent_tokens_total` counts tokens by agent type and kind of call. See [Governance metrics](./observability.md#governance-metrics).

## Budgets

To give a coding agent its own budget code and limit, create a [project for it](./projects-admin.md#a-budget-for-each-coding-agent) (Enterprise).

To stop a single session that runs away, set a [spend cap per coding session](./coding-agent-session-caps.md) (Enterprise).

## Rate limits

A [rate limit rule](./rate-limiting.md) for an agent type counts **verified types only**: registered agents and sign-in tokens. A coding agent that AI Studio only recognized by its headers isn't limited by such a rule. Older Microgateways skip these rules until you upgrade them.

## See also

- [Agent Identity](./agent-identity.md): registered agents, users and assurance
- [Sign In from Coding Tools](./coding-agent-sign-in.md) (Enterprise)
- [Set Up a Coding Agent from the Portal](./coding-agent-setup.md)
- [Coding Agent Policies](./coding-agent-policies.md)
- [GitHub Copilot](./coding-agent-copilot.md) and [Gemini CLI](./coding-agent-gemini-cli.md) with AI Studio
- [Integrity Alerts](./coding-agent-integrity-alerts.md) (Enterprise): changed tool definitions, and tools and instruction files that hide text
- [Cost by Repository](./coding-agent-repository-cost.md)
- [Developer Costs](./coding-agent-developer-costs.md) (Enterprise): what coding agents cost per person and team, with seats
- [Vendor Usage](./coding-agent-vendor-usage.md) (Enterprise): import what vendors report about agents that don't use AI Studio
- [Bypass Findings](./coding-agent-bypass-findings.md) (Enterprise): who seems to use a coding agent without the gateway or its policy
- [Context Cost and Insights](./coding-agent-context-cost.md) (Enterprise): what the context of a session cost, and where money was probably wasted
- [Context Ledger](./context-ledger.md) (Enterprise): what the context of a session was made of
- [Agent Call Tracing](./agent-tracing.md) (Enterprise): what happened inside a session
