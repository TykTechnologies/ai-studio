---
section: upgrade
group: Schema
---
- **Schemas 101 to 104 and 107: integrity alerts** (TAS-110, TAS-111). New tables for the versions of tool definitions and instruction files, their alerts, and tools that are not watched, and a column on `ledger_settings`. They stay empty until the context ledger is on.
- **With the context ledger on, a Microgateway also sends the names of instruction files,** without their folder, and keyed hashes of their content and path. See [Integrity Alerts](docs/site/docs/coding-agent-integrity-alerts.md#what-is-stored).
