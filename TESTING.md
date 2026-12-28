# Testing Guide

This document is the single source of truth for running tests in the Tyk AI Studio (Midsommar) project.

## Quick Start

```bash
# Run all tests (unit + integration) - fastest way to validate changes
make test-all

# Run only unit tests (fast feedback loop)
make test-quick

# Run enterprise tests
make test-all EDITION=ent

# Run with verbose output and coverage
make test-all TEST_VERBOSE=true TEST_COVERAGE=true

# See all available test commands
make test-help
```

## Test Architecture

### Components

| Component | Location | Description |
|-----------|----------|-------------|
| **AI Studio (Go)** | Root | Main application backend (~280 test files) |
| **Microgateway** | `microgateway/` | Edge gateway component (separate go.mod) |
| **Frontend** | `ui/admin-frontend/` | React admin interface (Jest tests) |
| **Plugins** | `enterprise/plugins/`, `community/plugins/` | Plugin integration and E2E tests |
| **UI E2E** | `tests/ui/` | Playwright browser tests |

### Test Types

| Type | Description | Requirements |
|------|-------------|--------------|
| **unit** | Fast, isolated tests | None |
| **integration** | Tests requiring external services | Docker |
| **e2e** | Full end-to-end tests | Docker, built binaries |

### Editions

| Edition | Build Tag | Description |
|---------|-----------|-------------|
| **ce** (Community) | None | Open source features |
| **ent** (Enterprise) | `-tags enterprise` | Enterprise features (requires submodule) |

## Running Tests Locally

### Unified Test Commands

```bash
# Primary commands
make test-all                    # Run unit + integration tests
make test-quick                  # Unit tests only (fast)
make test-ci                     # CI-style tests with coverage

# Component-specific
make test-studio-unit            # AI Studio Go unit tests
make test-studio-integration     # AI Studio integration tests
make test-microgateway-unit      # Microgateway unit tests
make test-microgateway-integration  # Microgateway integration tests
make test-frontend-unit          # Frontend Jest tests
make test-plugins-unit           # Plugin unit tests
make test-plugins-integration    # Plugin integration tests (Docker)
make test-plugins-e2e            # Plugin E2E tests (Docker)
make test-ui-e2e                 # UI Playwright tests
make test-ui-e2e-with-env        # UI tests with auto-started environment
```

### Configuration Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `TEST_EDITION` | auto-detect | `ce` or `ent` |
| `TEST_COMPONENTS` | `studio microgateway frontend plugins` | Space-separated list |
| `TEST_TYPES` | `unit integration` | Space-separated list |
| `TEST_VERBOSE` | `false` | Enable verbose output |
| `TEST_COVERAGE` | `false` | Generate coverage.out |
| `TEST_TIMEOUT` | `30m` | Test timeout duration |

### Examples

```bash
# Test only studio with verbose output
make test-all TEST_COMPONENTS="studio" TEST_VERBOSE=true

# Test only unit tests for enterprise edition
make test-all TEST_TYPES="unit" EDITION=ent

# Test everything with coverage
make test-all TEST_COVERAGE=true

# Test specific components
make test-all TEST_COMPONENTS="studio frontend" TEST_TYPES="unit"
```

## Prerequisites

### For Unit Tests

- Go 1.22+ (check `go.mod` for exact version)
- Node.js 20+ (for frontend tests)

### For Integration Tests

- Docker and Docker Compose
- Enterprise submodule (for enterprise plugin tests)

### For UI E2E Tests

- Docker and Docker Compose
- Chromium browser (installed via Playwright)

### Enterprise Edition Setup

```bash
# Initialize enterprise submodule
make init-enterprise

# Verify edition
make show-edition
```

### Environment Variables

For some tests, you may need:

```bash
# LLM provider keys (for certain integration tests)
export OPENAI_API_KEY=your-key
export ANTHROPIC_AI_KEY=your-key

# License (for enterprise features)
export TYK_AI_LICENSE=your-license
export TYK_AI_SECRET_KEY=your-secret
```

## CI/CD

CI has two speeds: pull requests get a fast, incremental run, and releases
get the full suite, cold.

### Pull requests and main (`.github/workflows/ci-test.yml`)

