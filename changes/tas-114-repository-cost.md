---
section: new
group: Console and management API
---
### See what coding agents cost per repository

Clients can now name the repository and revision they work on, with the headers `X-Tyk-Vcs-Repository`, `X-Tyk-Vcs-Type` and `X-Tyk-Vcs-Revision` (TAS-114). **Coding agents → Coding sessions** then shows the cost by repository, in both editions and with Agent Call Tracing off. `GET /api/v1/analytics/repository-usage` returns the same figures, and `GET /api/v1/analytics/session-usage` the usage of one session, repository or revision.

Coding agents don't send these headers by themselves, and AI Studio doesn't verify them. Credentials in an address are removed before it is stored. Microgateways need this version too. See [Cost by Repository](docs/site/docs/coding-agent-repository-cost.md) for the setup of Claude Code and Codex, and for the limits.
