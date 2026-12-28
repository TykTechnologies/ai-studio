---
section: new
group: Gateway
---
### An agent acting for a user reaches only what both may reach

When an agent's token names a user, a Microgateway now serves only what the agent's App is granted **and** the user's groups allow (TAS-84, Enterprise). Anything else is refused with 403 `subject_not_entitled`. **Effective permissions** on the agent's page previews the result for any user.

See [What an agent may reach for a user](docs/site/docs/agent-identity.md#what-an-agent-may-reach-for-a-user).