- **Dependency Guard** runs first. A pull request that changes any `go.mod`,
  `go.sum`, `package.json` or `package-lock.json` (at any depth) stops here
  until a reviewer checks the change and adds the `deps-reviewed` label.
- **Go Unit Tests** (CE and ENT, `-race`): the root, microgateway and, in
  ENT, the enterprise module. **Go Postgres Tests** run the tests that need
  a real PostgreSQL. **Frontend Tests**, **gorm Copy Verification** and
  **Documentation Build** run alongside.
- **CI Gate** is the single check that sums them up.

What makes it fast:

- **Go test cache.** Pushes to `main` save the Go build cache, including
  test results. Pull requests restore it, so a package whose code and test
  inputs are unchanged reports `ok … (cached)` instead of re-running.
  `scripts/stamp-mtimes.sh` gives every file a content-derived mtime, which
  lets cached results survive a fresh checkout. Postgres tests always
  re-run.
- **Path filters.** A pull request that only touches `ui/`, `docs/`,
  `features/`, `read/` or top-level Markdown skips the Go jobs. One that
  doesn't touch `ui/` skips the frontend tests.
- **No coverage** on pull requests.

To re-run everything on a branch, without the cache and with coverage, go to
Actions > "CI Tests" > Run workflow, pick the branch and `mode: full`.

### UI E2E Tests (`.github/workflows/ui-tests.yml`)

Playwright browser tests run on pull requests, on pushes to `main`,
`release-*` and `QA-*`, and in the release gate.

### Release Gate (`.github/workflows/release-gate.yml`)

The full suite, cold:

- CI Tests in `mode: full`: every test re-runs with `-count=1` and
  coverage, and nothing is path-filtered.
- UI E2E.
- The enterprise plugins' unit (`-race`), integration and E2E tests.
- Optionally, the ENT package smoke test.

It runs:

- **Before every release.** `release.yml` publishes nothing and tags
  nothing until the gate has passed on the tagged commit.
- **Nightly** on `main`.
- **By hand** (Actions > "Release Gate" > Run workflow).

Run it by hand on `main` before tagging a release candidate. The tag then
reuses that passing run and the release starts at once. Without one, the
release runs the gate first.

## Writing Tests

### Build Tags

Use build tags to control when tests run:

```go
//go:build integration

package mypackage

import "testing"

func TestMyIntegration(t *testing.T) {
    // This test only runs with -tags integration
}
```

Common tags:
- `integration` - Requires Docker containers
- `e2e` - End-to-end tests
- `enterprise` - Requires enterprise features

### Test Infrastructure

The project provides test infrastructure in `pkg/testinfra/`:

```go
import (
    "context"
    "testing"

    "github.com/TykTechnologies/midsommar/v2/pkg/testinfra/containers"
    "github.com/stretchr/testify/require"
)

func TestWithRedis(t *testing.T) {
    ctx := context.Background()

    // Start a Redis container
    redis, err := containers.NewRedisContainer(ctx, nil)
    require.NoError(t, err)
    defer redis.Close(ctx)

    // Use redis.Addr() for connection
    addr := redis.Addr()
    // ... your test code
}
```

Available containers:
- `RedisContainer` - Single Redis instance
- `RedisClusterContainer` - Redis cluster
- `VaultContainer` - HashiCorp Vault
- `SyslogContainer` - Syslog server
- `ChromaContainer` - Chroma vector DB
- `PgVectorContainer` - PostgreSQL with pgvector
- `QdrantContainer` - Qdrant vector DB
- `WeaviateContainer` - Weaviate vector DB

### Plugin Testing

For plugin tests, see the examples in:
- `enterprise/plugins/advanced-llm-cache/tests/`
- `enterprise/plugins/llm-load-balancer/tests/`

## Coding Agent Conformance Tests

`tests/signinconformance` runs the real Claude Code and Codex against an
Enterprise Studio and Microgateway that it builds from your checkout. Run it
by hand before a release, and when a new version of an agent comes out. You
need Linux, Docker, tmux, the enterprise submodule and `TYK_AI_LICENSE` (in the
environment or in `dev/.env.secrets`).

### Policies

```bash
make test-policy-conformance
```

