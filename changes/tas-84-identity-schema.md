---
section: upgrade
group: Schema
---
- **Schema 66, 67, 72, 76, 77 and 78: agent identity** (TAS-84). New columns on `apps`, `app_token_bindings`, `llms`, `datasources`, `project_members`, `token_auth_template_mappings` and the analytics tables, all nullable or with defaults. Two indexes on `llm_chat_records` are built without blocking writes on PostgreSQL. **Back up the database before you upgrade: you cannot go back to an earlier release without that backup.** The oldest schema version that can read the database is now 77. A 2.3 release refuses to start on it. The 2.3 release candidates, and 2.2 and earlier, do not check, so do not start them on it.
