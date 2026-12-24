---
section: security
group: Guardrails and filters
---
- **Response guardrails read every Responses tool call the client acts on** (TAS-83). With `tool_calls.scan` on, they now also read tool search, shell, local shell, patch and computer calls, and any call type OpenAI adds later, whole and streamed. Tools OpenAI has already run (web search, file search, code interpreter, image generation) are not covered. A streamed answer that holds only a tool call is no longer refused as unreadable. See [Guardrails](docs/site/docs/guardrails.md#tool-calls).
