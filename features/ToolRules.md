# Tool Rules (TAS-109, Enterprise)

The section `tool_rules` of a [coding agent policy](./CodingAgentPolicies.md): rules that AI Studio's own check on the developer's machine evaluates before an agent uses a tool. AI Studio signs and serves them and stores the decisions. No emitter puts the check into an agent's settings yet (`emit.NoToolRules`). User documentation: [Tool Rules](../docs/site/docs/coding-agent-tool-rules.md).

## Parts

| Part | Where |
|---|---|
| Rule grammar | `pkg/agentpolicy/permission`, shared with `permissions` |
| Evaluation, and the signed bundle | `pkg/agentpolicy/toolrule`: no I/O, only the standard library and `permission`, so that a command line client can embed it |
| Bundles, keys, decisions, retention | `services/toolrules` |
| API | `api/tool_rules_handlers.go`, `api/upload_limiter.go` |
| UI | `components/agent-policies/toolRules.js` and `PolicyForm.js`, `pages/ToolDecisions.js`, `components/coding-agents/DecisionRetention.js` (below `ui/admin-frontend/src/admin`) |
| Tables | `tool_decisions` (on Postgres one partition for each UTC day), `tool_decision_settings`, `policy_signing_keys` |

## Rules

- **Deny beats ask, ask beats allow.** A deny or ask rule counts if it matches any part of a call. An allow rule needs every part, and a command line that is understood in full.
- **What can't be decided is a gap, never a silent pass.** The work for one call has a limit (`maxWork`); reaching it is a gap too. A gap blocks only with an enforced deny rule that has `on_unavailable: deny`.
- **Bundles** (`GET /x/{agentType}/tool-rules/bundle`) are signed with Ed25519 and valid for 7 days. Without an assigned policy the bundle has no rules; every doubt is an error, on which a client keeps what it has. A bundle names all public keys, also the next one, so that clients know it before it signs.
- **Decisions** (`POST /x/{agentType}/tool-rules/decisions`, up to 500) never have a command, a path or arguments: there is no field for them. Who made one comes from the token. A decision that is sent again is stored once. The limits are 3,000 decisions and 60 uploads a minute for each user and replica.
- **Retention:** 30 days, or 1 to 365 as set by a full administrator (`PUT /tool-decision-settings`, audited). Postgres drops whole days; SQLite deletes in batches every 10 minutes.
- **Lists by rule** use an index on `(pack_id, rule_id, decided_at)`. On Postgres their transaction sets `plan_cache_mode`, so that a generic plan can't miss it. A list ends after 20 seconds with a 503.
- **Compliance events** count repeats within 10 minutes (`eventKey`, for each user: event type, pack, version and rule, agent type, App, project, tool kind, gap and UTC day). A user gets at most 50 events in that time; the rest go into one event for each type, agent and App. A client chooses the names of rules, so it must not be able to bury the events of others.
