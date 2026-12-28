---
section: upgrade
group: Guardrails and filters
---
- **Tool definition scanning reads Responses namespaces** (TAS-83). Guardrails that scan tool definitions (off by default) now read the tools Codex groups in namespaces, its MCP tools included. A flagged tool is removed from its namespace, and the request is blocked if no tool would be left. In a Responses request without message text, `tool_definitions.on_detect` now decides what happens to a flagged tool, not `on_detect`. A Responses request whose tool definitions repeat a key, or have a key in unusual case, is refused, as in the other formats. See [Guardrails](docs/site/docs/guardrails.md#tool-definitions).
