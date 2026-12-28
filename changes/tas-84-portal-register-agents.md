---
section: new
group: AI Portal
---
### Register, suspend and resume agents in the portal

On the portal **Agents** page, a user can now register an agent of their own (TAS-84). In the Enterprise Edition they can also register one in a project they lead, unless their membership of it is suspended or removed. An agent has one identity:

- **A generated key.** The key is shown once, when the agent is registered. That dialog closes only with **Done**. After that the portal shows no agent's key, whoever created the agent: not on the agent's page and not in the Apps lists. The key stays off until the agent is approved.
- **An identity provider client.** This is an enabled token issuer's tenant and client ID. It waits for an administrator in the token approvals, as a pending agent member when the agent is in a project. A client already bound to an App is refused. Identity provider clients need the Enterprise Edition.
- **A SPIFFE ID** (Enterprise Edition). Only an administrator can approve it. A SPIFFE ID already bound to an App is refused.

Every agent registered in the portal waits for approval; no setting skips it. An agent with an identity provider client or a SPIFFE ID, and every agent in a project, is listed in the token approvals. An agent outside a project with a generated key is not in that list: an administrator finds it on the **Agents** page, with the status **Awaiting approval**. Every agent is approved or rejected on its page there. Rejecting an agent outside a project whose identity provider client or SPIFFE ID awaits approval deletes it, and its identity is free again. Rejecting any other agent revokes it.

A standalone agent can reach no models, tools or data sources until an administrator grants them; approving it is not enough. Until an agent is approved, the list and its page show it as **Awaiting approval**, and the status filter lists it under that value only. The exception is an agent outside a project that was suspended before its approval: it shows as suspended until it is reactivated. Once it is approved, its owner, or a Lead of its project, can suspend and resume it.

While an agent's key is switched off, AI Studio's gateways refuse its calls, whichever identity they use. To stop an agent, suspend it: that also switches off its key, and resuming the agent switches the key back on, unless it was already off before. Suspending does not stop its calls to MCP servers whose access only the identity provider governs: block those in the identity provider. The key of a suspended agent cannot be switched on by hand (409): resume the agent instead.

An owner cannot undo an administrator's suspension. When an administrator suspends a standalone agent, even one its owner already suspended, the portal says so, offers no **Resume**, and answers a resume request with 409. Only an administrator can reactivate it. On an agent its owner suspended, the admin agent page offers **Block resume** to do this. A project's agent is held in the same way when someone with `projects` write suspends it: a Lead of the project cannot resume it. There is no **Block resume** for it.

The new routes are:

- `POST /common/agent-identities` registers an agent.
- `POST /common/agent-identities/{id}/suspend` and `POST /common/agent-identities/{id}/resume` suspend and resume one.
- `GET /common/agent-identity-issuers` lists the issuers a user can choose from.
- `GET /common/agent-identity-projects` lists the projects the user can register an agent in.