This installs the current releases of both agents in containers and takes
about 15 minutes. Claude Code uses a private address, Codex a private and a
public one. For each, the test checks that:

- The files of a policy pack install, and the agent signs in with its own login.
- The agent is served the settings of the assigned policy, and refuses a
  command that the policy denies.
- A new version of the policy takes effect without another sign-in.
- Studio records the verified agent type and policy version with each call.
- After the App's credential is switched off, the agent gets no settings and
  no calls through.

The model vendor is always a mock, so the test needs no vendor key and says
nothing about real model answers. Codex uses its copy of the settings for up to
an hour; the test removes that copy instead of waiting. The addresses are on
Docker networks without internet access: a real VPN, single sign-on, macOS and
Windows are not covered.

The test also runs every night on `main`. To start it there by hand, use
Actions > "Coding Agent Policies" > Run workflow. The job summary lists the
versions and the results. No pull request or release waits for this workflow.

| Variable | Use |
|---|---|
| `SIGNIN_CLAUDE_VERSION`, `SIGNIN_CODEX_VERSION` | Test these versions instead of the current releases |
| `SIGNIN_REPORT` | Append the versions and results to this file (absolute path), as a Markdown table |
| `SIGNIN_KEEP_DIR` | Keep logs, databases and the agents' home folders here. They can contain sign-in tokens, so delete the folder afterwards |

### Sign-in

```bash
make test-signin-conformance                      # everything, about 45 minutes
SIGNIN_RUN=TestCodex make test-signin-conformance # one agent
```

This also covers token renewal, two sessions of Claude Code on one sign-in,
sign-out and an outage of Studio. With `SIGNIN_POSTGRES_URL` (the URL of a
Postgres server, with a user that may create databases), the two sessions also run against two
Studio replicas. It needs `claude` on the `PATH` too, except with
`SIGNIN_RUN=TestCodex` or `SIGNIN_RUN=TestPolicy`.
`tests/signinconformance/doc.go` lists all settings, including the ones that
use a real vendor and cost money.

### Settings schemas

```bash
make agent-schemas-drift          # compare
make agent-schemas-drift UPDATE=1 # and replace the pinned copies
```

This compares the pinned settings schemas of the agents
(`pkg/agentpolicy/vendorschema`) with what the vendors publish now, so it needs
internet access. The "Agent Settings Schemas Drift" workflow runs it every
Monday. A difference shows as a warning and in the job summary; the workflow
does not fail. After an update, review the new schemas and their licenses and
run the tests of `pkg/agentpolicy`.

## Spend Anomaly Test Harness (TAS-64)

Spend anomaly detection is tested with seeded traffic. A scenario plus a
seed always produces the same rows. Then an evaluation is run at a chosen
instant, so the test never waits for the clock. The harness has three
parts:

- `services/spendanomaly/trafficgen`: the scenarios and the generator. It
  creates its own sim Team, Apps, LLMs and model prices and writes
  `llm_chat_records` rows, or sends them as edge analytics pulses.
- `cmd/spend-traffic`: the command line front end.
- `POST /api/v1/spend-anomalies/evaluate?at=<RFC 3339>`: runs the roll-up
  and every evaluation due at `at`, synchronously, and returns what each run
  found. It exists only when Studio runs with
  `SPEND_ANOMALIES_TEST_HARNESS=true`. It is for full administrators only,
  and answers 404 while `SPEND_ANOMALIES_ENABLED` is off. Harness mode also
  stops the background scheduler, so evaluations happen only when you ask
  for them. Never set it in production; Studio logs a warning at startup
  when it is on.

### Automated tests

```bash
# Generator, CLI and the evaluate endpoint (SQLite)
go test ./services/spendanomaly/... ./cmd/spend-traffic/
go test ./api/ -run SpendAnomal

# The same on Postgres too: the *_Postgres tests run each case on SQLite
# and Postgres (pgtest.ForEachEngine). CI runs them in the spend-anomalies
# suite of scripts/ci-postgres-tests.sh.
DATABASE_URL='postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable' \
  PGTEST_REQUIRED=1 go test ./services/spendanomaly/...

# Enterprise build
GOWORK=$PWD/enterprise.work go test -tags enterprise ./services/spendanomaly/... ./cmd/spend-traffic/
```

