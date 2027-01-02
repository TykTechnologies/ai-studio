---
section: new
group: Console and management API
---
### Tool rules for coding agents

A coding agent policy can have tool rules (TAS-109, Enterprise Edition): which commands Claude Code and Codex may run, which files they may read or write, and which MCP tools they may call. AI Studio's own check, `tyk-ai hook`, applies them on the developer's machine before each call. A rule denies the call, makes the agent ask its user, or allows it. In Codex, a rule that asks denies the call, and an allow rule changes nothing. A rule in log-only mode only records, so you can try it first.

**Agents > Tool decisions** lists what the rules decided, with the user, the session and the rule, but never the command, the path or the arguments. Decisions are kept for 30 days, or 1 to 365 as you set it. Denied calls also appear on the Compliance page.

Each machine needs `tyk-ai`, new files for managed machines, and one `tyk-ai login` for each agent. Rules guard against accidents and injected instructions. They do not hold against a developer who sets out to avoid them.

See [Tool Rules](docs/site/docs/coding-agent-tool-rules.md) and [Tool Rules on Developers' Machines](docs/site/docs/coding-agent-tool-rules-machines.md).
