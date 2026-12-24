---
section: upgrade
group: Schema
---
- **Schema 91: `end_user` on agent trace spans** (TAS-126). A nullable column on `agent_trace_spans`, and a partial index that is built without locking the table. Existing rows are not rewritten. Older releases ignore both.
