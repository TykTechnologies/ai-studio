---
section: fixes
group: Guardrails and filters
---
- **Guardrails read message roles the same way on OpenAI's Chat Completions and Responses APIs**. A `developer` message counts as user text for the guardrail's scope on both, in AI Studio and on edge gateways. With the scope `last_user` and tool-result scanning off, a `developer` message no longer takes the place of the user's last message. Filter scripts and trusted prompt templates see the same roles as before. See [Guardrails](docs/site/docs/guardrails.md).
