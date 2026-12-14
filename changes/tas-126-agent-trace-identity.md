---
section: fixes
group: Console and management API
---
- **Agent traces keep who a call was for and the agent that made it** (TAS-126). When the gateway authenticated a call with a delegated token (RFC 8693 `sub` and `act.sub`), the trace dropped the subject and actor the gateway had recorded. Spans and sessions now store them as `on_behalf_of` and `acting_agent`. They show next to the user in the session detail and on each span, appear in JSON v1 exports, and go to OTel exporters as `user.id` (hashed by default, under `AGENT_TRACING_EXPORT_USER_ID_MODE`) and `tyk.identity.actor.id`. An end-user erasure now also removes sessions with calls made on that user's behalf. Enterprise. See [Agent Call Tracing](docs/site/docs/agent-tracing.md#sessions).
