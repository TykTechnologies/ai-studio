---
section: fixes
group: Console and management API
---
- **Usage and cost charts use UTC days** (TAS-108). On PostgreSQL, these daily charts were split by the time zone of the database session. If that wasn't UTC, daily figures can now differ from before; the total over a longer period doesn't. The Compliance overview still uses the session's time zone.
