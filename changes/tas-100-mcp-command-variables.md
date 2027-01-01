---
section: upgrade
group: Console and management API
---
- **Policies with `${...}` in an MCP server's command** (TAS-100). This applies only if you already published coding agent policies with a development build. For Claude Code, the lists of allowed and denied MCP servers now leave out a command with `${...}`, as they do a URL. AI Studio refuses a policy that enforces a list of denied servers with such an entry, and no longer serves one that is already published, so Claude Code may not start. Before you update, write the value itself in the entry and publish the policy again. If you use the files for managed machines, download and install them again.
