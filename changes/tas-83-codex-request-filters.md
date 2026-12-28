---
section: fixes
group: Guardrails and filters
---
- **Codex works on an LLM with request filters** (TAS-83). Codex CLI 0.179 puts its tools in input items that request filters did not know, so every request was refused. MCP tools that Codex finds by searching (with `gpt-5.5`, for example) work too: the search's arguments are screened like any tool call. See [Guardrails](docs/site/docs/guardrails.md#tool-definitions).
