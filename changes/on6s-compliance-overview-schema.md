---
section: upgrade
group: Schema
---
- **Schema version 57 adds the partial index `idx_proxy_logs_window_code`** on `proxy_logs (time_stamp, response_code) WHERE deleted_at IS NULL`. It is additive. On Postgres it is built concurrently in the background (see the upgrade notes).
- **Schema version 59 adds `blocked` and `block_type` to `proxy_logs`, and `action` and `request_id` to `compliance_events`**, with the indexes `idx_compliance_events_action_time` and `idx_compliance_events_request_id`. The change is additive: older builds can still read the database (`MinReaderSchemaVersion` is unchanged). Rows that older builds write leave the new columns empty, and those rows are classified as before.
