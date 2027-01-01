# Coding Agent Policies

One neutral policy document for Claude Code and Codex, compiled into each agent's own settings. **Jira:** TAS-100 (policies and compiler), TAS-101 (setup in the Portal), TAS-102 (served settings). **User docs:** `docs/site/docs/coding-agent-policies.md`, `docs/site/docs/coding-agent-setup.md`.

How agents are recognized, and the agent type catalog: [CodingAgents.md](CodingAgents.md).

## Parts

| Part | Where |
|---|---|
| Policy document: JSON Schema, parsing, canonical form and checksum | `pkg/agentpolicy` |
| Permission rule grammar | `pkg/agentpolicy/permission` |
| Packs, versions, assignments | `models`, `services/policy_pack_service.go`, `api/policy_pack_handlers.go` |
| Which pack applies | `models.ResolveAgentPolicy` |
| Staged rollouts | `models/policy_rollout.go`, `services/policy_rollout_service.go`, `api/policy_rollout_handlers.go`, `ui/admin-frontend/src/admin/components/agent-policies/PolicyRollout.js` |
| Emitter framework, and one emitter per agent | `pkg/agentpolicy/emit`, `emit/claudecode`, `emit/codex`, `emit/opencode`, `emit/copilot`, `emit/gemini` |
| Preview, and the confirmation of what an agent does not enforce | `services/policy_preview.go` |
| Files for managed machines (Enterprise) | `services/policy_mdm_pack.go`, `services/mdmpack`, `enterprise/features/mdm_packs` |
| Setup in the Portal, for a project (Enterprise) or an App (Community) | `services/agent_setup.go`, `api/project_agent_setup_handlers.go`, `api/app_agent_setup_handlers.go` |
| `tyk-ai setup` and the policy helper | `cmd/tyk-ai` |
| Admin pages | `ui/admin-frontend/src/admin/pages/AgentPolic*.js`, `components/agent-policies` |
| The agents' own published schemas, pinned | `pkg/agentpolicy/vendorschema` |
| Settings endpoints under `/x/{agent-type}` | `services/managed_settings_service.go`, `api/managed_settings_handlers.go` |

## Rules

1. **Versions are immutable.** An assignment follows the pack's current version, so publishing and rolling back change the policy of everyone it is assigned to. Only an active [rollout](#staged-rollouts-tas-113-enterprise) gives some teams another version. `Assign`, `Publish`, `Rollback` and `Delete` lock the pack's row first.
2. **One pack applies.** Agent type in the project, then the project, then the agent type for one of the user's teams (lowest `priority`), then the agent type everywhere. On the server, `applicablePolicy` is the one place that knows this order; the UI has its own copy for its hints (`policyCoverage.js`). Packs are never merged.
3. **An assigned pack that cannot be read is an error, never "no policy".** `ResolveAgentPolicy` does not fall back to a less specific assignment.
4. **Locks are Enterprise.** `ValidatePolicy` refuses them in the Community Edition with a `PolicyLockError` (402). The Community Edition has no sign-in and serves nothing either, so there `policyDelivery` is `user`, and `reportAssigned` refuses each credential mode but `static` (no `credential` section counts as `static`), with a confirmation.
5. **"Locked" never claims more than the agent enforces.** Each emitter has a capability matrix per delivery (machine, served, user). What an agent cannot do is left out with a warning. If a locked rule is not enforced, or the agent may not work with the policy (`may_fail`, locked or not), publishing, rolling back, assigning and downloading answer 409 until the agent type is in `confirmed_agent_types`. So do publishing, rolling back and assigning in the Community Edition for a refused credential mode (rule 4). A warning with a `platform` is left out of a machine pack for another one. A warning with the code `exposes` says that a repository can send prompts or the credential elsewhere, whatever the policy locks (OpenCode). It is shown for every policy with a gateway or a credential, and needs the confirmation where that section is locked. GitHub Copilot and Gemini CLI have it for a locked gateway in the machine's files (`Marker.GatewayNotLocked`), because they read the gateway only from the user's side.
6. **The setup in the Portal never holds a key.** It names the environment variable for it. It says that it is not enforced.
7. **An MCP entry with a name and a URL or command needs both to match.** Only `mcp.allow` takes such entries. Codex checks both, Claude Code only the URL or command, with a warning. The Codex emitter has its own expression for allowed URL patterns (`allowExpression`), which is stricter than `emit.MatchServers`.

## Staged rollouts (TAS-113, Enterprise)

`policy_rollouts` gives the members of some teams a version before it is the pack's current one. `ResolveAgentPolicy` first finds the assignment, and then the version: the rollout's for a member of one of its teams, whichever assignment applies, else the current one.

