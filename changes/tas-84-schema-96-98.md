---
section: upgrade
group: Schema
---
- **Schemas 96, 97 and 98: small additions** (TAS-102, TAS-107, TAS-106). AI Studio adds them on start: the columns `reuse_refused_at` and `replacement_until` on `refresh_tokens`, each with an index, an index on `llm_chat_records`, and the column `cache_write_1h_tokens` on four context ledger tables. The new columns are nullable. On PostgreSQL, the index on `llm_chat_records` is built without blocking writes. The minimum reader stays at 94.
