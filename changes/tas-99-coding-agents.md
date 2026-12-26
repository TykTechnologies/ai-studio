---
section: new
group: Console and management API
---
### See what each coding agent and session costs

AI Studio now recognises Claude Code, Codex, OpenCode and Goose by the headers they send, and records the agent, its version and its session with every call (TAS-99). This works in both editions, on AI Studio's own gateway and on Microgateways, with Agent Call Tracing off.

**Coding agents → Coding sessions** shows the cost per agent type and per session, and the calls of each session. The proxy logs show the agent and session too, with the policy the agent was set up with, and you can filter by agent and session. The log export ignores these filters. The API is `GET /api/v1/analytics/coding-sessions`.

For Claude Code, turn on its gateway hint headers to see turns and compactions as well. See [Coding Agents](docs/site/docs/coding-agents.md).
