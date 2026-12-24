---
section: new
group: Gateway
---
### Require a stronger identity for an LLM or data source

An LLM or data source can set a minimum assurance level, require a verified user, limit the length of a delegation chain and require an authentication context such as multi-factor sign-in (TAS-84, Enterprise). A request that falls short is refused with an error code that says why. Upgrade your Microgateways first: AI Studio refuses to save the requirements while an older one that would receive the resource is connected.

See [Identity requirements](docs/site/docs/agent-identity.md#identity-requirements-enterprise).
