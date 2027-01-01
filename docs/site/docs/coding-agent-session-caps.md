# Spend Caps per Coding Session (Enterprise)

A session cap limits what one coding session may spend. It stops a runaway session, such as an agent that loops overnight, before it uses up the budget of its App or project.

> **A session cap is runaway protection, not a hard limit.** The client says which session a call belongs to. A client can avoid the cap by starting a new session, or by naming none. For a limit that holds whatever the client says, use a [budget](./budgeting.md). Give CI its own App or [agent](./agent-identity.md#agents) with a budget.

## What you need

- The Enterprise Edition.
- Hub-managed Enterprise Microgateways of version 2.4.0 or later. **AI Studio's own gateway doesn't enforce session caps.** If a connected Microgateway can't enforce a cap, the form says so.
- An agent that sends a session ID. [Coding Agents](./coding-agents.md#what-is-recognized) lists those that do.
- Calls with a verified user: from a [sign-in](./coding-agent-sign-in.md), a [personal key or a project member's key](./projects-members.md#personal-key), or a token from your identity provider with which a person uses their own access.

A call without a session ID or without a verified user is not capped. The metric `aistudio_session_cap_skipped_total` counts such calls if there is a cap for their project or agent type.

## Set a cap

You can set caps for a project and for an agent type:

| For | Where | Permission |
|---|---|---|
| Every session in a project | **Access → Projects**, open the project, **Budget** tab | `projects` write |
| Every session of an agent type, in any project or none | **Agents → Agent types**, open the type | `agent-types` write |

1. Enter an amount under **Spend cap per coding session**. Leave it empty for no cap.
2. Optional: enter a lower amount under **Spend cap per autonomous session** ([below](#autonomous-sessions)).
3. Choose what happens when a session has spent its cap: **Refuse requests**, or [**Switch to a cheaper model**](#switch-to-a-cheaper-model). For the second, enter the cheaper model and a **Hard limit**, from which requests are refused.
4. Save. Microgateways get the cap with the next budget sync, by default within 30 seconds. You don't need to push the configuration.

Changes are in the audit log.

### Autonomous sessions

The cap for autonomous sessions is for sessions that run without a person, such as `claude -p` and `codex exec`. The cap for every session applies to them too, so this one is only useful if it is lower.

- **The agent says so itself.** AI Studio knows it only from Claude Code and Codex, in versions whose [session headers it reads](./coding-agents.md#what-is-recognized). Any other session has just the cap for every session.
- A request that doesn't say how the agent runs leaves the session as it was.

### Switch to a cheaper model

From the cap to the hard limit, the session's requests go on with the model that you enter. It must be a model of the same model provider, be allowed there, and have prices above 0 for both output and input tokens. Otherwise requests are refused.

- **Choose a model of the same generation as those your agents use.** An older model can refuse their requests as invalid. The client then gets the refusal of the cap, also if the request itself was wrong.
- A request keeps its own model if that is cheaper: its output price is lower, or the same with a lower input price.
- Requests that don't generate text are refused.
- For a free model, set a very small price for both output and input tokens, such as 0.01 per million. The hard limit is then practically never reached.

### If several caps apply

Each cap acts on its own when it is reached. This goes for the caps of the project and of the agent type, and for those of every session and of autonomous sessions.

- While only caps that switch the model are reached, requests go on with a cheaper model.
- As soon as a cap that refuses is reached, requests are refused, whichever cap is lower.
- If both are reached at the same amount, requests are refused.

Budgets apply as well. A session cap never raises a budget.

## How spend is counted

- **The first cap starts the count.** What a session spent before then doesn't count, so a session that is running when you set the first cap can spend the whole cap again. Once there is any cap, in any project or for any agent type, the spend of all sessions is counted. A cap that you add later then includes what a session has spent since the first one.
- **A session is counted within its App and its user.** One user can't use up another user's cap.
- **Sub-agents count towards the session that started them,** up to 16 levels. Their requests have to be within the caps of every session above them, too. This needs an agent that links its sub-agents: Goose doesn't.
- **The count is kept for a day after the session's last request,** up to an hour longer. Then it starts again at 0.
- **Each Microgateway counts for itself.** If a session uses two of them, it can spend the cap on each. Microgateways that share a database share the count, but each knows what the others spent only as of its own last write. A Microgateway also learns from a session's own requests which session started it. If it only gets those of a sub-agent, they don't count towards the sessions further up.
- **A session can end above its cap.** The cap acts on the next request, so requests that are already running are finished.

After a Microgateway restarts, it counts on from what it has stored. A session's cap for autonomous sessions applies to its sub-agents again only once the session itself has sent a request. The cap for every session applies at once.

## What the user sees

A refused request gets HTTP 403 with the message `Budget limit exceeded: session spend cap exceeded`, in the [error format of the API](./budgeting.md#what-the-client-gets). There is no time at which it goes on: **the user starts a new session.**

A coding session's page under **Agents → Coding sessions**, and the header of its trace, show the session's cap, what it has spent, and the cheaper model if there is one. They need permission to read the project and the agent type.

- **The figure can differ from the Microgateway's.** The page shows all that the session spent. The Microgateway counts from when the first cap was set, and only its own calls.
- The page shows the session's own lowest cap. If a session above it has reached its cap, the session is refused too, and the page doesn't say so.
- **For autonomous sessions** is shown next to the amount if it is that cap. AI Studio knows how a session runs from its recorded calls. If there are none, because the first request was refused or old calls were deleted, it shows the cap for every session, or none.

## Agent types and projects

- A [discovered](./coding-agents.md#agent-types) agent type with a cap stays in the catalog, also after 30 days without a call.
- If you delete a project or an agent type, its caps are deleted too.
- The agent type doesn't have to be verified. A client that names another type avoids the cap of this one.
- Goose numbers its sessions per installation and day. One user's sessions on two computers can count as one.

## API

| Request | Permission |
|---|---|
| `GET /api/v1/projects/{id}/session-caps` | `projects` read, or Lead or Coordinator of the project |
| `PUT /api/v1/projects/{id}/session-caps` | `projects` write |
| `GET /api/v1/agent-types/{id}/session-caps` | `agent-types` read |
| `PUT /api/v1/agent-types/{id}/session-caps` | `agent-types` write |

`PUT` replaces every cap of the project or agent type. An empty list removes them.

```json
{
  "caps": [
    { "amount": 20 },
    {
      "amount": 5,
      "autonomy_class": "autonomous",
      "on_exhaustion": {
        "action": "downgrade",
        "model": "claude-haiku-5-5",
        "hard_limit": 8
      }
    }
  ]
}
```

Without `on_exhaustion`, requests are refused. An amount has no currency: it is in that of your [model prices](./llm-management.md#model-pricing). In the Community Edition, these requests give 402.

## See also

- [Budget Control](./budgeting.md)
- [A budget for each coding agent](./projects-admin.md#a-budget-for-each-coding-agent)
