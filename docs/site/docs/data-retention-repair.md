# Repair a day of chat records

Use this page when a run of the [data retention](./data-retention.md) fails with `… needs a repair`. It shows how to find out what happened to the day, and how to release it, so that AI Studio can delete the day's remaining records.

::: danger These statements can destroy data
Releases A, B and C below change the database, and AI Studio then deletes chat records. **Only a backup can bring them back.** In the wrong case, they lose usage records for good, or leave totals wrong that could have been repaired.

- **Make a backup of the whole database first,** and check that you can restore it.
- **Stop if a condition doesn't hold,** or if a statement says that it changed nothing. Never leave a condition out to make it work.
- **The numbers can't prove the case.** Releases A and B are right if one thing went wrong with the day. If two things went wrong with similar records on the same day, the numbers can look the same, and a few requests are lost from the reports without a sign.
- **If you are in doubt, [contact support](#contact-support) first.** You can leave the day as it is until then. Only a total that is too low is urgent.
:::

## What happened

Before AI Studio deletes the chat records of a UTC day, it adds them up and stores the day's total. From then on, reports read the total and not the records. It also stores how many records it added up. Before each deletion, it checks that the records that are left and those it deleted make up that number. If they don't, it deletes nothing of that day:

> 2026-01-31 needs a repair, and none of its chat records are deleted until then: 5 were summed, 2 of them deleted, and 1 are left: …

Other days go on. The remaining records of this one stay longer than your period, and each run is reported as failed until the day is released.

| The message contains | Meaning | Reports |
|---|---|---|
| `the day was sealed with a total that is too low` | The day was added up without all of its records. **Urgent:** if one more record of that day arrives late, the total can't be repaired any more | Too low |
| `something else removed records of the day` | Something other than AI Studio deleted records, for example a clean-up job of your own. Find it and stop it | Right |
| `ids of records were given out again` | New records have IDs that were used before, or the clock of a server was far ahead | Lack the new records, if IDs were reused |
| `records that were deleted may have come back, from a backup` | The table `llm_chat_records` was restored, or records were copied back | Can count records twice |

If several days need a repair, the message has a part for each, separated by a semicolon and starting with the day. Read only the part for your day, also in the [runs](#runs).

The message names the most likely cause. Two problems on one day can look like a third, so check the numbers as well.

## 1. Read the numbers

The statements in this step only read, so AI Studio can keep running. Use `psql` on the primary, or the `sqlite3` shell. On SQLite, they read the whole table. With millions of records that can take minutes and slow AI Studio down, so choose a quiet time. Set the day of the message first:

::: code-group
```text [PostgreSQL]
\set day 2026-01-31
```

```text [SQLite]
.parameter set :day "'2026-01-31'"
```
:::

Keep the output. You need it to check the result.

### Numbers

::: code-group
```sql [PostgreSQL]
SELECT s.records, s.purged, COUNT(r.id) AS left_now,
       COUNT(r.id) FILTER (WHERE r.created_at > s.sealed_at) AS newer,
       (SELECT COALESCE(SUM(u.requests), 0) FROM usage_daily u WHERE u.day = s.day) - s.records AS late,
       (SELECT COUNT(*) FROM usage_daily_state l WHERE l.day > s.day) AS later_days,
       (SELECT COUNT(DISTINCT u.day) FROM usage_daily u WHERE u.day < s.day
          AND NOT EXISTS (SELECT 1 FROM usage_daily_state p WHERE p.day >= u.day AND p.day < s.day)) AS late_only_days,
       s.sealed_at
FROM usage_daily_state s
LEFT JOIN llm_chat_records r ON r.time_stamp >= CAST(:'day' || ' 00:00:00+00' AS timestamptz)
     AND r.time_stamp < CAST(:'day' || ' 00:00:00+00' AS timestamptz) + INTERVAL '24 hours'
     AND r.id <= s.through_id AND r.deleted_at IS NULL
WHERE s.day = CAST(:'day' AS date)
GROUP BY s.day, s.records, s.purged, s.sealed_at;
```

```sql [SQLite]
SELECT s.records, s.purged, COUNT(r.id) AS left_now,
       COUNT(r.id) FILTER (WHERE julianday(r.created_at) > julianday(s.sealed_at)) AS newer,
       (SELECT COALESCE(SUM(u.requests), 0) FROM usage_daily u WHERE u.day = s.day) - s.records AS late,
       (SELECT COUNT(*) FROM usage_daily_state l WHERE l.day > s.day) AS later_days,
       (SELECT COUNT(DISTINCT u.day) FROM usage_daily u WHERE u.day < s.day
          AND NOT EXISTS (SELECT 1 FROM usage_daily_state p WHERE p.day >= u.day AND p.day < s.day)) AS late_only_days,
       s.sealed_at
FROM usage_daily_state s
LEFT JOIN llm_chat_records r ON date(r.time_stamp) = :day
     AND r.id <= s.through_id AND r.deleted_at IS NULL
WHERE date(s.day) = :day
GROUP BY s.day, s.records, s.purged, s.sealed_at;
```
:::

- `records`, `purged` and `left_now` are the three numbers of the message: how many were added up, how many of those were deleted, and how many are left.
- `newer`: records that were stored after the day was added up. If IDs were reused, they are not in the total. If a server's clock was ahead, they are.
- `late`: records that AI Studio added to the total later.
- `later_days`: how many later days are already added up.
- `late_only_days`: how many days right before this one have a total made only of records that arrived late. It matters for B if `later_days` is 0.

### Groups

Compares what is left with what is in the total, for each combination of App, model, user and so on. It lists only differences: `more left` are records that are not in the total, `less left` are missing records, and `both` is some of each.

::: code-group
```sql [PostgreSQL]
WITH both_sides AS (
  SELECT r.app_id, r.llm_id, r.user_id, r.team_id, r.project_id, r.budget_code, r.vendor, r.name, r.currency, r.interaction_type,
         r.request_kind, r.service_tier, r.agent_id, r.identity_user_id, r.agent_type_id, r.agent_type_source,
         1 AS l, COALESCE(r.prompt_tokens, 0) + COALESCE(r.response_tokens, 0) AS lt, 0 AS t, 0 AS tt
  FROM llm_chat_records r JOIN usage_daily_state s ON s.day = CAST(:'day' AS date)
  WHERE r.time_stamp >= CAST(:'day' || ' 00:00:00+00' AS timestamptz)
    AND r.time_stamp < CAST(:'day' || ' 00:00:00+00' AS timestamptz) + INTERVAL '24 hours'
    AND r.id <= s.through_id AND r.deleted_at IS NULL
  UNION ALL
  SELECT app_id, llm_id, user_id, team_id, project_id, budget_code, vendor, name, currency, interaction_type,
         request_kind, service_tier, agent_id, identity_user_id, agent_type_id, agent_type_source,
         0, 0, requests, prompt_tokens + response_tokens
  FROM usage_daily WHERE day = CAST(:'day' AS date))
SELECT CASE WHEN SUM(l) > SUM(t) AND SUM(lt) >= SUM(tt) THEN 'more left'
            WHEN SUM(l) < SUM(t) AND SUM(lt) <= SUM(tt) THEN 'less left' ELSE 'both' END AS result,
       SUM(l) AS left_requests, SUM(t) AS total_requests, SUM(lt) AS left_tokens, SUM(tt) AS total_tokens,
       app_id, llm_id, user_id, team_id, project_id, budget_code, vendor, name, currency, interaction_type,
       request_kind, service_tier, agent_id, identity_user_id, agent_type_id, agent_type_source
FROM both_sides
GROUP BY app_id, llm_id, user_id, team_id, project_id, budget_code, vendor, name, currency, interaction_type,
         request_kind, service_tier, agent_id, identity_user_id, agent_type_id, agent_type_source
HAVING SUM(l) <> SUM(t) OR SUM(lt) <> SUM(tt)
ORDER BY 1 DESC;
```

```sql [SQLite]
WITH both_sides AS (
  SELECT r.app_id, r.llm_id, r.user_id, r.team_id, r.project_id, r.budget_code, r.vendor, r.name, r.currency, r.interaction_type,
         r.request_kind, r.service_tier, r.agent_id, r.identity_user_id, r.agent_type_id, r.agent_type_source,
         1 AS l, COALESCE(r.prompt_tokens, 0) + COALESCE(r.response_tokens, 0) AS lt, 0 AS t, 0 AS tt
  FROM llm_chat_records r JOIN usage_daily_state s ON date(s.day) = :day
  WHERE date(r.time_stamp) = :day
    AND r.id <= s.through_id AND r.deleted_at IS NULL
  UNION ALL
  SELECT app_id, llm_id, user_id, team_id, project_id, budget_code, vendor, name, currency, interaction_type,
         request_kind, service_tier, agent_id, identity_user_id, agent_type_id, agent_type_source,
         0, 0, requests, prompt_tokens + response_tokens
  FROM usage_daily WHERE date(day) = :day)
SELECT CASE WHEN SUM(l) > SUM(t) AND SUM(lt) >= SUM(tt) THEN 'more left'
            WHEN SUM(l) < SUM(t) AND SUM(lt) <= SUM(tt) THEN 'less left' ELSE 'both' END AS result,
       SUM(l) AS left_requests, SUM(t) AS total_requests, SUM(lt) AS left_tokens, SUM(tt) AS total_tokens,
       app_id, llm_id, user_id, team_id, project_id, budget_code, vendor, name, currency, interaction_type,
       request_kind, service_tier, agent_id, identity_user_id, agent_type_id, agent_type_source
FROM both_sides
GROUP BY app_id, llm_id, user_id, team_id, project_id, budget_code, vendor, name, currency, interaction_type,
         request_kind, service_tier, agent_id, identity_user_id, agent_type_id, agent_type_source
HAVING SUM(l) <> SUM(t) OR SUM(lt) <> SUM(tt)
ORDER BY 1 DESC;
```
:::

### Total

::: code-group
```sql [PostgreSQL]
SELECT COALESCE(SUM(requests), 0) AS requests, COALESCE(SUM(prompt_tokens + response_tokens), 0) AS tokens, COALESCE(SUM(cost), 0) AS cost
FROM usage_daily WHERE day = CAST(:'day' AS date);
```

```sql [SQLite]
SELECT COALESCE(SUM(requests), 0) AS requests, COALESCE(SUM(prompt_tokens + response_tokens), 0) AS tokens, COALESCE(SUM(cost), 0) AS cost
FROM usage_daily WHERE date(day) = :day;
```
:::

### Repositories

The day's totals per repository.

::: code-group
```sql [PostgreSQL]
SELECT COUNT(*) AS rows, COALESCE(SUM(requests), 0) AS requests, COALESCE(SUM(total_tokens), 0) AS tokens, COALESCE(SUM(cost), 0) AS cost
FROM repository_usage_daily WHERE day = CAST(:'day' AS date);
```

```sql [SQLite]
SELECT COUNT(*) AS rows, COALESCE(SUM(requests), 0) AS requests, COALESCE(SUM(total_tokens), 0) AS tokens, COALESCE(SUM(cost), 0) AS cost
FROM repository_usage_daily WHERE date(day) = :day;
```
:::

### Runs

All runs that name the day.

::: code-group
```sql [PostgreSQL]
SELECT started_at, method, outcome, error FROM retention_runs
WHERE dataset = 'llm_chat_records' AND error LIKE '%' || :'day' || ' needs a repair%' ORDER BY id;
```

```sql [SQLite]
SELECT started_at, method, outcome, error FROM retention_runs
WHERE dataset = 'llm_chat_records' AND error LIKE '%' || :day || ' needs a repair%' ORDER BY id;
```
:::

## 2. Choose the release

First: **was `llm_chat_records` ever restored, rebuilt or copied back without the rest of the database?** If it was, or if you don't know, don't use A or B. Restored records can be in the total already, or may have been added to it a second time. The numbers don't show that.

| Release | Use it only if all of this is true | The day's total |
|---|---|---|
| [A](#release-a-records-were-removed) | The message contains `something else removed records of the day`. `newer` = 0 and `late` = 0. Every group listed says `less left`. What removed the records has stopped | Is right, and stays |
| [B](#release-b-the-total-is-too-low) | The message contains `the day was sealed with a total that is too low`. `purged` = 0, `newer` = 0 and `late` = 0. Every group listed says `more left`. `later_days` is above 0, or `late_only_days` = 0: otherwise [wait first](#when-b-has-to-wait). Nothing else deletes from the table | Is made right |
| [C](#release-c-the-day-can-t-be-repaired) | A and B are ruled out, and you accept that the total stays as it is | Stays, right or wrong |

For A and B, all runs that name the day must also give the same cause. Only the numbers may differ. If the causes differ, two things went wrong.

These days can't be repaired with the statements on this page, only released with C:

- **IDs were given out again.** The numbers look the same if the clock of a server was ahead. Those records are in the total already, and adding them would count them twice.
- **Records came back from a backup.**
- **`late` is above 0.** Those records were added to the total and deleted. They hide what is missing from it, and adding up the day again would lose them.
- **Any mixture:** `newer` is above 0, groups say `both`, some say `more left` and some `less left`, or the runs have different messages.

**If `late` is below 0, don't release the day.** Its total was changed or is missing. [Contact support](#contact-support).

If you want to keep the remaining records, don't release the day. Removing the period isn't enough for B.

## 3. Make a backup

Back up the whole database. On SQLite, stop AI Studio and copy the database file, with its `-wal` and `-shm` files if they exist.

The backup has everything in the database, also the records that should expire. Store it where only administrators can read it, and delete it once the day is repaired and you have [checked the result](#_5-check-the-result).

On PostgreSQL, a second dump of the four tables is easier to read if you need to look something up later:

```bash
umask 077
pg_dump --data-only -t llm_chat_records -t usage_daily -t usage_daily_state -t repository_usage_daily -f before-repair.sql
```

`pg_dump` takes the connection from `PGHOST`, `PGUSER`, `PGDATABASE` and a [password file](https://www.postgresql.org/docs/current/libpq-pgpass.html), so that no password is in the command. The file has the usage of single users: `umask 077` lets only you read it, and you should delete it when you no longer need it. It can be large. It is complete if "PostgreSQL database dump complete" is among its last lines.

## 4. Release the day

Release one day at a time. Every statement checks its conditions again, and changes nothing if one doesn't hold. Then stop, and don't try another release instead: read the numbers again, or [contact support](#contact-support).

**PostgreSQL:** in `psql` on the primary, set the day and the three numbers of the newest message, and run the statement.

```text
\set day 2026-01-31
\set summed 5
\set deleted 2
\set left 1
```

**SQLite:** stop AI Studio first, and start it again afterwards. Put these lines and the statement in a file, `release.sql`:

```text
.bail on
.parameter set :day "'2026-01-31'"
.parameter set :summed 5
.parameter set :deleted 2
.parameter set :left 1
```

Then run it:

```bash
sqlite3 midsommar.db < release.sql
```

**Don't paste a release into an open `sqlite3` shell.** The shell goes on after an error. If something still has the database locked, only part of the statements could take effect, and B could remove half of the day's total. With `.bail on`, it stops at the first error and nothing has changed. If it says `database is locked`, find what still uses the file.

### Release A: records were removed

The total is right, as it has the records that were removed. Only the number of deleted records is wrong. This statement corrects it. Reports don't change.

**What can go wrong:** if a record was missing from the total as well, and it has the same App, user, model and so on as a removed one, it is deleted without being in any report.

::: code-group
```sql [PostgreSQL]
WITH d AS (
  SELECT r.* FROM llm_chat_records r JOIN usage_daily_state s ON s.day = CAST(:'day' AS date)
  WHERE r.time_stamp >= CAST(:'day' || ' 00:00:00+00' AS timestamptz)
    AND r.time_stamp < CAST(:'day' || ' 00:00:00+00' AS timestamptz) + INTERVAL '24 hours'
    AND r.id <= s.through_id AND r.deleted_at IS NULL),
both_sides AS (
  SELECT app_id, llm_id, user_id, team_id, project_id, budget_code, vendor, name, currency, interaction_type,
         request_kind, service_tier, agent_id, identity_user_id, agent_type_id, agent_type_source,
         1 AS l, COALESCE(prompt_tokens, 0) + COALESCE(response_tokens, 0) AS lt, 0 AS t, 0 AS tt FROM d
  UNION ALL
  SELECT app_id, llm_id, user_id, team_id, project_id, budget_code, vendor, name, currency, interaction_type,
         request_kind, service_tier, agent_id, identity_user_id, agent_type_id, agent_type_source,
         0, 0, requests, prompt_tokens + response_tokens
  FROM usage_daily WHERE day = CAST(:'day' AS date))
UPDATE usage_daily_state s SET purged = s.records - :left
WHERE s.day = CAST(:'day' AS date) AND s.records = :summed AND s.purged = :deleted
  AND (SELECT COUNT(*) FROM d) = :left AND :left + s.purged < s.records
  AND NOT EXISTS (SELECT 1 FROM d WHERE d.created_at > s.sealed_at)
  AND (SELECT COALESCE(SUM(requests), 0) FROM usage_daily WHERE day = CAST(:'day' AS date)) = s.records
  AND NOT EXISTS (SELECT 1 FROM both_sides
    GROUP BY app_id, llm_id, user_id, team_id, project_id, budget_code, vendor, name, currency, interaction_type,
             request_kind, service_tier, agent_id, identity_user_id, agent_type_id, agent_type_source
    HAVING SUM(l) > SUM(t) OR SUM(lt) > SUM(tt) OR (SUM(l) = SUM(t) AND SUM(lt) <> SUM(tt)));
```

```sql [SQLite]
WITH d AS (
  SELECT r.* FROM llm_chat_records r JOIN usage_daily_state s ON date(s.day) = :day
  WHERE date(r.time_stamp) = :day
    AND r.id <= s.through_id AND r.deleted_at IS NULL),
both_sides AS (
  SELECT app_id, llm_id, user_id, team_id, project_id, budget_code, vendor, name, currency, interaction_type,
         request_kind, service_tier, agent_id, identity_user_id, agent_type_id, agent_type_source,
         1 AS l, COALESCE(prompt_tokens, 0) + COALESCE(response_tokens, 0) AS lt, 0 AS t, 0 AS tt FROM d
  UNION ALL
  SELECT app_id, llm_id, user_id, team_id, project_id, budget_code, vendor, name, currency, interaction_type,
         request_kind, service_tier, agent_id, identity_user_id, agent_type_id, agent_type_source,
         0, 0, requests, prompt_tokens + response_tokens
  FROM usage_daily WHERE date(day) = :day)
UPDATE usage_daily_state AS s SET purged = s.records - :left
WHERE date(s.day) = :day AND s.records = :summed AND s.purged = :deleted
  AND (SELECT COUNT(*) FROM d) = :left AND :left + s.purged < s.records
  AND NOT EXISTS (SELECT 1 FROM d WHERE julianday(d.created_at) > julianday(s.sealed_at))
  AND (SELECT COALESCE(SUM(requests), 0) FROM usage_daily WHERE date(day) = :day) = s.records
  AND NOT EXISTS (SELECT 1 FROM both_sides
    GROUP BY app_id, llm_id, user_id, team_id, project_id, budget_code, vendor, name, currency, interaction_type,
             request_kind, service_tier, agent_id, identity_user_id, agent_type_id, agent_type_source
    HAVING SUM(l) > SUM(t) OR SUM(lt) > SUM(tt) OR (SUM(l) = SUM(t) AND SUM(lt) <> SUM(tt)));
```
:::

On PostgreSQL, if the statement seems to hang, another session holds a lock. Cancel it with Ctrl+C: nothing has changed, and you can try again.

On PostgreSQL, it must say `UPDATE 1`. On SQLite, it prints nothing: read the [numbers](#numbers) again, and `purged` must now be `records` minus `left_now`.

### Release B: the total is too low

Removes the day's total, so that AI Studio adds up the day again from its records, and then deletes them.

**What can go wrong:** if something also removed a record with the same App, user, model and so on as the one missing from the total, the new total lacks the removed one.

If `later_days` is above 0, know this before you run it:

- **Removing the period doesn't keep the records any more.** AI Studio adds up and deletes them even without a period.
- **Reports show too little for the day, or nothing, until AI Studio has added up all of it.** A large day can take several passes, which are ten minutes apart.
- **Check that the deletion works at the moment:** `SELECT state FROM retention_status` says `idle` or `running`, and no recent row of `retention_runs` with the `method` `late` has failed. Otherwise reports lack the day until that is solved.
- **Never restore `llm_chat_records` on its own after this.** AI Studio would count the day's records a second time, without an error.
- **With more than 10,000 repositories on the day,** others than before can be listed under "other repositories". The day's total is right.

#### When B has to wait

If `later_days` is 0 and `late_only_days` is above 0, B changes nothing and `released` is 0. Wait until a later day has been added up.

The reason is an earlier day that had no records at first, for example a Sunday, and got some later. AI Studio added them to a total and deleted them. Reports read totals only up to the last day that was added up. If B took that day away now, reports would look for the Sunday in the chat records, and its usage would be missing.

1. **Keep the period as it is.** Without a period, no later day is added up. AI Studio deletes nothing more of the day you want to repair while you wait.
2. Read the [numbers](#numbers) again every day. AI Studio adds up the next day that has records once it has expired, so this usually takes a day.
3. When `later_days` is above 0, check all conditions again, make a new [backup](#_3-make-a-backup), and run B.

**If another record of the day arrives late while you wait,** `late` is above 0 and B is ruled out for good. You can't prevent that. [Contact support](#contact-support), or use [C](#release-c-the-day-can-t-be-repaired) if you accept that reports lack the missing requests.

#### Run B

::: code-group
```sql [PostgreSQL]
BEGIN;
SET LOCAL lock_timeout = '10s';
LOCK TABLE usage_daily_state IN EXCLUSIVE MODE;
WITH d AS (
  SELECT r.* FROM llm_chat_records r JOIN usage_daily_state s ON s.day = CAST(:'day' AS date)
  WHERE r.time_stamp >= CAST(:'day' || ' 00:00:00+00' AS timestamptz)
    AND r.time_stamp < CAST(:'day' || ' 00:00:00+00' AS timestamptz) + INTERVAL '24 hours'
    AND r.id <= s.through_id AND r.deleted_at IS NULL),
both_sides AS (
  SELECT app_id, llm_id, user_id, team_id, project_id, budget_code, vendor, name, currency, interaction_type,
         request_kind, service_tier, agent_id, identity_user_id, agent_type_id, agent_type_source,
         1 AS l, COALESCE(prompt_tokens, 0) + COALESCE(response_tokens, 0) AS lt, 0 AS t, 0 AS tt FROM d
  UNION ALL
  SELECT app_id, llm_id, user_id, team_id, project_id, budget_code, vendor, name, currency, interaction_type,
         request_kind, service_tier, agent_id, identity_user_id, agent_type_id, agent_type_source,
         0, 0, requests, prompt_tokens + response_tokens
  FROM usage_daily WHERE day = CAST(:'day' AS date)),
released AS (
  DELETE FROM usage_daily_state s
  WHERE s.day = CAST(:'day' AS date) AND s.records = :summed AND s.purged = :deleted
    AND (SELECT COUNT(*) FROM d) = :left AND :left > s.records AND s.purged = 0
    AND NOT EXISTS (SELECT 1 FROM d WHERE d.created_at > s.sealed_at)
    AND (SELECT COALESCE(SUM(requests), 0) FROM usage_daily u WHERE u.day = s.day) = s.records
    AND (EXISTS (SELECT 1 FROM usage_daily_state l WHERE l.day > s.day)
      OR NOT EXISTS (SELECT 1 FROM usage_daily u WHERE u.day < s.day
        AND NOT EXISTS (SELECT 1 FROM usage_daily_state p WHERE p.day >= u.day AND p.day < s.day)))
    AND NOT EXISTS (SELECT 1 FROM both_sides
      GROUP BY app_id, llm_id, user_id, team_id, project_id, budget_code, vendor, name, currency, interaction_type,
               request_kind, service_tier, agent_id, identity_user_id, agent_type_id, agent_type_source
      HAVING SUM(l) < SUM(t) OR SUM(lt) < SUM(tt) OR (SUM(l) = SUM(t) AND SUM(lt) <> SUM(tt)))
  RETURNING s.day),
totals AS (DELETE FROM usage_daily WHERE day IN (SELECT day FROM released)),
repositories AS (DELETE FROM repository_usage_daily WHERE day IN (SELECT day FROM released))
SELECT COUNT(*) AS released FROM released;
COMMIT;
```

```sql [SQLite]
BEGIN IMMEDIATE;
CREATE TEMP TABLE released AS
WITH d AS (
  SELECT r.* FROM llm_chat_records r JOIN usage_daily_state s ON date(s.day) = :day
  WHERE date(r.time_stamp) = :day
    AND r.id <= s.through_id AND r.deleted_at IS NULL),
both_sides AS (
  SELECT app_id, llm_id, user_id, team_id, project_id, budget_code, vendor, name, currency, interaction_type,
         request_kind, service_tier, agent_id, identity_user_id, agent_type_id, agent_type_source,
         1 AS l, COALESCE(prompt_tokens, 0) + COALESCE(response_tokens, 0) AS lt, 0 AS t, 0 AS tt FROM d
  UNION ALL
  SELECT app_id, llm_id, user_id, team_id, project_id, budget_code, vendor, name, currency, interaction_type,
         request_kind, service_tier, agent_id, identity_user_id, agent_type_id, agent_type_source,
         0, 0, requests, prompt_tokens + response_tokens
  FROM usage_daily WHERE date(day) = :day)
SELECT s.day FROM usage_daily_state s
  WHERE date(s.day) = :day AND s.records = :summed AND s.purged = :deleted
    AND (SELECT COUNT(*) FROM d) = :left AND :left > s.records AND s.purged = 0
    AND NOT EXISTS (SELECT 1 FROM d WHERE julianday(d.created_at) > julianday(s.sealed_at))
    AND (SELECT COALESCE(SUM(requests), 0) FROM usage_daily u WHERE u.day = s.day) = s.records
    AND (EXISTS (SELECT 1 FROM usage_daily_state l WHERE l.day > s.day)
      OR NOT EXISTS (SELECT 1 FROM usage_daily u WHERE u.day < s.day
        AND NOT EXISTS (SELECT 1 FROM usage_daily_state p WHERE p.day >= u.day AND p.day < s.day)))
    AND NOT EXISTS (SELECT 1 FROM both_sides
      GROUP BY app_id, llm_id, user_id, team_id, project_id, budget_code, vendor, name, currency, interaction_type,
               request_kind, service_tier, agent_id, identity_user_id, agent_type_id, agent_type_source
      HAVING SUM(l) < SUM(t) OR SUM(lt) < SUM(tt) OR (SUM(l) = SUM(t) AND SUM(lt) <> SUM(tt)));
DELETE FROM usage_daily WHERE day IN (SELECT day FROM released);
DELETE FROM repository_usage_daily WHERE day IN (SELECT day FROM released);
DELETE FROM usage_daily_state WHERE day IN (SELECT day FROM released);
SELECT COUNT(*) AS released FROM released;
DROP TABLE released;
COMMIT;
```
:::

`released` must be 1. On PostgreSQL, the statement gives up if it can't get a lock within 10 seconds. Nothing has changed then, and you can try again. It blocks sealing and deletion while it runs, but not reports. In a test with 300,000 records on the day, that took about two seconds.

The cost of the day comes from the records, and its split into parts from today's prices. If prices were changed or recalculated since the day was added up, the cost can differ from before.

### Release C: the day can't be repaired

**If you need the requests that are missing from the total, [contact support](#contact-support) before you run C.** C deletes the records that could still show them.

AI Studio deletes the remaining records, and the day's total isn't touched. Reports stay exactly as they are now. **If the total is wrong, it stays wrong for good,** because the records that could show it are gone.

**Once you have run C for a day, use only C for it again.** C changes the numbers that A and B are checked against.

| What happened | What stays wrong or is lost |
|---|---|
| IDs were given out again | The `newer` records are deleted without ever being in a report. If a wrong clock was the reason, nothing is missing |
| Records came back from a backup | The total may count some records twice, at most as many as `late` says. Restored records that were never in the total are deleted without being counted |
| The total is too low, and B is ruled out | Reports lack at least `left_now` + `purged` − `records` requests |
| Something else removed records, and A is ruled out | Usually nothing. If a group says `more left` or `both`, or `newer` or `late` is above 0, some of the remaining records can be deleted without being counted |

**Don't use it yet if:**

- **runs fail with `the ids of new ones can't be relied on`.** [Repair that first](./data-retention.md#no-chat-records-are-deleted-at-all), or more new records can be lost. Then wait until one run has passed without that message.
- **something still deletes records, or copies them back.** The day would fail again.

::: code-group
```sql [PostgreSQL]
UPDATE usage_daily_state s SET purged = s.records - :left, sealed_at = clock_timestamp()
WHERE s.day = CAST(:'day' AS date) AND s.records = :summed AND s.purged = :deleted
  AND :left + s.purged <> s.records
  AND (SELECT COUNT(*) FROM llm_chat_records r
       WHERE r.time_stamp >= CAST(:'day' || ' 00:00:00+00' AS timestamptz)
         AND r.time_stamp < CAST(:'day' || ' 00:00:00+00' AS timestamptz) + INTERVAL '24 hours'
         AND r.id <= s.through_id AND r.deleted_at IS NULL) = :left
  AND (SELECT COALESCE(SUM(requests), 0) FROM usage_daily WHERE day = CAST(:'day' AS date)) >= s.records
  AND COALESCE(pg_sequence_last_value(CAST(pg_get_serial_sequence('llm_chat_records', 'id') AS regclass)), 0)
      >= GREATEST((SELECT MAX(through_id) FROM usage_daily_state), (SELECT MAX(id) FROM llm_chat_records));
```

```sql [SQLite]
BEGIN IMMEDIATE;
UPDATE usage_daily_state AS s SET purged = s.records - :left, sealed_at = strftime('%Y-%m-%d %H:%M:%f', 'now') || '+00:00'
WHERE date(s.day) = :day AND s.records = :summed AND s.purged = :deleted
  AND :left + s.purged <> s.records
  AND (SELECT COUNT(*) FROM llm_chat_records r
       WHERE date(r.time_stamp) = :day AND r.id <= s.through_id AND r.deleted_at IS NULL) = :left
  AND (SELECT COALESCE(SUM(requests), 0) FROM usage_daily WHERE date(day) = :day) >= s.records
  AND (SELECT seq FROM sqlite_sequence WHERE name = 'llm_chat_records')
      >= MAX((SELECT MAX(through_id) FROM usage_daily_state), (SELECT MAX(id) FROM llm_chat_records));
SELECT changes() AS released;
COMMIT;
```
:::

On PostgreSQL, if the statement seems to hang, another session holds a lock. Cancel it with Ctrl+C: nothing has changed, and you can try again.

On PostgreSQL, it must say `UPDATE 1`, and on SQLite, `released` must be 1. Read the [numbers](#numbers) again right away:

- `newer` must be 0. If it isn't, those records have a `created_at` in the future, and are never deleted.
- `purged` can be below 0 until the records are deleted. That is expected.

On SQLite, C also refuses when `llm_chat_records` is completely empty. Then there is nothing left to delete, and you don't need it.

AI Studio waits for a minute before it deletes the records. Without a period, it doesn't delete them.

## 5. Check the result

Wait for the next pass, which comes within ten minutes. After B, a large day can take several. Then:

1. The newest run for `llm_chat_records` doesn't name the day any more. If `left_now` was 0 and nothing else was due, there is no new run, and the old error stays. Then point 2 is what counts.
2. In the [numbers](#numbers), `left_now` is 0 and `records` equals `purged`. After B, there is no row for the day if later days were added up already. That is right.
3. The [total](#total) and the [repositories](#repositories) are the same as before after A and C. After B, `requests` of the total is what `left_now` was. Only a record that arrives late from now on can still add to them.
4. The day looks the same in [Analytics](./analytics.md) as before, except after B.
5. No records of the day are left:

### Records left

::: code-group
```sql [PostgreSQL]
SELECT COUNT(*) FROM llm_chat_records
WHERE time_stamp >= CAST(:'day' || ' 00:00:00+00' AS timestamptz)
  AND time_stamp < CAST(:'day' || ' 00:00:00+00' AS timestamptz) + INTERVAL '24 hours';
```

```sql [SQLite]
SELECT COUNT(*) FROM llm_chat_records
WHERE date(time_stamp) = :day;
```
:::

If some are left and no run fails, the period was removed or raised, or the records have no `created_at`, or one after the day was added up. AI Studio never deletes those.

## Contact support

Send:

1. The complete message, and since when it has been there.
2. Whether `llm_chat_records` was ever restored, rebuilt or copied back without the rest of the database. If so: when, how old the backup was, and whether the records kept their IDs. Say so too if you don't know.
3. What else deletes records from that table, and whether it has stopped.
4. Whether the clock of a server or an edge gateway was ever wrong.
5. Your edition, version and database, and whether you have a recent backup.
6. The output of [step 1](#_1-read-the-numbers), and of the statement below. It has counts, costs, and the names or IDs of Apps, users, teams, projects and models, but no content of chats.
7. Which release you have run already, if any.

Names, user IDs and costs are in that output. Send it only the way your support agreement provides for, and replace names that aren't needed. Never send the backup or `before-repair.sql`.

If the message says that the total is too low, say that it is **urgent**.

### Failures of the ID counter

::: code-group
```sql [PostgreSQL]
SELECT started_at, method, error FROM retention_runs
WHERE dataset = 'llm_chat_records' AND error LIKE '%the ids of new ones can''t be relied on%' ORDER BY id;
```

```sql [SQLite]
SELECT started_at, method, error FROM retention_runs
WHERE dataset = 'llm_chat_records' AND error LIKE '%the ids of new ones can''t be relied on%' ORDER BY id;
```
:::

## See also

- [Data retention](./data-retention.md)
- [Analytics](./analytics.md)
