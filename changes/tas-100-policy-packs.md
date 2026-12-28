---
section: new
group: Console and management API
---
### Policies for Claude Code and Codex

A **policy** describes what Claude Code and Codex may do: models, MCP servers, permissions, hooks, sandbox and more, in one document (TAS-100). AI Studio translates it into each agent's own settings. Under **Coding agents > Agent policies** you write a policy as a form or as JSON, preview each agent's settings and what the agent does not enforce, publish versions, roll back, and assign a policy to an agent type, a project, or an agent type in a project. The management API is `/api/v1/policy-packs` and `/api/v1/policy-assignments`, with a `policy-packs` permission. Only a full administrator can assign a policy.

An allowed MCP server can have a name together with a URL or a command. Codex checks both, Claude Code only the URL or command. Denied MCP server names can contain spaces, such as `claude.ai Slack`.

In the Enterprise Edition a section can be **locked**, so that the user cannot change it, and you can download the files that put a policy on managed macOS, Windows and Linux machines. With `MDM_SIGNING_CERT_PATH` and `MDM_SIGNING_KEY_PATH`, AI Studio signs the macOS profiles. Publishing, rolling back and assigning appear under their own names in the audit trail. Deleting a project also removes its policy pack assignments.

**Coding agents > Policy status** shows which policy version each sign-in of Claude Code and Codex was last served, and whether it is the assigned one (TAS-102, Enterprise Edition; `GET /api/v1/policy-clients`).

See [Coding Agent Policies](docs/site/docs/coding-agent-policies.md).
