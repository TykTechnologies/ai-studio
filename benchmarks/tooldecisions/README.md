# Load of tool decisions

Studio stores one row for each tool call of a coding agent (`tool_decisions`,
Enterprise). This measures how fast it takes uploads, how much space they need
and how fast they are listed, with 10,000 synthetic developers.

Use a throwaway Postgres database and an Enterprise Studio on it, started once
so that the tables exist. Nothing here is for a database you want to keep.

```bash
psql "$DB" -f seed.sql                                  # developers and their tokens
go run . -url http://localhost:8080 -rate 579 -for 3m   # 10,000 x 500 calls a day, peak at 10 times the average
psql "$DB" -v day=2026-12-01 -f fill.sql                # one earlier day of 5 million decisions, about 3 minutes
psql "$DB" -v from=2026-12-01 -v to=2026-12-31 -v dev=77 -f list.sql
```

- `-rate` is decisions per second and `-batch` how many each upload has. Uploads
  are sent on time even when Studio is slow, so the latency includes the wait.
  The run is only valid if `sent late p99` stays at a few milliseconds.
- The latency is of uploads that got a 200, so a run counts only if `answers` has
  nothing else. `0` there is no answer within a minute. `not_kept` and `refused`
  are decisions that Studio answered with a 200 and did not store.
- `-one-user` sends all uploads for one developer, to meet the limit per user.
- `-gap` and `-deny` set the share of calls the rules could not decide or denied.
- Studio drops days past the retention every 10 minutes. To keep more days than
  that, raise `retention_days` in `tool_decision_settings` before `fill.sql`.

## Results, 30 December 2026

Studio at commit b455fef03 with 2 CPUs and Postgres 16 with 4 CPUs and 8 GB, on a
shared machine, with 30 days of 5 million decisions and 60 decisions in an
upload. The slower of two runs. A guide, not a guarantee.

| Decisions per second | Upload p50 | Upload p99 | Answers other than 200 |
|---|---|---|---|
| 579 | 16 ms | 102 ms | 0 |
| 4,000 | 14 ms | 74 ms | 0 |
| 12,000 | 26 ms | 112 ms | 0 |

The number of uploads costs more than the number of decisions. With 10 in an
upload, 579 and 2,000 decisions per second had no errors either. At 4,000 (400
uploads per second) two of three runs did: with the default pool Studio opened
more connections than Postgres accepts. With `DATABASE_MAX_OPEN_CONNS` and
`DATABASE_MAX_IDLE_CONNS` at 40 there were none, and Postgres used about a
quarter of the CPU or less. About 1,200 uploads per second is the limit of this
setup: the p99 was then over a second, also with these settings.

A decision takes about 500 bytes with its indexes. For 1,000 developers with 500
calls a day each that is 0.25 GB a day, or 7.5 GB for the default retention of 30
days. Dropping a day of 2.5 GB took less than 0.2 seconds, and uploads went on.
The size and the drop were measured earlier, at commit 2a51a78af.

`list.sql` over the 30 days: the first page took less than 0.5 seconds for most
filters and 2 seconds for the denies of one user. A filter that matches nothing
and has no index, such as a rule that never matched, took almost a minute.
