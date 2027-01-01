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
- **The budget alerts trend on the Compliance overview** can miss a few days of spend when chat records are kept for a short time, without a notice.

## Before you set a period

1. **Upgrade every AI Studio replica to 2.4.** See [Replicas and upgrades](#replicas-and-upgrades).
2. **Check the clocks.** Servers and database should be synchronized with NTP. A clock that is ahead makes records look older than they are. See [The clock](#the-clock).
3. **Make a backup,** and check that you can restore it.
4. **Export what you still need,** for example logs for an audit.
5. **Plan for the first clean-up.** It takes longer than all later ones. See [How long it takes](#how-long-it-takes).

## Set a period

> **TO DO before 2.4.0 (TAS-108):** the settings page isn't final yet. To be written here: where to set, change and remove a period, and the preview. Also that a period for compliance events has to be confirmed separately, and why: nothing is added up before they are deleted, so nothing of them stays. Without the confirmation, the period isn't saved. The request to save a period over the API belongs here too.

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

The longest period is 36,500 days.

### What a period means

**Records are kept for at least that many days.** AI Studio deletes whole UTC days. With 40 days, on 31 December everything from before 21 November 00:00 UTC goes. So a record can stay for up to about a day longer, plus the time until the deletion gets to it.

- **Records that arrive late:** a Microgateway can deliver records long after the request. Proxy logs and compliance events are kept until both the request and its arrival in AI Studio are longer ago than the period. A chat record that arrives for a day that already has its daily total is added to that total and deleted soon after.
- **Records without a usable time are never deleted.** AI Studio logs how many there are. See [Troubleshooting](#messages-in-the-log).

### Change or remove a period

- **A longer period** keeps from then on what is still there. It doesn't bring anything back.
- **A shorter period** deletes more at the next pass, within ten minutes.
- **Without a period** nothing more expires, but days that already have a daily total stay that way. Chat records that arrive late for such a day are still added to it and deleted.

## How the deletion works

One replica, the leader, looks for expired records every ten minutes. It deletes 1,000 at a time with short pauses in between, and works on each kind of record for at most five minutes. What is left waits for the next pass.

**Chat records take one more step.** AI Studio first adds up each day into its daily total, and deletes the day's records only after that. When you set a period for the first time, there can be many days to add up. **The first passes may then delete no chat records at all.** That is normal.

### See what it does

Full administrators can ask the API:

```bash
curl https://studio.example.com/api/v1/retention-settings \
  -H "Authorization: Bearer $TOKEN"
```

`purge` in the answer says what the deletion is doing. `state` is one of these:

| `state` | Meaning | What to do |
|---|---|---|
| `off` | No period is set, everything is kept | |
| `pending` | A period was just set, and no pass has run yet | Wait ten minutes |
| `running` | It is working. `step` is `summarising` while it adds up chat records, and `deleting` after that | |
| `idle` | The last pass is over. **One kind of record can still have failed,** so look at the last runs too | Check `/retention-runs` |
| `waiting` | Nothing is deleted for now. `reason` says why, and `waiting_until` when it goes on by itself | [The clock](#the-clock) or [older replicas](#replicas-and-upgrades) |
| `failed` | The whole pass failed, for example because the database didn't answer. The next one tries again | Read `reason` |
| `overdue` | No pass has reported for 30 minutes | Check that a replica [leads](./deployment-active-active.md#monitoring), and read its log |

`daily_totals` has how many days of chat records are added up (`days_done`), and how many are left at most (`days_left`).

| Request | Who | Answer |
|---|---|---|
| `GET /api/v1/retention-settings` | Full administrators | Periods, shortest periods, what the deletion does now |
| `GET /api/v1/retention-settings/preview?dataset=proxy_logs&days=90` | Full administrators | How many records a period would delete now, and from when. Changes nothing |
| `GET /api/v1/retention-runs` | Full administrators | The last runs with what they deleted, and their errors |
| `GET /api/v1/retention-removed` | Any administrator | From before which day records were deleted |

The preview counts up to 1,000,000 records and stops after 2 seconds. `records` is `null` if that wasn't enough.

A run ends in one of these ways:

| `outcome` | Meaning |
|---|---|
| `running` | It is still working |
| `done` | It got through everything that had expired. Records [without a usable time](#messages-in-the-log) stay |
| `stopped` | The time was up, AI Studio was shut down, another replica took over, or an older replica appeared. A later pass goes on |
| `interrupted` | AI Studio crashed or lost the database during the run. The number of deleted records is right |
| `failed` | See [When a run fails](#when-a-run-fails) |

A pass that finds nothing to do leaves no run.

In Enterprise Edition, each run that deleted something or failed is also in the [audit trail](./audit-trail.md), by the user "Retention". A failure that repeats is recorded once.

**To be warned,** set an alert on `aistudio_retention_failures_total`. See [Retention metrics](./observability.md#retention-metrics). It doesn't count a wait for an older replica, or passes that don't run at all. So check from time to time that `state` isn't `waiting` or `overdue`.

## When a run fails

The next pass tries again within ten minutes, so first check whether the failure is still there. The other kinds of record go on as usual.

### A day needs a repair

The records of the day don't match the total that AI Studio made of them. The message names the day, how many records were added up, how many of them were deleted, and how many are left. **Nothing more is deleted for that day,** but other days go on.

Don't delete the remaining records yourself. [Repair a day of chat records](./data-retention-repair.md) explains what each message means, how to check it, and how to release the day.

**If the message ends with `the day was sealed with a total that is too low`, act the same day.** Once another record of that day arrives late, the total can't be repaired any more.

If the message says `was not sealed … The next pass tries again`, there is nothing to do. Records changed while the day was being added up.

### No chat records are deleted at all

| The message contains | What to do |
|---|---|
| `the ids of new ones can't be relied on` | The message names the reason, and in most cases the SQL command that repairs it. This happens after `llm_chat_records` was restored or rebuilt on its own. Make a backup, then run the command as given. It never lowers the counter |
| `the ids of new ones can't be relied on: the database server restarted or changed` | Nothing. The next pass tries again |
| `a transaction that writes chat records is still open` | Look for a session in PostgreSQL that has had a transaction open for more than two minutes (`pg_stat_activity`), and end it |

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

> **TO DO before 2.4.0 (TAS-108):** the final load test, with the effect on gateway latency, and the figures for SQLite.

**Avoid long queries on PostgreSQL during a big clean-up.** While one is open, PostgreSQL can't clean up deleted rows. The first search after a restart or on a new day can then take minutes on a large table, and go past the five minutes of a run.

## Backups

- **A backup keeps what was deleted.** If records must be gone after a certain time, your backups need to expire too.
- **Restore the whole database, not single tables.** Records, daily totals and settings belong together. If you restore only `llm_chat_records`, AI Studio can add restored records to the daily totals again, so that **reports count them twice**. It may also stop deleting chat records until it is [repaired](#when-a-run-fails).
- **Expired records from a backup are deleted again.** For proxy logs and compliance events, that can take until the next day or a restart of AI Studio.
- **A restored database has the periods from the time of the backup.** They can be shorter than those you use now. [Check them before you start AI Studio](#keep-restored-records).

### Keep restored records

AI Studio can start to delete as soon as it runs. If you restore a database to get deleted records back, change the periods in it **before you start the first replica**.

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
- **The change isn't in the audit trail,** as the trail doesn't see what is changed in the database directly. Note yourself who changed what, and why. Runs that delete records are still recorded.
- **Nothing checks the change.** AI Studio doesn't ask for the confirmation that a period for compliance events needs: a longer period keeps the earlier confirmation. So use SQL only to switch a period off or to make it longer. Set a new or shorter one in AI Studio.

## See also

- [Analytics](./analytics.md)
- [Compliance Events](./compliance-events.md)
- [Audit Trail](./audit-trail.md): its records have their own retention
- [Context Ledger](./context-ledger.md): its records have their own retention
