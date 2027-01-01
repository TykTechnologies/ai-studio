---
section: upgrade
group: Schema
---
- **Schemas 101 to 104 and 110: coding-agent governance** (TAS-98, TAS-110, TAS-111). 101 adds the tables for it, such as those for tool decisions and integrity alerts, and nullable or defaulted columns on `filters`, `policy_clients`, `cluster_nodes` and `llm_chat_records`. 102, 103, 104 and 110 are for integrity alerts: two new tables, and columns on the tables for them and on `ledger_settings`. The tables for versions of tool definitions and instruction files and for their alerts stay empty until the context ledger is on.
- **With the context ledger on, a Microgateway also sends the names of instruction files,** without their folder, and keyed hashes of their content and path. See [Integrity Alerts](docs/site/docs/coding-agent-integrity-alerts.md#what-is-stored).
