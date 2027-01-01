---
section: upgrade
group: Schema
---
- **The costs of earlier days are counted in the background after the upgrade** (TAS-116, Enterprise Edition). Schema version 111 adds two tables, `agent_spend_days` and `agent_spend_state`, and changes no others. Replicas from schema version 94 on can still use the database. AI Studio fills the tables from the calls of coding agents in the last 400 days, newest first and with breaks. Nothing waits for this. Until it is done, **Developer costs** says from which day on it is complete.
