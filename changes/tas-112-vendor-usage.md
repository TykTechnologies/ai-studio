---
section: new
group: Console and management API
---
### Import what vendors report about coding agents

Coding agents that aren't pointed at AI Studio don't show up in its analytics. On the new page **Coding agents → Vendor usage** (Enterprise), you add a connector with a key of the vendor (TAS-112). AI Studio then imports use and cost for each person or key, once a day, starting with the last 30 days. There are connectors for Anthropic (Claude Code), the OpenAI API and ChatGPT workspaces (Codex). The one for ChatGPT workspaces was made from OpenAI's documentation and has not been checked with a real workspace.

The figures can name people without an AI Studio account. They count toward no budget and are kept apart from the calls through the gateway. See [Vendor Usage](docs/site/docs/coding-agent-vendor-usage.md) for the keys you need and for what each vendor leaves out.