In Go tests, use the generator directly:

```go
ds, err := trafficgen.Generate("spike", trafficgen.Options{Seed: 1, Start: start})
ids, err := trafficgen.WriteDB(ctx, db, ds, 0)
for _, at := range ds.EvaluateAt {
    runs, err := runner.RunAt(ctx, at)
    // ...
}
```

### Scenarios

Every scenario has `--days` of history (28 by default) before an *event
day*. Times below are relative to the start of the event day (00:00 UTC).
The usual App spends about $5 an hour: 20 requests of about $0.25, with a
daily profile (half the rate at 03:00, 1.5 times at 15:00) and ±10% hourly
noise. The CLI prints the expected result of each scenario and the
instants to evaluate at. `spend-traffic --list` shows them all.

| Scenario | Traffic | Expected result |
|---|---|---|
| `steady` | One App at about $5/h, through the whole event day | No anomaly |
| `spike` | 4x the requests from 12:00 to 13:00 | One hourly anomaly on the App (driver volume). The org and LLM candidates are suppressed into its related scopes |
| `model_switch` | The same requests from 00:00 to 06:00, on a model 10x the price | Hourly anomalies on the App from the first hour (driver mix) |
| `loop` | 8x the requests from 00:00 to 06:00 at the usual size | Hourly anomalies on the App (driver volume) |
| `idle` | A second App, idle since one request on day one, spends about $6.80 (the usual App's noon rate) from 12:00 to 13:00 | An hourly anomaly on the idle App, reported as new activity (expected 0). The busy App stays in band |
| `flapping` | 4x and normal hours alternate from 08:00 to 16:00 | One anomaly opens at 08:00 and is updated, never reopened. It does not resolve, because in-band hours never come 3 in a row |
| `multi_currency` | One App spends in USD and EUR; EUR is 4x from 12:00 to 13:00 | One EUR hourly anomaly; USD stays in band. Currencies are never added together |
| `new_app` | A new App first seen at 09:00, at $3/h | A `new_spender` anomaly (confidence low) once its spend reaches the $5 daily floor, raised at most once |
| `tiny_org` | An org at $0.20/h reaches $1.50 from 12:00 to 13:00 | An hourly anomaly: $1.50 clears the $1 hourly floor (TAS-63 AC6) |
| `large_org` | 40 Apps at about $50/h each (about $48k a day, hourly floor about $100); at 12:00 app-01 doubles and app-02 goes 6x | Only app-02 raises. app-01's excess (about $50) stays under the floor, and there is no org anomaly |
| `early_signal` | 5x the requests from 00:00, generated up to 08:00 | At 08:00, an `early_signal` anomaly projects about 5x the day's expected spend. The latest complete hour (06:00, due at 07:05) also raises an hourly anomaly |
| `large_request` | One 2M-token request ($20) at 12:30 among the usual traffic | An hourly anomaly (driver size) |
| `unpriced` | A model with no price: 10 requests of 1,200 tokens an hour; 200 small requests from 12:00 to 13:00 | A requests anomaly: 200 clears the 50 requests/h floor, while tokens (about 24k) stay under their band (about 62k) |
| `unpriced_tokens` | The same model and baseline; the usual 10 requests at 20x the size from 12:00 to 13:00 | A tokens anomaly: about 240k tokens clears the 50k tokens/h floor, while requests stay in band |
| `no_noise` | One App at about $5/h with ±30% hourly noise, history only | No candidates at any hour of the last day (TAS-63 AC5) |

Only one metric is reported per scope, currency and window: cost, then
tokens, then requests. The unpriced floors (50 requests and 50k tokens an
hour) and the sensitivity are awaiting product sign-off. If they change,
the expected results of `unpriced` and `unpriced_tokens` change with them.

### QA runbook on the dev stack

The dev stack is shared: agree on it before starting it. Use a probe
account, never your own login (one session per user).

1. **Turn the harness on.** Add the harness flag to `dev/.env` (detection
   itself is on by default) and start (or restart) Studio:

   ```bash
   cat >> dev/.env <<'ENV'
   SPEND_ANOMALIES_TEST_HARNESS=true
   ENV
   make dev-full-ent        # Enterprise; make dev-full for Community
   # already running: make dev-restart-studio
   make dev-tail-studio     # look for the SPEND_ANOMALIES_TEST_HARNESS warning
   ```

2. **Get an administrator API key.** In the admin UI, under Users, create
   a service account with administrator rights (Administrator, or the
   administrator role where Enterprise roles are in use). Its API key is
   shown once; copy it.

   ```bash
   export SPEND_TRAFFIC_API_TOKEN=<the service account's key>
   export DB='postgres://postgres:postgres@localhost:55432/midsommar?sslmode=disable'
   # Studio's key, so the sim LLMs' secrets are stored encrypted, as Studio stores them
   export TYK_AI_SECRET_KEY=$(grep '^TYK_AI_SECRET_KEY=' dev/.env | cut -d= -f2-)
   go build -o /tmp/spend-traffic ./cmd/spend-traffic
   ```

   To see owner notifications, pass `--owner-id <probe user id>` so the sim
   Apps belong to the probe account. Without it the Apps have no owner and
   only administrators are notified.

3. **Run a scenario and evaluate it.**

   ```bash
   /tmp/spend-traffic --scenario spike --seed 1 --db "$DB" --api http://localhost:8080
   ```

   The command prints the scenario's expected result, the event window and
   the instants to evaluate at. It writes the rows, then calls the evaluate
   endpoint at each instant in order and prints each response (abridged
   here):

   ```json
   {"at": "...", "runs": [{"kind": "hourly", "granularity": "hour",
     "window_start": "...", "window_end": "...", "evaluated": 3, "in_band": 2,
     "candidates": [{"scope_type": "app", "scope_name": "sim-spike-s1-app",
       "currency": "USD", "metric": "cost", "type": "hourly", "expected": ...,
       "band_upper": ..., "floor": ..., "actual": ..., "excess": ...,
       "deviation_pct": ..., "severity": "...", "confidence": "...",
       "driver": "volume"}]}]}
   ```

   `at` is treated as the current time. A run first rolls up, then
   evaluates every window due at `at` after the last evaluated one: an hour
   H is due at H+1h05, a day D at D+24h05, and an early signal 15 minutes
   after the last one. On a fresh stack the first run evaluates only the
   latest window due (one hour, plus one day if one is due), never the
   history before it. Later runs catch up on every window due since. So
   run the instants in increasing order: an `at` at or before the last
   evaluated window is a no-op.

   Compare the candidates with the scenario's expected result. Then check
   the anomaly on the Spend anomalies page, the notifications and the audit
   log.

   To evaluate by hand, leave out `--api` and call:

   ```bash
   curl -s -X POST -H "Authorization: Bearer $SPEND_TRAFFIC_API_TOKEN" \
     "http://localhost:8080/api/v1/spend-anomalies/evaluate?at=2026-12-06T13:05:00Z"
   ```

   Without `--db`, the command is a dry run: it only prints the plan.

4. **Reset between scenarios.** Run one scenario at a time. The floors
   are scaled from the whole installation's spend, the org scope adds up
   every App, and the evaluated windows are tracked for the whole
   installation. A second scenario on the same days would therefore change
   the first one's floors and org totals, and its instants would be no-ops.
   Before the next scenario, remove the sim spend and the detection state:

   ```sql
   DELETE FROM llm_chat_records WHERE app_id IN (SELECT id FROM apps WHERE name LIKE 'sim-%');
   DELETE FROM proxy_logs WHERE app_id IN (SELECT id FROM apps WHERE name LIKE 'sim-%');
   DELETE FROM spend_rollup_hours;
   DELETE FROM spend_anomaly_exclusions;
   DELETE FROM spend_anomaly_outbox;
   DELETE FROM spend_anomalies;
   DELETE FROM spend_anomaly_state;
   ```

   Mutes and settings are kept. Cancel any mute you created on a sim scope
   if the next scenario must not see it.

   With no state row, the next roll-up starts afresh: it rebuilds 35 days
   of rollups (real traffic included) from the remaining records, and the
   next evaluation behaves as on a fresh stack. The sim Apps, LLMs, Team and
   prices stay, and are reused. `make dev-clean` (an empty database) works
   too.
   - Every sim object is named `sim-<scenario>-s<seed>-<part>`, so each
     seed has Apps of its own.
   - A scenario and seed is written once, through either path: writing it
     again over its own rows is refused, as it would double the spend.
     After the reset above, the same seed can be written again.
   - By default the event day is yesterday. `--start YYYY-MM-DD` fixes the
     first history day instead, and `--days` sets the history length.

5. **Through the edge path.** `--via-edge` sends the rows as Microgateway
   analytics pulses to the hub's gRPC receiver (port 50051), the path edge
   traffic takes. `--db` is still needed: the sim Apps, LLMs and prices are
   created there, and the pulses refer to their IDs.

   ```bash
   EDGE_TOKEN=$(grep '^GRPC_AUTH_TOKEN=' dev/.env | cut -d= -f2-)
   /tmp/spend-traffic --scenario spike --seed 2 --db "$DB" \
     --via-edge --edge-token "$EDGE_TOKEN" --api http://localhost:8080
   ```

   - `--replay` sends every pulse twice. The hub must store each one once,
     so the row count equals the records the command reports.
   - The pulses carry a boot ID made from the scenario and seed. After the
     reset above, pass a new `--boot-id` to send the scenario again: the hub
     remembers the pulses it stored, and would acknowledge them without
     writing anything.
   - A wrong `--edge-token` fails on the first pulse with
     `Unauthenticated`.
   - `--late-flush` holds back the pulses for the event window. It sends
     them only after the evaluation, as an edge that was offline would. The
     late rows must be counted as late and must not re-evaluate a window
     that was already evaluated.

   Check the row counts:

   ```sql
   SELECT a.name, COUNT(*), SUM(r.cost) / 10000 AS dollars
   FROM llm_chat_records r JOIN apps a ON a.id = r.app_id
   WHERE a.name LIKE 'sim-%' GROUP BY a.name ORDER BY a.name;
   ```

6. **Community edition.** Repeat a few scenarios on `make dev-full` with no
   license. Team scopes are not evaluated there.

7. **Flag off.** Set `SPEND_ANOMALIES_ENABLED=false` (removing it leaves
   detection on, the default) and restart Studio. The evaluate endpoint and the spend anomaly routes
   answer 404, and the navigation entry is gone. Without
   `SPEND_ANOMALIES_TEST_HARNESS`, the evaluate endpoint does not exist.

## Troubleshooting

### Tests Timeout

Increase the timeout:
```bash
make test-all TEST_TIMEOUT=60m
```

### Enterprise Tests Skip

Ensure the enterprise submodule is initialized:
```bash
make init-enterprise
make show-edition  # Should show "ent"
```

### Docker Container Issues

Clean up and retry:
```bash
docker compose -f tests/compose.yml down -v --remove-orphans
make test-plugins-integration
```

### Frontend Tests Fail

Ensure dependencies are installed:
```bash
cd ui/admin-frontend
rm -rf node_modules
npm ci
npm test
```

### Coverage Report

Generate and view coverage:
```bash
make test-all TEST_COVERAGE=true
go tool cover -html=coverage.out -o coverage.html
open coverage.html
```

### Debugging Specific Tests

Run a single test with verbose output:
```bash
# Go test
go test -v -run TestMyFunction ./path/to/package/...

# With enterprise tag
go test -v -tags enterprise -run TestMyFunction ./path/to/package/...
```

## Projects (TAS-78/79/80)

Projects are specified in [features/Projects.md](features/Projects.md). They are Enterprise, so most of their behavior is tested with `-tags enterprise`. The Community Edition stub is tested without the tag.

### Unit and Postgres tests

| What | Where |
|---|---|
| Budget code rules, settings defaults, `KeepProjectID`, budget helpers | `models/project_test.go` |
| Budget code uniqueness (live rows, without regard to case), partial unique indexes (one pending invite per user or email, one personal key per user), the App project guard | `models/project_test.go`, the `*_Postgres` tests |
| Community Edition stub: every management call is 402, the request path has no projects, error codes and statuses | `services/projects/community_test.go` |

The `*_Postgres` tests run in the `studio` suite of `scripts/ci-postgres-tests.sh` (package `./models/`). Run them locally against a disposable Postgres:

```bash
docker run -d --name projects-pg -p 127.0.0.1:55470:5432 -e POSTGRES_PASSWORD=postgres postgres:16
DATABASE_URL='postgres://postgres:postgres@127.0.0.1:55470/postgres?sslmode=disable' PGTEST_REQUIRED=1 \
  go test -count=1 -run 'Project' ./models/
go test -count=1 ./services/projects/
```

`PGTEST_REQUIRED=1` fails instead of skipping when the database is missing. In a pull request, check the "Go Postgres Tests" job log for `--- PASS: Test...Project..._Postgres` lines: a skipped test shows `--- SKIP`.

A schema change to a project table needs `make schema-golden` (Studio tables in `models/testdata/schema/`, edge tables in `microgateway/internal/database/testdata/schema/`).

### Live checks on the dev stack

Attribution, enforcement and personal keys are App-keyed and cross the gateway, the analytics writer and the edge sync, so they are also checked end to end on the dev stack:

1. Start the full Enterprise stack with a Microgateway: `make dev-full-ent` (Studio API `:8080`, embedded gateway `:9090`, Microgateway `:8081` in namespace `default`). The dev database is shared, so record starting counts (for example `select max(id) from llm_chat_records`) and measure only rows after them.
2. Log in as a **probe account** (for example `probe-projects@tyk.io`, registered and then promoted to administrator in the dev database), never as an account a person is using: Studio keeps one session per user, so a script login logs that person out. Create member probes through `POST /api/v1/users` with `email_verified: true`, and use each probe's API key (`POST /common/me/api-key/roll`) for its calls.
3. Point a test LLM at a deterministic upstream on `midsommar-dev-network`: an OpenAI-shaped server that answers fixed `usage` figures, so every request has a known cost under a test model price, and that logs the headers it receives. The upstream must never see `X-Tyk-Project`.
4. Create a project, invite the probes, accept as each probe, and read the member key from the portal API. Send requests through the embedded gateway and the Microgateway with the member key, a pinned ordinary App's key and a personal key, with and without `X-Tyk-Project`, and check the status, the error code and the `X-Tyk-Project` response header against the table in features/Projects.md section 5.
5. For edge checks, push the namespace (`POST /api/v1/namespaces/default/reload`) and wait for `GET /api/v1/sync/status/default` to show the edge in sync before sending requests. For the old-edge checks, run a second Enterprise Microgateway built from a commit before the edge projects work, against the same hub and namespace: member and pinned App keys and project ceilings must work, and personal keys must be refused.

Check the spend records after the requests:

```sql
-- Every record of a project App carries that project and its code; expect no rows.
select r.id, r.app_id, a.project_id, r.project_id, r.budget_code
from llm_chat_records r join apps a on a.id = r.app_id
where r.id > :start and r.interaction_type <> 'chat'
  and (r.project_id is distinct from a.project_id
       or (r.project_id is not null and r.budget_code = '')
       or (r.project_id is null and r.budget_code <> ''));

-- Totals reconcile for any range: projects + unattributed = total, per currency.
select currency,
       sum(cost) filter (where project_id is not null) / 10000 as in_projects,
       sum(cost) filter (where project_id is null) / 10000     as unattributed,
       sum(cost) / 10000                                        as total
from llm_chat_records
where deleted_at is null and time_stamp >= :from and time_stamp < :to
group by currency;
```

`llm_chat_records.cost` is stored multiplied by 10000. A re-pinned ordinary App can show records with its old project for up to a minute after the change (the stamper's cache), which the first query reports as expected rows.

## Legacy Test Commands

These commands still work but `test-all` is preferred:

```bash
make test                        # Basic Go tests (studio + microgateway)
make test-integration            # Enterprise plugin integration tests
make test-integration-plugin-cache  # Cache plugin tests
make test-integration-plugin-cache-full  # Full cache plugin tests
```

## Test File Locations

| Test Type | Location Pattern |
|-----------|------------------|
| Go unit tests | `*_test.go` co-located with source |
| Go integration tests | `tests/integration/` or `*/tests/integration/` |
| Frontend tests | `*.test.js` in `ui/admin-frontend/src/` |
| UI E2E tests | `tests/ui/tests/*.spec.ts` |
| Plugin tests | `enterprise/plugins/*/tests/` |
