---
section: security
group: Gateway
---
- **AI Studio's embedded gateway refuses the key of a suspended or revoked agent** (TAS-84). Suspending or revoking an agent records the agent's status first, then switches its App's key off. Microgateways and AI Studio's key validation already refused by the agent's status. The embedded gateway checked only the key, so a key that failed to switch off kept working there for the suspended agent. It now answers 403 `agent_suspended`, as a Microgateway does, for the App's key sent as a bearer secret or as an API key, for an MCP OAuth token issued for the App, and for an auth plugin that names it (a host that embeds the gateway and sets its own auth hooks).
