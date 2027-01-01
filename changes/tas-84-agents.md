---
section: new
group: Console and management API
---
### Agents: Apps with an identity of their own

An App can now be an **agent** (TAS-84): it has an owner, an agent type, a status and the credentials that identify it, next to an App's usual access, budget and rate limits. The **Agent identities** page lists every agent with its spend and when it was last seen. **Suspend** stops an agent on every connected Microgateway within a second or two, **Reactivate** brings it back, and **Revoke** is final. **Add agent** on that page creates one that stands on its own, and **Edit agent** changes its type and, in the Enterprise Edition, its minimum assurance.

An agent that waits for an administrator shows as **Awaiting approval**, which is also a value of the status filter. Its page offers **Approve** and **Reject**. An agent an administrator creates awaits approval until its key is switched on. Switching on the key of an agent that awaits approval needs the publish permission on Apps, as every approval of an agent does. An agent whose key was switched off by hand awaits approval again, so this applies to it too. `POST /api/v1/apps/{id}/reactivate` answers 409 for an agent that awaits approval.

In the Enterprise Edition an agent can also be a member of a project, with an allocation under the project's budget. A token authentication mapping can name a project, so an unknown client joins it as an agent that waits for approval.

See [Agent Identity](docs/site/docs/agent-identity.md).
