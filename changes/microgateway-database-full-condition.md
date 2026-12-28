---
section: fixes
group: Gateway
---
- **A full database no longer looks as if it comes and goes.** A Microgateway whose database had no room left could log "no room left" and "has room again" in turns, several times a second, although it still stored no analytics rows. `database_full` in `/ready` and the metric `microgateway_database_full` changed with it. This happened when the database could still update existing rows, for example on PostgreSQL with a full volume. The gateway now reports one condition until it can store again. After you make room, an idle gateway can still report it until the next request it records.
