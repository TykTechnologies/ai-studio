---
section: new
group: Console and management API
---
### Say which coding agents a project expects

A project can list the agent types its model calls should come from, such as Claude Code (TAS-107, Enterprise). Hub-managed Microgateways flag calls of other types. If you choose so, they refuse those whose type is verified by a sign-in token or the agent registry (`403 agent_type_not_expected`). Administrators and the project's Leads get one notification a day for each unexpected agent type, and a filter in the proxy logs finds the flagged calls. Set it on the project's **Settings** tab and push the configuration. Calls through AI Studio's own gateway are not checked, and older Microgateways ignore the setting.

With one project per coding agent, each agent has its own budget code, limit and allocations. See [A budget for each coding agent](docs/site/docs/projects-admin.md#a-budget-for-each-coding-agent).
