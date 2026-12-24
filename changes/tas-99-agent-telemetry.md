---
section: new
group: Gateway
---
### Coding agents in metrics and traces

The new metric `aistudio_agent_tokens_total` counts tokens by agent type, kind of call, vendor and token type (TAS-99). Existing metrics keep their labels. The gateway's request spans carry a coding agent's session, turn, sub-agent and kind of call.

See [Observability](docs/site/docs/observability.md#coding-agents-on-spans).
