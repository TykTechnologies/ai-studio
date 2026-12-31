---
section: fixes
group: Console and management API
---
- **Usage, cost and compliance charts use UTC days** (TAS-108). On PostgreSQL, the daily charts for usage and cost, and those of the Compliance overview, were split by the time zone of the database session. If that wasn't UTC, daily figures can now differ from before; the total over a longer period doesn't.
- **The filter events chart no longer hides a failed query** (TAS-108). If the daily counts can't be read, the Filter Events tab and the CSV export of the events now return an error. Before, the chart was empty.
