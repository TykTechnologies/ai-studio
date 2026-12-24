# Coding Agent Policies

One neutral policy document for Claude Code and Codex, compiled into each agent's own settings. **Jira:** TAS-100 (policies and compiler), TAS-101 (setup in the Portal), TAS-102 (served settings). **User docs:** `docs/site/docs/coding-agent-policies.md`, `docs/site/docs/coding-agent-setup.md`.

How agents are recognised, and the agent type catalog: [CodingAgents.md](CodingAgents.md).

## Parts

| Part | Where |
|---|---|
| Policy document: JSON Schema, parsing, canonical form and checksum | `pkg/agentpolicy` |
| Permission rule grammar | `pkg/agentpolicy/permission` |
| Packs, versions, assignments | `models`, `services/policy_pack_service.go`, `api/policy_pack_handlers.go` |
| Which pack applies | `models.ResolveAgentPolicy` |
| Emitter framework, and one emitter per agent | `pkg/agentpolicy/emit`, `emit/claudecode`, `emit/codex` |
| Preview, and the confirmation of what an agent does not enforce | `services/policy_preview.go` |
| Files for managed machines (Enterprise) | `services/policy_mdm_pack.go`, `services/mdmpack`, `enterprise/features/mdm_packs` |
| Setup in the Portal, for a project (Enterprise) or an App (Community) | `services/agent_setup.go`, `api/project_agent_setup_handlers.go`, `api/app_agent_setup_handlers.go` |
| `tyk-ai setup` and the policy helper | `cmd/tyk-ai` |
| Admin pages | `ui/admin-frontend/src/admin/pages/AgentPolic*.js`, `components/agent-policies` |
| The agents' own published schemas, pinned | `pkg/agentpolicy/vendorschema` |
| Settings endpoints under `/x/{agent-type}` | `services/managed_settings_service.go`, `api/managed_settings_handlers.go` |

## Rules

1. **Versions are immutable.** An assignment follows the pack's current version, so publishing and rolling back change the policy of everyone it is assigned to. `Assign`, `Publish`, `Rollback` and `Delete` lock the pack's row first.
2. **One pack applies.** Agent type in the project, then the project, then the agent type everywhere. Packs are never merged.
3. **An assigned pack that cannot be read is an error, never "no policy".** `ResolveAgentPolicy` does not fall back to a less specific assignment.
4. **Locks are Enterprise.** `ValidatePolicy` refuses them in the Community Edition with a `PolicyLockError` (402).
5. **"Locked" never claims more than the agent enforces.** Each emitter has a capability matrix per delivery (machine, served, user). What an agent cannot do is left out with a warning. If a locked rule is not enforced, publishing, rolling back, assigning and downloading answer 409 until the agent type is in `confirmed_agent_types`.
6. **The setup in the Portal never holds a key.** It names the environment variable for it. It says that it is not enforced.

## Deliveries

| Delivery | Result |
|---|---|
| `machine` | A file an administrator places |
| `served` | What AI Studio answers with, plus a machine file for what served settings cannot carry |
| `user` | A file in the user's own configuration: defaults only |

## Served settings

The agent's sign-in token decides the project and agent type. The status codes matter, because each client reads them differently:

| Case | Claude Code, `GET /x/claude-code/managed/settings` | Codex, `GET /x/codex/codex/config/bundle` |
|---|---|---|
| No pack is assigned | 204: runs without a policy | 200 with an empty bundle: without a copy, Codex does not start on any error |
| The policy cannot be read or compiled | 500: no session starts | 500: does not start without a valid copy |
| The token is not valid | 401 | 401 |
| Unchanged | 304, by `ETag` | Not used: Codex sends no `If-None-Match` |

- Never answer Claude Code with 404 while a policy may be in force: it would drop the policy it has.
- Claude Code asks at every start and about once an hour. Codex keeps a copy for one hour and does not ask before it expires.
- The assignment is looked up for the token's project on every request. The compiled version is cached in memory by agent type, pack, version, checksum, and the Studio and sign-in URLs, because a version never changes. What an agent does not follow is logged once, when a version is first served.
- The pinned certificate check (`NODE_TLS_REJECT_UNAUTHORIZED`) is only in the machine file. In served settings it makes Claude Code ask the user to approve them before an interactive session starts.
- Every sign-in URL in a managed file carries `BASE_PATH`. Codex does not find the OAuth metadata under a base path, so its file always names the OAuth URLs.

## Tests

- **Golden files** per emitter and client version in `testdata/`, checked against the agents' published schemas where there is one.
- The client behavior above comes from runs of the real clients: Claude Code 2.1.355, and Codex 0.173.0 and 0.179.0, on Linux.
