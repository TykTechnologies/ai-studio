---
section: new
group: Console and management API
---
### Find agent traces by user and acting agent

**Agent traces** has two new filters under **More filters**: **User**, the user an agent acted for, and **Acting agent** (TAS-138, Enterprise Edition). Both match the whole value. In the API they are `on_behalf_of`, in the body of `POST /api/v1/agent-tracing/sessions/query` only, and `acting_agent`. See [Reading traces](docs/site/docs/agent-tracing.md#reading-traces).
