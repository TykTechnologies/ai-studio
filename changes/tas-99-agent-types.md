---
section: new
group: Console and management API
---
### A catalog of agent types

**Coding agents → Agent types** lists the built-in agent types, your own, and unknown clients seen in calls (TAS-99). For each you can set a minimum version and blocked versions. Calls of other versions are flagged, not stopped; a filter in the proxy logs finds them, with or without a session. Hub-managed Microgateways can recognise your own types by their `User-Agent`. The API is `/api/v1/agent-types`, with a new `agent-types` permission.

See [Agent types](docs/site/docs/coding-agents.md#agent-types).
