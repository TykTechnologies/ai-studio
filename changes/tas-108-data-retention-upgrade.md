---
section: upgrade
group: Deployment
---
- **Upgrade every AI Studio replica before you set a retention period** (TAS-108). 2.3 can't read the daily totals that replace deleted chat records. Nothing is deleted while a 2.3 replica runs, but replicas older than 2.2.1 aren't noticed. The upgrade itself deletes nothing. If you delete old rows of `llm_chat_records` with a job of your own, stop it before you set a period. See [Replicas and upgrades](docs/site/docs/data-retention.md#replicas-and-upgrades).
