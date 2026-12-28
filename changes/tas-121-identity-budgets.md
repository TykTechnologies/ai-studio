---
section: new
group: Gateway
---
### Budgets per signed-in user and per agent type

A new **Identity budgets** page limits what a user spends across all Apps and projects, and what the agents of one type spend (TAS-121, Enterprise). Microgateways refuse requests once such a budget is spent.

An agent type's budget limits signed-in and registered agents, not everything a tool spends. A coding agent that uses a personal key, a project member's key or an ordinary App key does not count, and neither do requests through AI Studio's own gateway. For those, use the App's budget. Microgateways from before this release don't enforce these budgets, so upgrade them first.

A restarted Microgateway counts on from the spend it has stored for these budgets and for LLM budgets, also while AI Studio can't be reached.

See [Budgets per User and per Agent Type](docs/site/docs/budgeting.md#budgets-per-user-and-per-agent-type-enterprise).
