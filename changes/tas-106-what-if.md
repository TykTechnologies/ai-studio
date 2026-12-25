---
section: new
group: Console and management API
---
### Estimate what coding agents would have cost with something changed (Enterprise)

**Coding agents > What-if** calculates from recorded calls what they would have cost with another model, a daily or monthly budget, shorter tool results, another prompt cache lifetime, or without the MCP tools that nobody used (TAS-106). It works for a period or for single sessions, needs no call to a model, and changes nothing for your agents. Results are saved, and you can share them with everybody who can see the analytics. The API is at `/api/v1/analytics/what-if`.

All figures are estimates, and each change is calculated on its own.

See [What-if](docs/site/docs/coding-agent-context-cost.md#what-if).
