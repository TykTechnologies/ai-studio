---
section: upgrade
group: Schema
---
- **Schema version 52** adds the `llm_rate_limit_rules` and `rate_limit_settings` tables and `llms.rate_limit_rules_version` (default 0). The change is additive: older builds can still read the database. The edge database gains `llms.rate_limit_rules`.
