---
section: new
group: Console and management API
---
### Try lists of MCP servers before they block anything

The lists of allowed and denied MCP servers in a coding agent policy can be recorded only (TAS-113). They then block nothing, and **Coding agents > Tool decisions** shows the calls that they would have stopped. This works for Claude Code and Codex, and with limits for Grok Build. It needs `tyk-ai` on the developers' machines, new files for managed machines, and one `tyk-ai login` for each agent. See [Tool Rules](docs/site/docs/coding-agent-tool-rules.md#only-record-the-lists-of-mcp-servers).
