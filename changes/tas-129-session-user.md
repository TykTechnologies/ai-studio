---
section: new
group: Console and management API
---
### Agent sessions name the user a call was for

**User** in Agent Sessions is now the user the calls were made for, or else the end user the client declared (TAS-129). The App's owner is shown separately, as **App owner**, and the filter by that person has the same name. When the client named no agent, the list shows the acting agent. Proxy logs also show the OAuth client and the assurance level of a call, and keep long ids on one line.

See [Reading traces](docs/site/docs/agent-tracing.md#reading-traces).
