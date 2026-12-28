---
section: upgrade
group: Gateway
---
- **Vertex: start a price backfill on the day after the upgrade** of Studio and all Microgateways (days are in UTC). Vertex usage records from before that still include the cached tokens in the prompt tokens, so a backfill over them can charge those tokens twice.
