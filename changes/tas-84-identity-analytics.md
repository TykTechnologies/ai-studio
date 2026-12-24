---
section: new
group: Console and management API
---
### See who each request was for, and which agent made it

Proxy logs, chat records and tool call records now store the identity behind each request: the user, the agent, the agent type and how strongly each was proven (TAS-84). `GET /api/v1/analytics/identity-usage` reports spend and tokens per agent, user or agent type. The gateway's request spans carry the same values as `tyk.identity.*` attributes, and on hub-managed Microgateways `user.id` in the same mode as AI Studio (Enterprise).

See [Agent Identity](docs/site/docs/agent-identity.md#identity-in-analytics).