- A pack has at most one active rollout; a unique index keeps it so. While there is one, `Publish` and `StartRollout` answer with a `PolicyRolloutActiveError` (409).
- Every change of a rollout locks the pack's row first and changes its `updated_at`. The signed tool rules bundle (`services/toolrules`) takes its time from it, so a bundle from after the change replaces one from before, also with a lower version.
- `Rollback` and `Delete` end an active rollout in their own transaction. `Delete` ends it as cancelled, without a user on the rollout; the audit record of the deletion names the user.
- `StartRollout` refuses while a live replica's `agentpolicy.Format` is below 2. Nothing checks this later.
- The Community Edition answers 402 to starting one. It lists and cancels a rollout that is there, and completes it if the version has no locked section (else 402).

## Deliveries

| Delivery | Result |
|---|---|
| `machine` | A file an administrator places. AI Studio does not serve OpenCode, GitHub Copilot and Gemini CLI their settings, so what has to hold against the user is only here |
| `served` | What AI Studio answers with, plus a machine file for what served settings cannot carry |
| `user` | A file in the user's own configuration: defaults only |

The hook for [tool rules](./ToolRules.md) is only in the machine's files (`emit/toolhook.go`), for Claude Code and Codex. A policy that only logs its lists of MCP servers (`mcp.mode: log_only`) has it too. The served settings and those for the user leave it out. If a rule has `on_unavailable: deny`, the agent is also told to block a call when the hook itself fails; otherwise the call runs. A locked `tool_rules` section lets only the administrator's hooks run, also if the `hooks` section is not locked.

## Served settings

The agent's sign-in token decides the project and agent type. The status codes matter, because each client reads them differently:

| Case | Claude Code, `GET /x/claude-code/managed/settings` | Codex, `GET /x/codex/codex/config/bundle` |
|---|---|---|
| No pack is assigned | 204: runs without a policy | 200 with an empty bundle: without a copy, Codex does not start on any error |
| The policy cannot be read or compiled | 500: no session starts | 500: does not start without a valid copy |
| The token is not valid | 401 | 401 |
| Unchanged | 304, by `ETag` | Not used: Codex sends no `If-None-Match` |

- Never answer Claude Code with 404 while a policy may be in force: it would drop the policy it has.
- Claude Code asks at every start and about once an hour, and an open session applies what it gets. If its token has expired at that moment, an idle session can miss a check.
- Codex keeps a copy for one hour, and a new session does not ask while there is a valid one. An open session fetches the bundle every 15 minutes and renews the copy, but keeps the rules it started with. For open sessions of both agents, only a changed deny rule was tested.
- The assignment is looked up for the token's project on every request. The compiled version is cached in memory by agent type, pack, version, checksum, and the Studio and sign-in URLs, because a version never changes. What an agent does not follow is logged once, when a version is first served.
- The pinned certificate check (`NODE_TLS_REJECT_UNAUTHORIZED`) is only in the machine file. In served settings it makes Claude Code ask the user to approve them before an interactive session starts.
- An AI Studio from before 2.4 has no `/x` routes and answers them with 200 and its web page. Neither agent runs without a policy then: Claude Code does not start, and Codex does not start without a valid copy (2.3.3 with Claude Code 2.1.358 and Codex 0.180.0).
- Every sign-in URL in a managed file carries `BASE_PATH`. Codex does not find the OAuth metadata under a base path, so its file always names the OAuth URLs.

## Policy status

`policy_clients` (schema 90, `models/policy_client.go`) has one row per sign-in, keyed by the token family: the policy its last token was issued with, the one it was last served, how (`managed_settings`, `policy_helper` or `config_bundle`) and when. `GET /api/v1/policy-clients` compares that with what is assigned now (`services/policy_client_service.go`). It needs `policy-packs:read` and `users:read`.

- It is for the administrator's view only. Nothing decides access, or the policy recorded with a request, by it. A failed write fails no sign-in and no fetch.
- A fetch that changes nothing is written at most every 5 minutes.
- A client counts as behind when it got a token an hour or more after its first one with a policy that it still has not been served, and the longer of an hour and the token's lifetime, plus 15 minutes, has passed since that first one.
- `reported_etag` is what the client says it has. It is only shown; the state does not depend on it.
- A row goes with its sign-in and with its user.

## Tests

- **Golden files** per emitter and client version in `testdata/`, checked against the agents' published schemas where there is one.
- The client behavior above comes from runs of the real clients: Claude Code 2.1.355 and 2.1.358, and Codex 0.173.0, 0.179.0 and 0.180.0, on Linux.
