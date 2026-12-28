---
section: new
group: Gateway
---
### An agent can name the user it acts for

A full administrator can allow an agent to name its user in the `X-Tyk-User-Id` header, and say which users it may name (TAS-120). Microgateways then record the user as asserted. The name gives the agent none of that user's access, but it is enough for an LLM or data source that requires a verified or asserted user.

A name from anyone else is ignored and recorded as declared, so nothing is refused after an upgrade. Set `GATEWAY_ON_BEHALF_OF_HINT=reject` on your Microgateways to refuse such requests instead. In the Enterprise Edition the audit trail records ignored and refused names, and changes to who an agent may name.

See [Let an agent name the user it acts for](docs/site/docs/agent-identity.md#let-an-agent-name-the-user-it-acts-for).
