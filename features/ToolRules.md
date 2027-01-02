# Tool Rules (TAS-109, Enterprise)

The section `tool_rules` of a [coding agent policy](./CodingAgentPolicies.md): rules that AI Studio's own check on the developer's machine evaluates before an agent uses a tool. AI Studio signs and serves them and stores the decisions. The check is `tyk-ai hook`, which the machine files for Claude Code and Codex run before each tool call. User documentation: [Tool Rules](../docs/site/docs/coding-agent-tool-rules.md) and [Tool Rules on Developers' Machines](../docs/site/docs/coding-agent-tool-rules-machines.md).

## Parts

| Part | Where |
|---|---|
| Rule grammar | `pkg/agentpolicy/permission`, shared with `permissions` |
| Evaluation, and the signed bundle | `pkg/agentpolicy/toolrule`: no I/O, only the standard library and `permission`, so that a command line client can embed it |
| Bundles, keys, decisions, retention | `services/toolrules` |
| The hook: events of the agents, rules in force, answers, queue | `cmd/tyk-ai/internal/hook`; fetching and uploading in `cmd/tyk-ai/hook.go` |
| The hook in the agents' settings, and its warnings | `pkg/agentpolicy/emit/toolhook.go` |
| The starting rules (seed) and the scripts of the machine packs | `toolrules.Seed`; `enterprise/features/mdm_packs` |
| API | `api/tool_rules_handlers.go`, `api/upload_limiter.go` |
| UI | `components/agent-policies/toolRules.js` and `PolicyForm.js`, `pages/ToolDecisions.js`, `components/coding-agents/DecisionRetention.js` (below `ui/admin-frontend/src/admin`) |
| Tables | `tool_decisions` (on Postgres one partition for each UTC day), `tool_decision_settings`, `policy_signing_keys` |

## Rules

- **Deny beats ask, ask beats allow.** A deny or ask rule counts if it matches any part of a call. An allow rule needs every part, and a command line that is understood in full. Codex takes an allow for a failed hook, so the hook only records it there and gives no answer (`Answer` in `answer.go`).
- **What can't be decided is a gap, never a silent pass.** The work for one call has a limit (`maxWork`); reaching it is a gap too. A gap blocks only with an enforced deny rule that has `on_unavailable: deny`.
- **Bundles** (`GET /x/{agentType}/tool-rules/bundle`) are signed with Ed25519 and valid for 7 days. Without an assigned policy the bundle has no rules; every doubt is an error, on which a client keeps what it has. A bundle names all public keys, also the next one, so that clients know it before it signs.
- **The hook decides without network or keychain,** within 1 second of its start (`Budget`). If that runs out before the call is read, nothing is recorded, and the call is blocked only if the seed has a rule with `on_unavailable: deny`, whatever that rule is about. Exit code 2 always denies, so nothing else may end with it. A failure is another exit code, which blocks the call only if the settings say so, and they do if a rule has `on_unavailable: deny`.
- **Which rules are in force** (`load` in `rules.go`): a valid bundle that is not older than the seed. With none in the cache, or an older one, all rules of the seed. With an expired or invalid one, only the fail-closed rules of the seed. The user can write to the cache, so nothing in it counts without a signature.
- **A bundle is fetched** by a detached `tyk-ai hook --sync` after a login, at a session start, and by a tool call if the last sync is more than an hour ago. It counts only for the sign-in it was fetched with; after another one, the seed applies until the next fetch. `tyk-ai logout` deletes the bundle, but not the queue: waiting decisions are uploaded only as the user who made them, and those made without a sign-in as whoever signs in next for that agent. If Studio doesn't say who the user is (`user` in the answer to the sign-in), they belong to the sign-in instead.
- **The queue** holds 4 MB. When it is full, calls without a rule go first, then allowed ones. Only a sync makes this room (`MakeRoom`). Without one the queue grows to 6 MB, after which the hook only counts new decisions, whatever they are. A refused upload (`400 invalid_request`, or a 413 also from a proxy) is tried again in smaller parts. A decision that is refused on its own is given up only if Studio stores another one after that (`passOver` in `queue.go`), or else everything stays. The number of both goes to AI Studio as `dropped` and becomes the event `tool_rule.decisions_lost`, one a day for each user, agent, App and project.
- **The hook is only in machine files.** Served settings never have it, and never turn it off. The first tool rules of an assigned pack need new machine files (`FirstToolRulesNote`), and so does the first fail-closed rule for the case that the hook fails (`FailsClosedLater`).
- **Decisions** (`POST /x/{agentType}/tool-rules/decisions`, up to 500) never have a command, a path or arguments: there is no field for them. Who made one comes from the token. A decision that is sent again is stored once. `tool_call_id` and `turn_id` are optional and the client's word (`services/toolrules/callids.go`): an ID that is missing or doesn't fit is stored as empty and never refuses a decision or its batch. They never change an outcome, a count or an event. The hook sends Claude Code's `tool_use_id` and `prompt_id`, Codex's `tool_use_id` and `turn_id`, and Grok Build's `tool_use_id`. The limits are 3,000 decisions and 60 uploads a minute for each user and replica.
- **Retention:** 30 days, or 1 to 365 as set by a full administrator (`PUT /tool-decision-settings`, audited). Postgres drops whole days; SQLite deletes in batches every 10 minutes.
- **Lists by rule** use an index on `(pack_id, rule_id, decided_at)`. On Postgres their transaction sets `plan_cache_mode`, so that a generic plan can't miss it. A list ends after 20 seconds with a 503.
- **`mcp.mode: log_only`:** the emitters then write no MCP lists for the agent, only the hook (`emit.EnforcedMCP`, `Marker.MCPLogOnly`). The hook compares the server's name with the lists and records what they would have denied as rule `_mcp`.
- **Compliance events** count repeats within 10 minutes (`eventKey`, for each user: event type, pack, version and rule, agent type, App, project, tool kind, gap and UTC day). A user gets at most 50 events in that time; the rest go into one event for each type, agent and App. A client chooses the names of rules, so it must not be able to bury the events of others.
