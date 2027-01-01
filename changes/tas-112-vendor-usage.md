---
section: new
group: Console and management API
---
### Import what vendors report about coding agents

Coding agents that aren't pointed at AI Studio don't show up in its analytics. On the new page **Agents > Vendor usage** (TAS-112, Enterprise Edition), you add a connector with a key of the vendor. AI Studio then imports use and cost for each person or key, once a day, starting with the last 30 days. There are connectors for Anthropic (Claude Code), the OpenAI API, ChatGPT workspaces (Codex), GitHub Copilot and Grok Build.

The connectors for ChatGPT workspaces and Grok Build were made from the vendors' documentation and have not been checked with a real account. For GitHub Copilot, the connection is checked with a live GitHub organization. The amounts follow GitHub's documentation and have not yet been compared with real Copilot use.

The figures can name people without an AI Studio account. They count toward no budget and are kept apart from the calls through the gateway. See [Vendor Usage](docs/site/docs/coding-agent-vendor-usage.md) for the keys you need and for what each vendor leaves out.
