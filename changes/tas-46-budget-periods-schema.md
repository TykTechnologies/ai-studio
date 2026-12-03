---
section: upgrade
group: Schema
---
- **Schema version 53 adds `budget_period`** (default `''`, which is monthly) to the App, LLM and team budget tables (TAS-46). The change is additive: older builds can still read the database (`MinReaderSchemaVersion` is unchanged), and existing budgets keep working as before. Edge databases get `budget_period` on Apps and LLMs and `budget_start_date` on LLMs.
