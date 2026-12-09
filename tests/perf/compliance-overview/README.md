# Compliance overview perf kit

Reproducible, prod-sized timing of the Compliance overview (`/admin/compliance`)
and its five API requests, for comparing builds on the same data. Manual tool:
nothing here runs in CI.

| File | What it does |
|---|---|
| `generate.sql` | Seeded 5M-row dataset (proxy_logs, compliance_events, llm_chat_records, apps, llms, users) in a disposable Postgres database whose name starts with `perf`. See its header for the data shape. |
| `flag-triggers.sql` | Optional insert triggers that classify proxy_logs rows (`blocked`, `block_type`) and compliance_events (`action`, `request_id`) as the gateway writes them, for a "flag" dataset. |
| `run-studio.sh` | Runs an enterprise Studio binary against the perf database. |
| `bench.sh` | Times the five requests (isolated and as the page loads them), optionally cold, and saves their JSON. |
| `matrix.sh` | Starts a build, benches the 7- and 30-day windows, stops it. |
| `compare.sh` | Compares the JSON of two bench runs (identical / equal after normalizing / different). |
| `summarize.py` | Median [min-max] per request over repeated rounds. |
| `classify/` | Prints `models.ClassifyBlock` for `code\|body` lines on stdin (checks the flag dataset). |
| `measure.sql` | Read-only sizes and EXPLAIN (ANALYZE, BUFFERS) of the overview's queries on a production read replica. |

## Recipe

Use your own Postgres container. Don't point any of this at a shared or
production database: `generate.sql` truncates tables (it refuses database
names that don't start with `perf`).

```sh
KIT=$PWD/tests/perf/compliance-overview      # from the repo root
# 1. A disposable Postgres. 3 GB memory and 128 MB shared_buffers model a large
#    install whose 30-day window doesn't fit in memory; max_wal_size bounds disk.
docker run -d --name perf-pg -e POSTGRES_PASSWORD=pg --shm-size=1g --memory 3g --memory-swap 3g \
  -p 127.0.0.1:55432:5432 postgres:16 -c shared_buffers=128MB -c work_mem=64MB -c max_wal_size=1GB
docker exec perf-pg psql -U postgres -c 'create database perf'
# 2. Enterprise Studio without the UI build:
mkdir -p docs/site/dist && echo '<html></html>' > docs/site/dist/index.html   # docs embed placeholder
make ent-link
GOWORK=$PWD/enterprise.work CGO_ENABLED=1 go build -tags "enterprise studio_noui" -o /tmp/studio-x .
# 3. Boot once to create the schema, stop it, then generate (25-45 min, ~34 GB):
$KIT/run-studio.sh /tmp/studio-x /tmp/studio.log &
#    wait until curl http://127.0.0.1:18600/auth/config returns 200, then: pkill -x studio-x
docker exec -i perf-pg psql -U postgres -d perf -X -v anchor=$(date -u -d tomorrow +%F) < $KIT/generate.sql
#    (small trial: -v rows=20000 -v days=10 -v apps=50 -v llms=10 -v users=20)
# 4. The cold-cache helper database that bench.sh FLUSH=1 reads (~250 MB):
docker exec perf-pg psql -U postgres -c 'create database perf_flush'
docker exec perf-pg psql -U postgres -d perf_flush -c \
  "create table f as select i as id, repeat('x', 960) as pad from generate_series(1, 240000) i;
   create index f_id_idx on f (id); analyze f"
# 5. Bench a build, three cold rounds (ANCHOR = the generator's anchor):
for r in 1 2 3; do FLUSH=1 ANCHOR=<anchor> PAGE_EPS="summary high-risk-apps policy-violations" \
  $KIT/matrix.sh new-r$r /tmp/studio-x perf /tmp/bench 1; done
python3 $KIT/summarize.py /tmp/bench new old
$KIT/compare.sh /tmp/bench/old-r1-30d /tmp/bench/new-r1-30d
```

Defaults: Postgres on 127.0.0.1:55432 (`PERF_PG_PORT`), database `perf`
(`PERF_DB`), container `perf-pg` (`PG_CONTAINER`), Studio on 18600
(`STUDIO_PORT`; proxy +1000, gRPC +32000). `PAGE_EPS` lists the requests the
page sends on load; leave it unset to send all five at once.

Auth: the generator creates `perf-admin@example.com` / `perf-admin-pass`
(admin) with API key `perf-admin-key`, which bench.sh sends as a Bearer token.
run-studio.sh reads `TYK_AI_LICENSE` from `LICENSE_FILE` (default the repo's
gitignored `dev/.env.secrets`) and never prints it.

## Flag dataset

The default dataset leaves `blocked` and `block_type` NULL, as rows written
before those columns existed. For rows classified as a current gateway writes
them, generate into a fresh database with the triggers installed:

```sh
docker exec perf-pg psql -U postgres -c 'create database perf_flag'
#   boot the build once against perf_flag to create the schema (step 3), then:
docker exec -i perf-pg psql -U postgres -d perf_flag < $KIT/flag-triggers.sql
docker exec -i perf-pg psql -U postgres -d perf_flag -X -v anchor=<anchor> < $KIT/generate.sql
docker exec -i perf-pg psql -U postgres -d perf_flag -v drop=1 < $KIT/flag-triggers.sql
# check: every distinct 400/403 row against models.ClassifyBlock
go build -o /tmp/classify ./tests/perf/compliance-overview/classify
```

proxy_logs then matches `perf` row for row. compliance_events and chat-record
costs have the same totals but can land on different rows (the generator's
per-row `random()` follows the scan order, which the newer schema's indexes can
change), and budgets depend on the day the generator runs. To compare figures
between builds, run both on the same database.

## Lessons

- **Cold means both caches.** A memory cap alone doesn't evict the OS page
  cache (cache charged to a removed cgroup stays hot). `FLUSH=1` churns
  shared_buffers and drops the page cache of every data file before each
  request.
- **Keep the heap in time order.** Check
  `SELECT attname, correlation FROM pg_stats WHERE tablename = 'proxy_logs' AND attname IN ('time_stamp', 'id')`
  (expect about 1.0). Full-table UPDATEs followed by VACUUM FULL, or batched
  UPDATE+VACUUM, scramble it (0.75-0.9 in our runs) and bias every plan that
  reads a window. Classify at insert time instead (flag-triggers.sql).
- **Check free disk first.** A database is ~34 GB; a copy
  (`CREATE DATABASE ... TEMPLATE`) needs as much again, and a full-table UPDATE
  another ~15 GB. Stop well before the volume fills.
- **Compare like with like.** Same database, same day (budget alerts depend on
  "now"), alternating builds, at least three rounds; report the median with min-max.
- **Read the plan.** An expression such as a CASE in GROUP BY can be estimated at
  one group per row and keep the aggregation serial. Capture cold plans with
  auto_explain (`log_analyze`, `log_buffers`) and look for Gather and
  Partial HashAggregate.
