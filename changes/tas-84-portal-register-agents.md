---
section: new
group: AI Portal
---
### Register, suspend and resume agents in the portal

On the portal **Agents** page, a user can now register an agent of their own (TAS-84). In the Enterprise Edition they can also register one in a project they lead, provided their membership is active. An agent has one identity:

- **A generated key.** The key is shown once, when the agent is registered, and never again: the agent's page and the Apps lists do not show it. The key stays off until an administrator activates it. Every agent registered in the portal waits for this approval; no setting skips it. This identity is for agents the user owns.
- **An identity provider client.** This is an enabled token issuer's tenant and client ID. It waits for an administrator in the token approvals, as a pending agent member when the agent is in a project. A client already bound to an App is refused. Identity provider clients need the Enterprise Edition.

SPIFFE IDs are not available yet. Until an agent is approved, the list and its page show it as **Awaiting approval**. Its owner, or a Lead of its project, can suspend and resume it. Resuming never approves an agent that is waiting.

The new routes are:

- `POST /common/agent-identities` registers an agent.
- `POST /common/agent-identities/{id}/suspend` and `POST /common/agent-identities/{id}/resume` suspend and resume one.
- `GET /common/agent-identity-issuers` lists the issuers a user can choose from.
- `GET /common/agent-identity-projects` lists the projects the user can register an agent in.

A token client binding now needs a tenant ID.
