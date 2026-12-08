---
section: upgrade
group: Schema
---
- **Schema version 55 adds the spend anomaly tables** `spend_rollup_hours`, `spend_anomaly_exclusions`, `spend_anomaly_state`, `spend_anomalies`, `spend_anomaly_outbox`, `spend_anomaly_mutes` and `spend_anomaly_settings`, and `group_owners` for team owners (TAS-64). The change is additive: older builds can still read the database (`MinReaderSchemaVersion` is unchanged) and ignore the new tables. Team owners that an older build removes from a team stay in `group_owners`.
