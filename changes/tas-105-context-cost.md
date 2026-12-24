---
section: new
group: Console and management API
---
### See what coding agents' context costs (Enterprise)

With the context ledger switched on, a coding session now shows what its context was made of and what each part cost (TAS-105). For every tool result you see its first cost and the cost of all later calls that sent it again. What guardrails flagged is listed on the session and on the tool call it belongs to. **Coding agents > Context cost** shows a whole period by agent type, category and tool.

Fixed rules look for probable waste: large tool results that are sent again and again, tool calls that repeat in a loop, prompt cache misses with their cause, MCP tools that are defined and never called, and expensive models for short questions. These insights are on the session's **Insights** tab, on the **Context cost** page, and in the API at `/api/v1/analytics/insights`. All waste figures are estimates.

See [Context Cost and Insights for Coding Agents](docs/site/docs/coding-agent-context-cost.md).
