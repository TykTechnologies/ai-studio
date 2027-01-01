# Data Retention (TAS-108)

The leader deletes chat records, proxy logs and compliance events that are older than a period set for each. By default everything is kept. Community and Enterprise, PostgreSQL and SQLite. User documentation: [Data Retention](../docs/site/docs/data-retention.md).

## Parts

| Part | Where |
|---|---|
| Periods, minimums and warnings | `services/retention`: `settings.go`, `limits.go` |
| Loop on the leader, older replicas, audit records | `loop.go`, started by `pkg/studio` |
| A pass, its runs, the check after a chat run | `pass.go` |
| Deleting in batches | `purge.go` |
| Daily totals: settle, seal, late records | `seal.go`; the ids that this relies on: `ids.go` |
| The clock | `clock.go` |
| Status, preview | `status.go`, `preview.go` |
| API | `api/retention_handlers.go` |
| Settings page (**Settings > Data retention**) | `ui/admin-frontend/src/admin/pages/RetentionSettings.js`, `components/retention/` |
| Notice on pages | `ui/admin-frontend/src/admin/components/common/RemovedByRetention.js` |
| Tables | `models/retention.go`: `retention_settings`, `retention_runs`, `retention_status`, `usage_daily`, `usage_daily_state`; `models/vcs_reference.go`: `repository_usage_daily` |
| Metrics | `metrics/retention.go` |

## Rules

- **A chat record is deleted only after its UTC day was sealed.** Sealing adds the day's records up to a highest id into `usage_daily`, and per repository into `repository_usage_daily`, and stores that id in `usage_daily_state`, in one transaction. Days are sealed oldest first.
    - Before that, `Settle` waits 2 minutes, so that no record with a lower id can still appear. That is why the ids have to be given out in order (`ErrIDs`).
    - After that, a minute has to pass, so that no report still reads the records.
- **Reports read a sealed day from `usage_daily` and other days from the records.** A new query of the three tables must be classified in `queries_test.go`.
- **A late record** (sealed day, higher id) is added to the summary and deleted in the same transaction. This goes on without a period.
- **The counts must match.** `usage_daily_state` has how many records were summed and how many of them were deleted. If those and what is left don't add up, nothing more of that day is deleted (`CountError`).
- **Proxy logs and compliance events** go when both `time_stamp` and `created_at` are before the cutoff. Records without a usable time stay, and are counted once for each cutoff.
- **The cutoff is a UTC midnight.** Each `DELETE` checks the setting and the minimum again, so a longer period takes effect at once.
- **The minimum** is the longest need of the readers in `limits.go`. It is applied when a period is saved and in every pass.
- **Saving** (`Service.Save`, `PUT /retention-settings/{dataset}`, full administrators) needs the `updated_at` that was read, and answers 409 if the setting was changed since. Left-out fields are refused, as `null` means "keep everything".
- **A confirmation** is needed when a period can delete more than before, and for every period for compliance events, as nothing of them stays. The server decides (`confirmBelow` in `settings.go`) and tells the page with `confirm_below_days`: a period below it needs a confirmation, and with `null` each one does.
- **Changes are audited** (Enterprise) with the setting before and after, through `audit.ReportChange`.
- **Nothing is deleted** while a live replica has no `policy_format` in `cluster_nodes` (older than 2.4), or while a clock is in doubt.

## A pass

Every 10 minutes and when a replica starts to lead: proxy logs, compliance events, chat records, then late records. Each works for at most 5 minutes, in batches of 1,000 with pauses.

- **Position:** a batch goes on after the last row deleted, and a stopped run at the same place in the next pass. The last search starts from the oldest row again. For proxy logs and compliance events, a cutoff that is done isn't searched again. This is kept in memory.
- **Check:** after a chat run that got through all its work, `checkDeleted` looks for records that should be gone, only in days for which `usage_daily_state` has more records than were deleted. It counts up to 1,000 in at most 30 seconds. It doesn't notice soft-deleted records.
- **Runs:** `retention_runs` has a row for each run that did something or failed. A failure that repeats without deleting anything updates its row.
- **Status:** the leader writes `retention_status`. `failed` means that the pass failed as a whole; the failure of one data set is only in `retention_runs`, and in `last_runs` of the API.

## Known limits

- A chat record with a time of `-infinity`, which only an import into PostgreSQL can store, makes the late records task fail in every pass.
- The tables aren't partitioned, and the space on disk isn't given back.
