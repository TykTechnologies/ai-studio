---
section: new
group: Gateway
---
### Sign-in tokens in X-Api-Key (Enterprise)

On Anthropic endpoints, a hub-managed Microgateway now also accepts a coding tool's sign-in token in the `X-Api-Key` header, which is how GitHub Copilot CLI sends it. All checks are the same as for a bearer token, and App keys work as before. AI Studio's embedded gateway still refuses sign-in tokens, in either header. See [Agent identity](docs/site/docs/agent-identity.md#sign-in-tokens-from-coding-tools-enterprise).
