#!/usr/bin/env bash
# Runs the Postgres-gated Go tests for CI (the Go Postgres Tests job).
#
# Every test package runs in a go test of its own, on a database of its
# own, PG_TEST_JOBS at a time. The packages used to share one database and
# so ran one after another (-p 1), which also serialised their builds; a
# database per package removes the reason for that. The enterprise packages
# are compiled once up front, before their tests start, so parallel runs do
# not compile the same packages side by side.
#
# Each package's output is printed whole when it finishes (failures without
# a collapsed group), and every run's go test -json stream is kept in
# $PG_TEST_OUT for the timings summary.
#
#   scripts/ci-postgres-tests.sh
#
# Environment:
#   PG_BASE_URL   server to create databases on
#                 (default postgres://postgres:postgres@localhost:5432)
#   PG_TEST_JOBS  go test runs at a time (default 4)
#   PG_TEST_OUT   directory for logs and JSON (default $RUNNER_TEMP/pg-tests)
#   FORK_PR=true  skip the enterprise suites (forks have only a stub)
#
# A suite of the root module with the enterprise tag (ent-failover,
# ent-license-before-write) is built
# through the enterprise workspace (GOWORK=enterprise.work) with the
# enterprise files of core packages linked in (scripts/enterprise-link-tests.sh).
#
# Docker is needed as well as the server: the failover tests start a
# Postgres pair of their own (PGPAIR_REQUIRED is set below), and the rate
# limiter's tests a Redis (RATELIMIT_E2E_REQUIRED).
set -uo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"
BASE=${PG_BASE_URL:-postgres://postgres:postgres@localhost:5432}
JOBS=${PG_TEST_JOBS:-4}
OUT=${PG_TEST_OUT:-${RUNNER_TEMP:-/tmp}/pg-tests}
TEE="$ROOT/scripts/gotest-json.py"
mkdir -p "$OUT"

# Tests that fail a database over start their own Postgres pair in Docker
# (containers.StartPostgresPair), which skips when Docker is missing. Here a
# skip would pass for a test that never ran, so a missing Docker fails them.
export PGPAIR_REQUIRED=1
# The same for the SQLite-and-Postgres cases of pkg/testinfra/pgtest
# (ForEachEngine): without a working DATABASE_URL they fail, not skip.
export PGTEST_REQUIRED=1
# The same for the rate limiter's Redis tests (pkg/testinfra/containers):
# without Docker or a container they fail, not skip.
export RATELIMIT_E2E_REQUIRED=1

# Suites: label | module dir | build tags | -run regexp | DSN variables | packages
#
# Every run gets DATABASE_URL pointing at its own database. A DSN variable
# listed plainly points at the same database; VAR=own gets a second
# database (the budget tracker test drops and recreates its tables, and the
# edge schema has its own apps/llms tables).
SUITES=$(cat <<'EOF'
# Studio's Postgres-specific tests, and pkg/testinfra/pgtest's own. The
# concurrent index builds (proxy_logs window index) run on Postgres here;
# elsewhere they skip.
studio|.||PostgreSQL|_Postgres|InTransaction|EnsureInDefaultCatalogue|TestUpdateModelPriceAndRecalculate|TestBackfillUnpricedHistory|TestProxyLogWindowIndex_|TestConcurrentIndexBuilds_||./models/ ./services/ ./services/projects/ ./pkg/studio/ ./analytics/ ./pkg/testinfra/pgtest/ ./pkg/testinfra/pgtemplate/
# The pricing regression suite: price changes against recorded history.
pricing|.||TestPricingRegression||./proxy/ ./api/
# The performance timings and attempt markers the proxy records (TAS-135):
# measured values and NULLs as written.
proxy-performance|.||TestPerformanceRecord_.*_Postgres||./proxy/
# The by-external-id API routes (declarative management, TAS-49) through
# the real handlers on Postgres: resource versions, applies, D2.
external-ids-api|.||ByExternalID.*_Postgres||./api/
# The same for the Enterprise-only types (filters).
ent-external-ids-api|.|enterprise|ByExternalID.*_Postgres||./api/
# The token authentication API (TAS-51) with the Enterprise service.
ent-token-auth-api|.|enterprise|TokenAuth.*_Postgres||./api/
# The chat queue (LISTEN/NOTIFY), config and startup.
queue-config-startup|.||||./chat_session/ ./config/ ./startup/
# The cluster code runs on every Postgres deployment: the event log and
# node registry, the shared LISTEN connection, durable pushes and the
# leader lease. The push and lease tests run their SQLite and Postgres
# cases side by side. The partition maintainer runs under that lease.
cluster|.||||./pkg/cluster/ ./pkg/pglisten/ ./pkg/partition/ ./services/pushes/ ./services/scheduler/
# Pushes and the event-bus relay across several control-server replicas on
# one database, the budget usage tracker's queries and the pricing
# regression suite's hub budget periods.
grpc|.||TestPushCluster_|TestRelay_|_Postgres|TestPricingRegression|BUDGET_TEST_POSTGRES_DSN=own|./grpc/
# The edge's own database: its services and its schema. Most of these tests
# run on SQLite and Postgres through a helper that skips the Postgres case
# without the DSN, whatever the test is called, so the packages run whole: a
# pattern of names missed them. Both editions, as each has tests of its own.
mgw|microgateway|||MGW_TEST_POSTGRES_DSN=own|./internal/services/ ./internal/database/
ent-mgw|microgateway|enterprise||MGW_TEST_POSTGRES_DSN=own|./internal/services/
# Real edges against several Studio replicas sharing DATABASE_URL (a schema
# per test): pushes land whatever happens to the connections.
mgw-cluster|microgateway||||./tests/cluster/
# The same, in the Enterprise build, for full credential sync and
# credential.changed: the control plane's SyncCredentials handler is
# Enterprise, so the Community run skips these, and the two-replica
# full-sync test runs on Postgres only. Token revocation, owner disable and
# token auto-provisioning (TAS-51) run their Postgres variants (revocation
# and owner disable with a change through the other replica) only with
# DATABASE_URL set; so do the issuer-disable and two-edge provisioning
# timings.
ent-mgw-cluster|microgateway|enterprise|TestE2E_CredentialSync_|TestE2E_CredentialChanged_|TestE2E_TokenRevocation|TestE2E_OwnerDisableRevokesTheAppKey|TestE2E_TokenAutoProvisioning|TestE2E_TokenIssuerDisable|TestE2E_TokenProvisioningTwoEdges||./tests/cluster/
# FIPS 140-3 cross-build migration (std -> FIPS -> std, on SQLite and
# Postgres, with fips140=on and fips140=only): each test builds its package
# as a standard and a GOFIPS140=v1.0.0 test binary and runs them in turn on
# one database (a schema per case). -short skips them in the unit jobs.
fips-migration|.||TestCrossBuildMigration||./tests/fipsmigration/
fips-migration-mgw|microgateway||TestCrossBuildMigration|MGW_TEST_POSTGRES_DSN|./internal/fipsmigration/
# The failover rig's own tests: a primary and a hot standby in two
# containers of their own (not the job's database), failed over and back
# through the vendored gorm driver (pkg/testinfra/containers, PostgresPair).
pgpair|.||TestPostgresPair||./pkg/testinfra/containers/
# Studio across a database failover, on pairs of its own: the pool on a
# multi-host DSN follows a promoted standby and leaves a demoted primary,
# and the LISTEN connection and cluster events move with it.
failover|.||TestFailover_||./pkg/studio/
# The push failover tests again, in the Enterprise build: a push there also
# reads the namespace licensing tables (entitlements), which the Community
# build does not.
ent-failover|.|enterprise|TestFailover_PushInFlight||./pkg/studio/
# A refused license leaves the database untouched, in the Enterprise build
# (the license is validated before the first write; its enterprise test is
# linked into pkg/studio). The unit job runs it on SQLite only.
ent-license-before-write|.|enterprise|TestRefusedLicenseLeavesTheDatabaseUntouched_Postgres||./pkg/studio/
# The rate limiter's counters on a real Redis (a container of its own, not
# the job's database): Lua scripts, corrupt counters, shared counter groups.
ratelimit|.||||./pkg/ratelimit/
# Built-in rate limiting end to end (TAS-50): assembled edges, two of them
# on one Redis (a container of its own, started with the docker CLI), an
# edge connected to Studio on this database, and the upgrade from the Rate
# Limiter plugin 1.2.2, which the tests build from the community submodule
# (not checked out on forks: the suite is skipped there).
ratelimit-e2e|microgateway||||./tests/ratelimite2e/
# Agent Call Tracing: the store and capture staging in core, and the
# enterprise assembler, correlation goldens, JSON v1 and content API
# (purge). Their gates read DATABASE_URL or AGENT_TRACE_TEST_POSTGRES_DSN,
# so both are set. A Postgres-only bug (jyx.126) must not pass by skipping.
agenttrace|.||AgentTrace|Capture|AGENT_TRACE_TEST_POSTGRES_DSN|./models/ ./analytics/
ent-agenttrace|enterprise|enterprise||AGENT_TRACE_TEST_POSTGRES_DSN|./features/agenttracing/...
ent-audit|enterprise|enterprise|||./features/audit/...
ent-webhooks|enterprise|enterprise|_Postgres||./features/webhooks/
# Spend anomaly detection (TAS-64): the traffic generator's database and
# edge paths, and the roll-up, evaluation and lifecycle on Postgres.
spend-anomalies|.||_Postgres||./services/spendanomaly/...
# LLM performance analytics (TAS-135): the hourly performance rollups.
performance|.||_Postgres||./services/performance/
# The context ledger's settings, partitions and retention (TAS-103).
ledger|.||_Postgres||./services/ledger/
# Retention of chat records, proxy logs and compliance events (TAS-108).
retention|.||_Postgres||./services/retention/
# Tool rules of coding agents: decisions, their partitions and retention (TAS-109).
toolrules|.||_Postgres||./services/toolrules/
# The import of vendor usage, also by several replicas at once (TAS-112).
vendorusage|.||_Postgres||./services/vendorusage/
# The gateway benchmark's sampler of Studio's database.
benchmark-hubdb|.||_Postgres||./benchmarks/gateway/internal/hubdb/
# The pricing regression suite's budget side (spend read through the budget
# service after price and period edge cases), and the budget alerts.
ent-budget|enterprise|enterprise|TestPricingRegression|_Postgres||./features/budget/
# Team budgets: allocations and alerts.
ent-team-budget|enterprise|enterprise|_Postgres||./features/team_budget/
# The Compliance overview's counts and budget alerts: their tests run a
# Postgres half (each in a schema of its own) when
# COMPLIANCE_TEST_POSTGRES_DSN is set, and a SQLite half always.
ent-compliance|enterprise|enterprise||COMPLIANCE_TEST_POSTGRES_DSN|./features/compliance/
EOF
)

# The -run regexps contain |, so a suite line is split on the fields that
# cannot: label, dir and tags first, packages and variables last.
parse() {
	local line=$1
	S_LABEL=${line%%|*}; line=${line#*|}
	S_DIR=${line%%|*}; line=${line#*|}
	S_TAGS=${line%%|*}; line=${line#*|}
	S_PKGS=${line##*|}; line=${line%|*}
	S_VARS=${line##*|}; line=${line%|*}
	S_RUN=$line
}

psql_admin() { psql "$BASE/postgres" -v ON_ERROR_STOP=1 -qAt -c "$1"; }

# ent_suite: the suite is an enterprise one (its own module, or the enterprise
# tag). root_ent: an enterprise-tagged suite of the root module, which needs
# the workspace and the linked files. The microgateway module finds the
# enterprise module through its own replace and is not in the workspace.
has_ent_tag() {
	case ",$1," in
	*,enterprise,*) return 0 ;;
	*) return 1 ;;
	esac
}
ent_suite() { [ "$1" = enterprise ] || has_ent_tag "$2"; }
root_ent() { [ "$1" = . ] && has_ent_tag "$2"; }
ROOT_GOWORK=$ROOT/enterprise.work

# Left out of every suite. The full sync of 50,000 credentials is a
# measurement: it takes minutes with -race, and asserts response times.
SKIP='^TestCredentialSync_FullSyncOf50000WhileValidating$'

# For one package; go test's own limit is 10 minutes. The job ends after 60,
# and the last packages start after about 40, so a longer limit for all of them
# would let the job end first and lose the output of a test that hangs.
# ./models/ takes about 20 minutes with four packages sharing the server. It
# starts first (SLOW), so it can have more.
TIMEOUT=20m
MODELS_TIMEOUT=30m

# --- Expand the suites into one run per package. ---------------------------
linked=false
labels=() dirs=() tags=() runs=() vars=() pkgs=()
while IFS= read -r line; do
	case $line in "" | "#"*) continue ;; esac
	parse "$line"
	if ent_suite "$S_DIR" "$S_TAGS" && [ "${FORK_PR:-false}" = true ]; then
		echo "Skipping $S_LABEL: fork pull request (enterprise stub)."
		continue
	fi
	if [ "$S_LABEL" = ratelimit-e2e ] && [ "${FORK_PR:-false}" = true ]; then
		echo "Skipping $S_LABEL: fork pull request (no community submodule)."
		continue
	fi
	tagflag=() work=()
	[ -z "$S_TAGS" ] || tagflag=(-tags "$S_TAGS")
	if root_ent "$S_DIR" "$S_TAGS"; then
		if [ "$linked" != true ]; then
			scripts/enterprise-link-tests.sh || { echo "::error::linking the enterprise files failed"; exit 1; }
			linked=true
		fi
		work=(GOWORK="$ROOT_GOWORK")
	fi
	# shellcheck disable=SC2086 # S_PKGS is a list of patterns
	list=$(cd "$S_DIR" && env "${work[@]}" go list "${tagflag[@]}" -f '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' $S_PKGS) || {
		echo "::error::go list failed for suite $S_LABEL"
		exit 1
	}
	for p in $list; do
		labels+=("$S_LABEL ${p##*/}") dirs+=("$S_DIR") tags+=("$S_TAGS") runs+=("$S_RUN") vars+=("$S_VARS") pkgs+=("$p")
	done
done <<<"$SUITES"
n=${#pkgs[@]}
echo "$n test runs, $JOBS at a time"

# --- One database (or two) per run. ----------------------------------------
db_url() { echo "$BASE/$1?sslmode=disable"; }
for ((i = 0; i < n; i++)); do
	psql_admin "DROP DATABASE IF EXISTS pg_t$i" && psql_admin "CREATE DATABASE pg_t$i" || exit 1
	if [[ " ${vars[i]} " == *"=own "* ]]; then
		psql_admin "DROP DATABASE IF EXISTS pg_t${i}_own" && psql_admin "CREATE DATABASE pg_t${i}_own" || exit 1
	fi
done

# --- Run them. ----------------------------------------------------------------
run_one() {
	local i=$1 env=(DATABASE_URL="$(db_url "pg_t$i")") v tagflag=() runflag=() timeout=$TIMEOUT
	[[ ${pkgs[i]} != */midsommar/v2/models ]] || timeout=$MODELS_TIMEOUT
	for v in ${vars[i]}; do
		case $v in
		*=own) env+=("${v%=own}=$(db_url "pg_t${i}_own")") ;;
		*) env+=("$v=$(db_url "pg_t$i")") ;;
		esac
	done
	[ -z "${tags[i]}" ] || tagflag=(-tags "${tags[i]}")
	[ -z "${runs[i]}" ] || runflag=(-run "${runs[i]}")
	! root_ent "${dirs[i]}" "${tags[i]}" || env+=(GOWORK="$ROOT_GOWORK")
	cd "${dirs[i]}" &&
		env "${env[@]}" go test "${tagflag[@]}" -json -v -race -count=1 -timeout "$timeout" -skip "$SKIP" "${runflag[@]}" "${pkgs[i]}" 2>&1 |
		"$TEE" tee "$OUT/run$i.json" >"$OUT/run$i.log"
}

# The enterprise packages are not in the CE build cache this job restores:
# compile and link them once (-exec true runs nothing) before their tests.
ent_pkgs=()
for ((i = 0; i < n; i++)); do
	[ "${dirs[i]}" = enterprise ] && ent_pkgs+=("${pkgs[i]}")
done
build_pid=
if [ ${#ent_pkgs[@]} -gt 0 ]; then
	(cd enterprise && go test -tags enterprise -race -count=1 -exec /bin/true "${ent_pkgs[@]}" >"$OUT/ent-build.log" 2>&1) &
	build_pid=$!
fi
ent_ready=$([ -z "$build_pid" ] && echo true || echo false)

# The slowest packages start first, so the job does not end on one of them
# running alone (CI timings, longest first).
SLOW=(
	midsommar/v2/models
	microgateway/internal/services
	midsommar/v2/services/spendanomaly
	midsommar/v2/services/ledger
	midsommar/v2/pkg/studio
	midsommar/v2/services
	microgateway/tests/cluster
	midsommar/v2/grpc
	ai-studio-enterprise/v2/features/agenttracing/assembler
	ai-studio-enterprise/v2/features/agenttracing
	ai-studio-enterprise/v2/features/agenttracing/correlate
	midsommar/v2/pkg/cluster
)
declare -A running=() started=() queued=()
failed=() queue=()
for s in "${SLOW[@]}"; do
	for ((i = 0; i < n; i++)); do
		if [[ ${pkgs[i]} == *"$s" ]] && [ -z "${queued[$i]+x}" ]; then
			queue+=("$i") queued[$i]=1
		fi
	done
done
for ((i = 0; i < n; i++)); do
	[ -n "${queued[$i]+x}" ] || queue+=("$i")
done

start_next() {
	local k i
	for k in "${!queue[@]}"; do
		i=${queue[k]}
		if [ "${dirs[i]}" = enterprise ] && [ "$ent_ready" != true ]; then
			continue
		fi
		unset 'queue[k]'
		run_one "$i" &
		running[$!]=$i
		started[$i]=$SECONDS
		return 0
	done
	return 1
}

finish() {
	local i=$1 status=$2 secs=$((SECONDS - started[$1]))
	local title="${labels[i]} (${pkgs[i]}, ${secs}s)"
	if [ "$status" -eq 0 ]; then
		echo "::group::ok   $title"
		cat "$OUT/run$i.log"
		echo "::endgroup::"
	else
		failed+=("$i")
		echo "::error::FAIL $title"
		cat "$OUT/run$i.log"
	fi
}

while :; do
	while [ ${#running[@]} -lt "$JOBS" ] && start_next; do :; done
	if [ ${#running[@]} -eq 0 ] && [ -z "$build_pid" ]; then
		break
	fi
	pid=
	wait -n -p pid
	status=$?
	if [ -n "$build_pid" ] && [ "$pid" = "$build_pid" ]; then
		echo "::group::Enterprise test build (exit $status)"
		cat "$OUT/ent-build.log"
		echo "::endgroup::"
		build_pid= ent_ready=true
		continue
	fi
	[ -n "$pid" ] && [ -n "${running[$pid]+x}" ] || continue
	i=${running[$pid]}
	unset "running[$pid]"
	finish "$i" "$status"
done

if [ ${#failed[@]} -gt 0 ]; then
	echo
	echo "Failed:"
	for i in "${failed[@]}"; do echo "  ${labels[i]} (${pkgs[i]})"; done
	exit 1
fi
echo "All $n Postgres test runs passed."
