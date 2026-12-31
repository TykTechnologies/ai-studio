---
section: upgrade
group: Guardrails and filters
---
- **Tool definition scanning reads Responses namespaces** (TAS-83). Guardrails that scan tool definitions (off by default) now read the tools Codex groups in namespaces. That includes its MCP tools only with models for which Codex sends their definitions: Codex CLI 0.180.0 does with `gpt-5.4`, but not with `gpt-5.6-luna`, where they are not scanned. Allow only MCP servers that you have checked, for example with a coding agent policy. A flagged tool is removed from its namespace, and the request is blocked if no tool would be left. In a Responses request without message text, `tool_definitions.on_detect` now decides what happens to a flagged tool, not `on_detect`. A Responses request whose tool definitions repeat a key, or have a key in unusual case, is refused, as in the other formats. See [Guardrails](docs/site/docs/guardrails.md#mcp-tools-of-coding-agents).
