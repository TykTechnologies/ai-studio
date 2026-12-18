---
section: upgrade
group: Schema
---
- **Schema 64: `on_behalf_of` and `acting_agent` on agent trace sessions and spans** (TAS-126). Two nullable columns on `agent_trace_sessions` and `agent_trace_spans`, added on start. Older releases ignore them, but their end-user erasure does not match `on_behalf_of`. Traces stored before the upgrade have no values.
