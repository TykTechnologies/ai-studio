---
section: new
group: Console and management API
---
### Agents: Apps with an identity of their own

An App can now be an **agent** (TAS-84): it has an owner, an agent type, a status and the credentials that identify it, next to an App's usual access, budget and rate limits. The **Agents** page lists every agent with its spend and when it was last seen. **Suspend** stops an agent on every connected Microgateway within a second or two, **Reactivate** brings it back, and **Revoke** is final. **Add agent** on that page creates one that stands on its own, and **Edit agent** changes its type and minimum assurance.

In the Enterprise Edition an agent can also be a member of a project, with an allocation under the project's budget. A token authentication mapping can name a project, so an unknown client joins it as an agent that waits for approval.

See [Agent Identity](docs/site/docs/agent-identity.md).
