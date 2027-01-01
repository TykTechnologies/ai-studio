---
section: new
group: Console and management API
---
### Alerts for changed tools and hidden text in coding agents

AI Studio can tell you when the definition of a tool that a coding agent sends changes after you approved it (TAS-110, TAS-111, Enterprise Edition). It also alerts when a tool definition or an instruction file such as `CLAUDE.md` or `AGENTS.md` hides text from people, and when an instruction file changes during a session. Harmless edits open such an alert too, for example after a `git pull`, unless you approved the version before. The new page **Agents > Integrity alerts** shows the reason and the sessions. If agent tracing captured the text and you may read it, you also see what changed.

It needs the context ledger, which is off by default, and calls through a hub-managed Microgateway. Instruction files are checked for Claude Code and Codex. With some models, Codex doesn't send the definitions of its MCP tools to the gateway, and changes to those tools then open no alert. It only alerts and blocks nothing. The texts are neither sent to AI Studio nor stored for this. See [Integrity Alerts](docs/site/docs/coding-agent-integrity-alerts.md).

Webhook targets can subscribe to `agent.governance.integrity_alert.opened`; `agent.governance.*` subscribes to every governance event. Messages name users and Apps by ID only. Names that come from the server or repository in question have line breaks and invisible characters replaced in the message text. See [Webhooks](docs/site/docs/webhooks.md).
