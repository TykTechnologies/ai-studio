---
section: upgrade
group: Schema
---
- **Schema version 56 adds projects** (TAS-78). It adds new tables: `projects`, `project_assets`, `project_members`, `project_invites`, `project_roles` and `project_settings`. It also adds nullable or defaulted columns:
  - `project_id` and `managed_by_project` on Apps;
  - `kind`, `user_id` and `suspended_reason` on credentials;
  - `default_project_id` on users;
  - `project_id`, `budget_code`, `request_id` and `source` on LLM chat records (indexed by project and time, and by request ID);
  - `project_id` on proxy logs, native resources and chat history records.

  The change is additive, so older builds can still read the database (`MinReaderSchemaVersion` is unchanged). During a rolling upgrade, records written by older replicas carry no project, request ID or source. An App saved by an older replica keeps its project.
