---
section: fixes
group: Guardrails and filters
---
- **The goal of a tool call is the user's message on OpenAI's Chat Completions API too**. Guardrails that scan tool calls could send an application's `developer` message to the HTTP classifier as the user's goal. In the context of a tool call, it is now part of the system prompt, as on the Responses API, and is sent there only with `tool_calls.include_system`. Guardrails still inspect it as user text. See [Tool calls](docs/site/docs/guardrails.md#tool-calls).
