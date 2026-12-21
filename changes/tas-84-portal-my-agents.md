---
section: new
group: AI Portal
---
### Agents in the portal

The portal menu has an **Agents** page (TAS-84). It lists the agents a user owns and, in the Enterprise Edition, the agents owned by the projects they are an active member of or hold a role on. It never shows another user's agent, even one charged to a project the user is in. Each agent shows its owner (you, or its project), agent type, status, spend this period against its allocation, and when it was last seen. The list can be filtered by owner, project, status and agent type. An agent's page adds its project, minimum assurance and the identities bound to it: identifiers such as a credential ID, token client or SPIFFE ID, never a secret. The owner and the project's Leads manage an agent. Everyone else sees it read-only. Spend is recorded in the Enterprise Edition only; the Community Edition shows a dash.

`GET /common/agent-identities` returns the caller's agents. It filters by `scope` (`own` or `project`), `project_id`, `status` and `agent_type`, and pages with `page` and `page_size` (at most 100). `GET /common/agent-identities/{id}` returns one agent with its bindings. An agent the caller cannot see answers 404. Neither route is the Managed Agents plugin API under `/common/agents`.
