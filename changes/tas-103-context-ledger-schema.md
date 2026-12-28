---
section: upgrade
group: Schema
---
- **Schemas 84, 87, 92 and 94: tables of the context ledger** (TAS-103 to TAS-106). New tables. In the Enterprise Edition, AI Studio fills the taxonomy tables with a starter taxonomy when it starts; the others stay empty until you switch the ledger on. 92 adds a namespace to two of the tables, 94 changes the one for what-if results. On PostgreSQL, `ledger_calls` and `ledger_blocks` are partitioned by day. In the Enterprise Edition, AI Studio creates and drops the partitions itself, also while the ledger is off, so its database user needs the right to create tables.
