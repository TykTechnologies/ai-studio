---
section: upgrade
group: Gateway
---
- **Vertex: don't recalculate or backfill prices over history from before the upgrade of Studio and all edges**; for a backfill, start the date range on the day after the upgrade (days are in UTC). Vertex usage records from before the upgrade keep their token counts, and their prompt tokens still include the cached ones, so new prices can bill the cached tokens of these records twice.
