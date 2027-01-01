# Data Retention

AI Studio can delete old request records in the background. You set for how many days each kind of record is kept. By default everything is kept, and an upgrade deletes nothing.

This works in both editions, with PostgreSQL and SQLite, from version 2.4.0.

> **Deleted records can't be brought back,** except from a backup. Read [Before you set a period](#before-you-set-a-period) first.

## What can be deleted

| Data | Table | What it holds |
|---|---|---|
| Chat records | `llm_chat_records` | One record per LLM call: who, which model, tokens, cost |
| Proxy logs | `proxy_logs` | One record per request through a gateway, with the request and response if you store them |
| Compliance events | `compliance_events` | What [filters reported](./compliance-events.md) |

Each has its own period. Nothing else is deleted by it: chats and their messages, tool calls, MCP calls and the [audit trail](./audit-trail.md) are not affected. A Microgateway deletes its own local records by its own setting, `ANALYTICS_RETENTION_DAYS`.

### What stays

**Daily totals of chat records stay, without an end date.** Before AI Studio deletes the chat records of a day, it adds them up by user, App, model, project, team and more. Usage and cost reports read these totals, so they show the same figures as before. The Compliance overview is the exception (see below).

> **Deleting chat records doesn't erase a user's data.** The daily totals keep the user ID, so a user's usage and cost per day stay and can still be linked to that user. Don't rely on a retention period to answer a request for erasure.

### What you can no longer see

| For deleted days | What happens |
|---|---|
| Usage and cost charts, team and project costs, budgets | Stay the same, except on the Compliance overview |
| Log lists of an App or a model provider, log exports | The deleted logs are missing |
| Project exports of single records | The deleted records are missing |
| Coding sessions | Calls are missing, so a session's figures can be too low |
| The chart of a single chat | The deleted records are missing |
| Compliance overview | Deleted events and logs are missing. **Its spend and budget alerts are too low** when chat records were deleted, as it doesn't read the daily totals. Apps that were close to their budget can be missing. The budgets themselves are not affected. The trends compare with the period before the one shown, so they need that one too |
| Reports on guardrail blocks | The deleted events are missing |
| When an agent was last seen (looks back 90 days) | Only covers the days that are kept |
| What-if runs of the [context ledger](./context-ledger.md) (up to 90 days) | Only cover the days that are kept |

A page that reaches back to deleted records says so, for example "Chat records from before 2026-10-01 (UTC) were removed by retention." These pages do: the details of an App, a model provider and a chat, the coding sessions, and the Compliance overview.

Some details:

- **A report counts a deleted day as a whole.** If its range starts or ends within such a day, the report has all of that day or none of it. Ranges of whole UTC days are exact.
- **A new model price doesn't change deleted days.** Their cost stays as it was added up.
- **The page of a coding session** shows no notice when only calls of a sub-agent session that began earlier were deleted.
- **In agent traces** that are kept longer than the chat records, what [tool rules](./coding-agent-tool-rules.md) decided can be missing, or is shown for the session only and not at its step. The list of tool decisions still has it.
- **The budget alerts trend on the Compliance overview** can miss a few days of spend when chat records are kept for a short time, without a notice.

## Before you set a period

