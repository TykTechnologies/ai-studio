---
section: fixes
group: Console and management API
---
- **Charts use UTC days** (TAS-108). On PostgreSQL, daily charts were split by the time zone of the database session. If that wasn't UTC, daily figures can now differ from before; the total over a longer period doesn't.
