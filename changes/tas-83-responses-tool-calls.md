---
section: new
group: Guardrails and filters
---
### Response guardrails read Responses tool calls

With `tool_calls.scan` on, response guardrails read every Responses tool call the client acts on, whole and streamed (TAS-83). This includes tool search, shell, local shell, patch and computer calls. Tools OpenAI has already run (web search, file search, code interpreter, image generation) are not covered. See [Guardrails](docs/site/docs/guardrails.md#tool-calls).
