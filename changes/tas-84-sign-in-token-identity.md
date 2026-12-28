---
section: new
group: Gateway
---
### Coding tools can call models with a sign-in token

Microgateways now accept sign-in tokens from coding tools on LLM endpoints (TAS-84, Enterprise). Each request is recorded with the user, the agent type and the policy pack, all verified. The token reaches the models of the App the user approved it for.

See [Sign-in tokens from coding tools](docs/site/docs/agent-identity.md#sign-in-tokens-from-coding-tools-enterprise).
