---
section: upgrade
group: Schema
---
- **Schema 80 and 83: coding agents** (TAS-99). New tables for agent types and sessions, among others, and new nullable columns on `llm_chat_records`. The changes are additive, and the oldest schema version that can read the database stays 77.
