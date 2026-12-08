---
section: upgrade
group: Spend anomalies
---
- **Switching on spend anomaly detection backfills 35 days of hourly spend from existing analytics.** With `SPEND_ANOMALIES_ENABLED=true`, the leader replica rolls up the chat records of the last 35 days into hourly totals per App, LLM, team and the organization, newest day first, in the background: at most 20 seconds of work a minute, so start-up does not wait for it. It reads those 35 days of chat records once and writes one row per scope, currency and hour with spend. Detection waits for it: the first evaluation finishes the backfill before judging anything, and the detector reports itself as warming up until then. Because the backfill uses existing history, scopes with three weeks or more of spend history get normal-confidence baselines straight away. A price recalculation runs the backfill again.