1. **Upgrade every AI Studio replica to 2.4.** See [Replicas and upgrades](#replicas-and-upgrades).
2. **Check the clocks.** Servers and database should be synchronized with NTP. A clock that is ahead makes records look older than they are. See [The clock](#the-clock).
3. **Make a backup,** and check that you can restore it.
4. **Export what you still need,** for example logs for an audit.
5. **Plan for the first clean-up.** It takes longer than all later ones. See [How long it takes](#how-long-it-takes).

## Set a period

Full administrators set the periods on **Settings > Data retention**. The page has a section for each kind of record: **Chat records**, **Proxy logs** and **Compliance events**.

1. Select **Delete after a number of days** and enter the **Days to keep**. Below the field is the shortest period and what needs it. **With this period** lists what shows less from then on.
2. Select **Save**. If the new period needs a confirmation, nothing is saved yet. AI Studio first shows how many records the period deletes now, from before which day, and what holds the deletion up, if that is known already.
3. Select **Save and delete** to confirm, or **Cancel**.

The first check follows within about ten minutes, and can already delete records.

### When a confirmation is needed

| Change | Chat records, proxy logs | Compliance events |
|---|---|---|
| First period, or one after **Keep everything** | Yes | Yes |
| Shorter period | Yes | Yes |
| Longer period | No | Yes |
| **Keep everything** | No | No |

**For compliance events you also have to tick a box:** that they may be deleted after this period, and that they are then missing as evidence. Chat records leave daily totals behind, but nothing is added up before compliance events are deleted. Nothing of them stays.

### If someone else changed the period

If another administrator saved the same period after you opened the page, yours isn't saved. The page says so and shows the stored period. Check it, then enter yours again if it's still needed.

If the page says that there was no answer and the period may have been saved, look at the period it shows before you try again. A period that was saved is already in effect.

### Set a period with the API

Read the setting first, as the request needs its `updated_at`:

```bash
curl https://studio.example.com/api/v1/retention-settings \
  -H "Authorization: Bearer $TOKEN"
```

See what the new period would delete:

```bash
curl "https://studio.example.com/api/v1/retention-settings/preview?dataset=proxy_logs&days=90" \
  -H "Authorization: Bearer $TOKEN"
```

Then save it. **This request asks nothing more: with `confirm`, the deletion starts at the next check.**

```bash
curl -X PUT https://studio.example.com/api/v1/retention-settings/proxy_logs \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"retention_days": 90, "updated_at": null, "confirm": true}'
```

This example is for a period that was never saved. Otherwise, put in the `updated_at` you read.

The path ends in `llm_chat_records`, `proxy_logs` or `compliance_events`.

| Field | Value |
|---|---|
| `retention_days` | Required. A whole number of days, or `null` to keep everything |
| `updated_at` | Required. Exactly the `updated_at` of this setting as you read it, or `null` if it was never saved |
| `confirm` | `true` to agree to the deletion. Needed in the [same cases as on the page](#when-a-confirmation-is-needed). `confirm_below_days` of the setting says it: a shorter period than that needs `confirm`, and with `null` every period does |

| Answer | Meaning |
|---|---|
| `200` | Saved. The answer has the new setting |
| `400` | Not saved: a field is missing or wrong, the period is too short or too long, or `confirm` is missing. The message says which |
| `403` | Not saved: only full administrators can do this |
| `409` | Not saved: the setting was changed since you read it. Read it again |
| `500` | If the message says `The setting was saved and is in effect`, it was saved. Otherwise read the setting before you try again |

### The shortest period

AI Studio doesn't accept a period that is too short for its own work:

| Data | Shortest period | Because of |
|---|---|---|
| Chat records | 36 days | [Spend anomalies](./spend-anomalies.md) and [LLM performance](./llm-performance.md) (36 days each), budgets (32), the context ledger (its own retention plus 4) |
| Proxy logs | 36 days | LLM performance |
| Compliance events | 1 day | |

The 36 days for LLM performance are `PERFORMANCE_ROLLUP_RETENTION_DAYS` plus one day. If you raise that setting, the shortest period rises with it. A shorter period that was set before stays in the settings, but AI Studio then keeps the records for as long as needed, and logs it:

```
Retention: llm_chat_records are kept for 61 days instead of the 40 that are set (needed by: performance rollups)
```

On the page, the section then says for how many days the records are kept. The longest period is 36,500 days.

### What a period means

**Records are kept for at least that many days.** AI Studio deletes whole UTC days. With 40 days, on 31 December everything from before 21 November 00:00 UTC goes. So a record can stay for up to about a day longer, plus the time until the deletion gets to it.

- **Records that arrive late:** a Microgateway can deliver records long after the request. Proxy logs and compliance events are kept until both the request and its arrival in AI Studio are longer ago than the period. A chat record that arrives for a day that already has its daily total is added to that total and deleted soon after.
- **Records without a usable time are never deleted.** AI Studio logs how many there are. See [Troubleshooting](#messages-in-the-log).

### Change or remove a period

- **A longer period** keeps from then on what is still there. It doesn't bring anything back.
- **A shorter period** deletes more at the next check, within about ten minutes.
- **Keep everything** removes the period. Nothing more expires, but days that already have a daily total stay that way. Chat records that arrive late for such a day are still added to it and deleted.

Each section shows when its period was last changed, and by whom. In Enterprise Edition, the [audit trail](./audit-trail.md) also has each change with the period before and after it, and attempts that were refused.

## How the deletion works

One replica, the leader, looks for expired records every ten minutes. It deletes 1,000 at a time with short pauses in between, and works on each kind of record for at most five minutes. What is left waits for the next pass.

**Chat records take one more step.** AI Studio first adds up each day into its daily total, and deletes the day's records only after that. When you set a period for the first time, there can be many days to add up. **The first passes may then delete no chat records at all.** That is normal.

### See what it does

**Settings > Data retention** shows what the deletion does now under **Status**, the last deletion in the section of each kind of record (for **Chat records** also the last time that late ones were added to the daily totals), and the last 20 runs under **Last runs**. All times are in UTC. Select **Refresh** to update the page, as it doesn't do so by itself.

In the API, `GET /api/v1/retention-settings` has the same in `purge`, where `state` is one of these:

| **Status** on the page | `state` | Meaning | What to do |
|---|---|---|---|
| No data set has a period, so nothing is deleted. | `off` | Everything is kept | |
| No data set has a period, so nothing expires. Adding late chat records to their daily totals is held up: … | `off`, with a `reason` | Chat records that [arrived late](#what-a-period-means) can't be added to their daily totals now | Read the reason |
| The next check is within about 10 minutes. | `pending` | A period was just set, and no pass has run yet | Wait ten minutes |
| Running: preparing daily totals of chat records. … | `running`, `step` is `summarising` | It adds up chat records, and deletes them after that | |
| Running: deleting proxy logs. | `running`, `step` is `deleting` | It deletes records. `dataset` says which | |
| Running. | `running`, `step` is empty | It is between two kinds of record, or has just started | |
| The last check is finished. … | `idle` | The last pass is over. **One kind of record can still have failed** | See [When a run fails](#when-a-run-fails) |
| Nothing is deleted for now: … | `waiting` | The reason follows, and when it goes on by itself (`waiting_until`), if that is known | [The clock](#the-clock) or [older replicas](#replicas-and-upgrades) |
| The last check failed: … | `failed` | The whole pass failed, for example because the database didn't answer. The next one tries again | Read the reason |
| No replica has reported a check for more than 30 minutes, … | `overdue` | Nothing may be deleted | Check that a replica [leads](./deployment-active-active.md#monitoring), and look for "Retention" in its log |

Below that, the page shows how many days of chat records have a daily total, and how many are left at most. In the API, these are `days_done` and `days_left` in `daily_totals`.

| Request | Who | Answer |
|---|---|---|
| `GET /api/v1/retention-settings` | Full administrators | Periods, shortest periods, what the deletion does now, and the last runs of each kind of record (`last_runs`) |
| `PUT /api/v1/retention-settings/{dataset}` | Full administrators | [Saves a period](#set-a-period-with-the-api), and answers with the new setting |
| `GET /api/v1/retention-settings/preview?dataset=proxy_logs&days=90` | Full administrators | How many records a period would delete now, and from when. Changes nothing |
| `GET /api/v1/retention-runs` | Full administrators | The last runs with what they deleted, and their errors: 20, or up to 100 with `limit`. `dataset` shows only one kind |
| `GET /api/v1/retention-removed` | Any administrator | From before which day records were deleted |

In the answer of the preview:

- **`records`** is how many records would be deleted, counted up to 1,000,000. If `more_records` is `true`, there are more than that. It is `null` if counting took longer than 2 seconds.
- **`up_to`** is `true` if some of the chat records counted can stay for now, as their day [needs a repair](#a-day-needs-a-repair) or is being deleted already.
- **`cutoff`** is the time before which records go, `oldest` the time of the oldest of them (`null` if there is none, or if it wasn't found in time), and `warnings` what shows less with this period.

A run has one of these results:

| **Result** on the page | `outcome` | Meaning |
|---|---|---|
| Running | `running` | It is still working |
| Done | `done` | It got through everything that had expired. Records [without a usable time](#messages-in-the-log) stay |
| Not finished, a later check goes on | `stopped` | The time was up, AI Studio was shut down, another replica took over, or an older replica appeared. A later pass goes on |
| Interrupted, as AI Studio stopped | `interrupted` | AI Studio crashed or lost the database during the run. The number of deleted records is right |
| Failed | `failed` | See [When a run fails](#when-a-run-fails) |

A pass that finds nothing to do leaves no run. Runs listed as **Adding late records to daily totals** (`late`) are about chat records that arrived after their day had its total.

In Enterprise Edition, each run that deleted something or failed is also in the [audit trail](./audit-trail.md), by the user "Retention". A failure that repeats is recorded once.

**To be warned,** set an alert on `aistudio_retention_failures_total`. See [Retention metrics](./observability.md#retention-metrics). It doesn't count a wait for an older replica, or passes that don't run at all. So look at **Status** from time to time, or check in the API that `state` isn't `waiting` or `overdue`.

## When a run fails

On **Settings > Data retention**, **Status** then says "The last run failed for:" with the kinds of record, and their sections show the error. In the API it is in `last_runs`.

The next pass tries again within ten minutes, so first check whether the failure is still there. The other kinds of record go on as usual.

**The error stays on the page until a later run has something to do,** also when the cause is gone. Look at **Started** under **Last runs** to see how old it is. If you have removed the period since, **Status** no longer lists a failed deletion, and it isn't tried again.

### A day needs a repair

The records of the day don't match the total that AI Studio made of them. The message names the day, how many records were added up, how many of them were deleted, and how many are left. **Nothing more is deleted for that day,** but other days go on.

Don't delete the remaining records yourself. [Repair a day of chat records](./data-retention-repair.md) explains what each message means, how to check it, and how to release the day.

**If the message contains `the day was sealed with a total that is too low`, act the same day.** Once another record of that day arrives late, the total can't be repaired any more. In one case you still [have to wait](./data-retention-repair.md#when-b-has-to-wait) before you can repair it.

If the message says `was not sealed … The next pass tries again`, there is nothing to do. Records changed while the day was being added up.

### No chat records are deleted at all

| The message contains | What to do |
|---|---|
| `the ids of new ones can't be relied on` | The message names the reason, and in most cases the SQL command that repairs it. This happens after `llm_chat_records` was restored or rebuilt on its own. Make a backup. Read the command before you run it: it must only change the ID counter of `llm_chat_records` (`ALTER SEQUENCE`, `setval` or `sqlite_sequence`). Then run it without changing it. It never lowers the counter |
| `the ids of new ones can't be relied on: the database server restarted or changed` | Nothing. The next pass tries again |
| `a transaction that writes chat records is still open` | [Find the session](#find-an-open-transaction) that has had it open for more than two minutes, and end it |

#### Find an open transaction

Run this with `psql` on the primary. It lists the sessions that have written to `llm_chat_records` and not finished, the oldest first. The one to look for has the `virtualtransaction` that is in the message, for example `3/1234`:

```sql
SELECT l.virtualtransaction, a.pid, a.application_name, a.state, a.xact_start, left(a.query, 100) AS query
FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid
WHERE l.locktype = 'relation' AND l.mode = 'RowExclusiveLock' AND l.granted
  AND l.database = (SELECT oid FROM pg_database WHERE datname = current_database())
  AND l.relation = CAST('llm_chat_records' AS regclass)
ORDER BY a.xact_start;
```

AI Studio's own sessions are in it too, usually for a moment only. Check what that session does before you end it, if possible in the program it belongs to. `SELECT pg_terminate_backend(pid)` ends it from PostgreSQL. Everything its transaction has done is then undone.

### Expired chat records that were not deleted

`expired chat records that were not deleted: 12` means that the run got through all its work, but the records are still there. If it keeps failing, something in the database holds them back, for example a trigger on `llm_chat_records`. "At least" in front of the number means that AI Studio stopped counting there.

### Messages in the log

These are not failures:

| Message | Meaning |
|---|---|
| `… rows of llm_chat_records are never deleted, as they have no usable time_stamp or created_at` | Also for `proxy_logs` and `compliance_events`. These records have no time, or, for chat records, seem to have been stored after the daily total that contains them. The usual reason for that is a server whose clock was wrong, so check that all are synchronized. Usage reports include such chat records, but not those without a `time_stamp` |
| `it wasn't checked whether all expired chat records were deleted, as that took longer than 30s` | Only an extra check after the run was left out. It is made again the next day, after a restart, or when the period changes |
| `nothing is deleted, as the clock may be wrong` | See [The clock](#the-clock) |
| `nothing is deleted, as older replicas would leave the removed days out of their reports` | See [Replicas and upgrades](#replicas-and-upgrades) |

## The clock

If a clock is ahead, recent records look expired. AI Studio therefore deletes nothing when a clock looks wrong:

| What it notices | What happens |
|---|---|
| AI Studio's clock jumps ahead by more than 5 minutes | It waits for 24 hours |
| AI Studio starts more than 7 days after the newest record was stored | It waits for 24 hours |
| AI Studio's clock and PostgreSQL's differ by more than 5 minutes | It waits until they agree |

**Correct the clock during that time, and before you restart AI Studio.** After a restart, the wrong clock may no longer be noticed, as there are records with the wrong time by then.

**What isn't noticed:** a clock that is less than 7 days ahead when AI Studio starts, with SQLite, or with PostgreSQL on the same host. Records can then be deleted too early, by as much as the clock is ahead. Keep the clocks synchronized.

**Installations that may never delete anything,** because the wait starts again each day:

- One that nobody uses for more than a week at a time, and that is restarted every day.
- One on a host that is suspended for more than five minutes every day, such as a laptop or a virtual machine that is paused at night.

## Replicas and upgrades

Only the leader deletes. If it stops, another replica takes over and goes on.

**Finish the upgrade to 2.4 on every replica before you set a period.** AI Studio 2.3 doesn't know the daily totals, so its reports would be too low for deleted days. A project whose cost is only in the daily totals could also be deleted there as if it had none.

- **Replicas from 2.2.1 on** are noticed while they run. The deletion waits (`waiting`) and names them. It can take up to 5 seconds to notice a new one.
- **Replicas older than 2.2.1 can't be noticed.** Make sure that none is running.

**There is no way back to 2.3 with the same database.** 2.3 doesn't start on a database that 2.4 has upgraded. To go back, you need the backup from before the upgrade.

**Never start 2.2 or a 2.3 release candidate on that database.** They don't check it, so they do start.

## Disk space

**Deleting records doesn't make the database smaller on disk.** The space is used again for new records, so the database stops growing after a while. In a test with 25 million chat records, the table and its indexes still took 30 GB after the clean-up.

- **PostgreSQL:** autovacuum makes the space available for new records. Leave it on for these tables. To give the space back to the disk, run `VACUUM FULL` on the table. It locks the table and needs free space for a second copy of what is left, so plan a maintenance window: AI Studio can't store or read these records meanwhile.
- **SQLite:** run `VACUUM` on the database file while AI Studio is stopped. It needs free space of up to twice the size of the database.

Do this once after the first big clean-up, if you need the space. Later it is rarely worth it.

**For planning:** in that test, a chat record took about 1.2 KB with its indexes. Proxy logs take more if you store requests and responses.

### How long it takes

Measured with 25 million chat records of 31 days on PostgreSQL 16 (4 CPUs, 8 GB):

| | |
|---|---|
| Adding up a day of 800,000 records | about 10 seconds |
| The first clean-up of all 25 million | a little over an hour |
| Estimate for a year at 800,000 records a day | about 10 hours |

While it deleted, a cost report over 7 days took about 20% longer.

**The gateway itself** hardly gets slower. In a test with PostgreSQL, 99% of requests spent at most 1.99 ms in the gateway itself while old records were deleted, and 1.90 ms without that (+5%). These are the results of five pairs of measurements, each with 1 million proxy logs and 3 million chat records to delete. No request failed, and no record was lost.

> **TO DO before 2.4.0 (TAS-108):** how much longer it takes until a new record is stored while old ones are deleted, and the figures for SQLite.

**Avoid long queries on PostgreSQL during a big clean-up.** The deletion goes on while a long report or a forgotten transaction is open, but PostgreSQL can't use the space of the deleted rows again until it ends. The first search after a restart or on a new day can then take minutes on a large table, and go past the five minutes of a run.

## Backups

- **A backup keeps what was deleted.** If records must be gone after a certain time, your backups need to expire too.
- **Restore the whole database, not single tables.** Records, daily totals and settings belong together. If you restore only `llm_chat_records`, AI Studio can add restored records to the daily totals again, so that **reports count them twice**. It may also stop deleting chat records until it is [repaired](#when-a-run-fails).
- **Expired records from a backup are deleted again.** For proxy logs and compliance events, that can take until the next day or a restart of AI Studio.
- **A restored database has the periods from the time of the backup.** They can be shorter than those you use now. [Check them before you start AI Studio](#keep-restored-records).

### Keep restored records

AI Studio can start to delete as soon as it runs. If you restore a database to get deleted records back, change the periods in it **before you start the first replica**.

**These statements go around AI Studio:** nothing asks for a confirmation, and the change isn't in the audit trail. Note who changed what, when and why.

1. Keep a copy of the backup. Stop all replicas, and don't start any on the restored database yet. One that still runs deletes by the restored periods within ten minutes.
2. Look at the periods, with `psql` or the `sqlite3` shell:

    ```sql
    SELECT dataset, retention_days, confirmed_at FROM retention_settings ORDER BY dataset;
    ```

    - **No rows, or no number in `retention_days`:** no period is set, and nothing expires.
    - **`relation "retention_settings" does not exist`, or `no such table`:** the backup is from before 2.4 and has no periods. There is nothing to change. AI Studio adds the table when it starts, without periods.

3. Switch off all periods:

    ```sql
    UPDATE retention_settings
    SET retention_days = NULL, confirmed_at = NULL, updated_by = NULL, updated_at = CURRENT_TIMESTAMP;
    ```

    Or make them longer, here 400 days. Periods that are longer already stay as they are, and so do those that are switched off:

    ```sql
    UPDATE retention_settings
    SET retention_days = 400, updated_by = NULL, updated_at = CURRENT_TIMESTAMP
    WHERE retention_days < 400;
    ```

    To change only one kind of record, add `dataset = 'llm_chat_records'`, `'proxy_logs'` or `'compliance_events'` to the condition. The longest period is 36,500 days. Records older than the new period are still deleted, so the number of days must be larger than the age of the oldest record you need, plus the time you want to keep it.

4. Run the statement of step 2 again, and check the periods. Then start AI Studio.

What this doesn't do:

- **Chat records that arrived late are still deleted.** If their day, or a later one, already has its daily total, AI Studio adds them to the total of their day and deletes them, even without a period. It does that right after the start. Their usage and cost stay in the daily total, but the record itself is gone. Look for those in the copy of the backup.
- **The change isn't in the audit trail,** as the trail doesn't see what is changed in the database directly. Runs that delete records are still recorded.
- **Nothing checks the change.** AI Studio doesn't ask for the confirmation that a period for compliance events needs: a longer period keeps the earlier confirmation. So use SQL only to switch a period off or to make it longer. Set a new or shorter one in AI Studio.

## See also

- [Analytics](./analytics.md)
- [Compliance Events](./compliance-events.md)
- [Audit Trail](./audit-trail.md): its records have their own retention
- [Context Ledger](./context-ledger.md): its records have their own retention
