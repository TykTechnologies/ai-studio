---
section: new
group: Console and management API
---
### Policy packs for coding agents

A **policy pack** describes what coding agents such as Claude Code, Codex and OpenCode may do: models, MCP servers, permissions, hooks, sandbox and more, in one document (TAS-100). You publish versions, roll back to an earlier one, and assign a pack to an agent type, a project, or an agent type in a project. This release has the management API (`/api/v1/policy-packs` and `/api/v1/policy-assignments`) and a `policy-packs` permission.

In the Enterprise Edition a section can be **locked**, so that the user cannot change it. Publishing, rolling back and assigning appear under their own names in the audit trail. Deleting a project also removes its policy pack assignments.

See [Coding Agent Policies](docs/site/docs/coding-agent-policies.md).
