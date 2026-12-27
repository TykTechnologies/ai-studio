---
section: new
group: AI Portal
---
### Agents in the portal

The portal menu has an **Agents** page (TAS-84). It lists the agents a user owns and, in the Enterprise Edition, the agents in the projects they are an active member of or hold a role on: agents the project owns and its agent members, including removed ones, shown as revoked. A suspended or removed membership shows none of that project's agents, whatever the user's role. Another user's agent whose spend is only charged to a project, without being a member, is never shown. Each agent shows its owner (you, or its project), agent type, status, spend this period against its allocation, and when it was last seen: its latest model, tool or MCP call in the last 90 days. The admin **Agents** list now counts MCP calls made through a Tyk Gateway in last seen too. The list can be filtered by owner, project, status and agent type. An agent's page adds its project, minimum assurance and the identities bound to it: identifiers such as a credential ID, token client or SPIFFE ID, never a secret. For each identity it shows the [assurance level](docs/site/docs/agent-identity.md#assurance-of-each-identity) that a call signed in with it gets, as the admin page does. The owner and the Leads of a project the agent is in manage it. Everyone else sees it read-only. Spend is recorded in the Enterprise Edition only; the Community Edition shows a dash.

An agent's page also lists what it can reach: models, tools, data sources and MCP servers, and who governs access to each MCP server. When an identity provider alone governs everything the agent can reach, the page offers no **Suspend** and points to the identity provider instead. See [Agents](docs/site/docs/agent-identity.md#agents).

`GET /common/agent-identities` returns the caller's agents. It filters by `scope` (`own` or `project`), `project_id`, `status` (`active`, `suspended`, `revoked` or `awaiting_approval`) and `agent_type`, and pages with `page` and `page_size` (at most 100). `GET /common/agent-identities/{id}` returns one agent with its bindings. An agent the caller cannot see answers 404. Neither route is the Managed Agents plugin API under `/common/agents`.
