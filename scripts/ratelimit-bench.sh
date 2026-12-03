#!/usr/bin/env bash
# Measures the latency the rate limiter adds on the Microgateway (TAS-50
# criterion 9): the Rate Limiter plugin against the built-in limiter, each
# counting in memory and in Redis, against a baseline without a limiter, at
# a constant 1,000 req/s. See microgateway/tests/ratelimitbench/bench_test.go
# for the method and features/RateLimiting.md for recorded results.
#
#   scripts/ratelimit-bench.sh                 # every configuration, 3 runs
#   RLBENCH_RUNS=1 RLBENCH_DURATION=20s scripts/ratelimit-bench.sh   # quick look
#
# Needs Go, Docker (for Redis, unless RLBENCH_REDIS_URL names one) and the
# community submodule (the plugin's source; or RLBENCH_PLUGIN_DIR).
#
# Settings (environment):
#   RLBENCH_RATE            requests per second, open loop (default 1000)
#   RLBENCH_WARMUP          warm-up per run, not measured (default 20s)
#   RLBENCH_DURATION        measured period per run (default 60s)
#   RLBENCH_RUNS            runs of every configuration, interleaved; the
#                           table shows the median of the runs (default 3)
#   RLBENCH_UPSTREAM_DELAY  mock upstream's answer time (default 20ms)
#   RLBENCH_CONFIGS         comma list of baseline, plugin-kv, plugin-redis,
#                           builtin-memory, builtin-redis (default all)
#   RLBENCH_REDIS_URL       a Redis to use instead of starting one
#   RLBENCH_PLUGIN_DIR      the plugin's source (default community/plugins/rate-limiter)
#   RLBENCH_OUT             file for the result table (default
#                           ratelimit-bench-<time>.txt in the current directory)
#
# Run it on an otherwise idle machine: the load generator, the gateway, the
# plugin, Redis and the mock upstream share it.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
export RLBENCH_OUT=${RLBENCH_OUT:-$PWD/ratelimit-bench-$(date +%Y%m%dT%H%M%S).txt}

container=""
cleanup() { [ -z "$container" ] || docker rm -f "$container" >/dev/null 2>&1 || true; }
trap cleanup EXIT

configs=${RLBENCH_CONFIGS:-baseline,plugin-kv,plugin-redis,builtin-memory,builtin-redis}
if [ -z "${RLBENCH_REDIS_URL:-}" ] && [[ ",$configs," == *-redis,* ]]; then
	container=$(docker run -d --rm -p 127.0.0.1::6379 redis:7.2-alpine)
	port=$(docker port "$container" 6379/tcp | head -1 | sed 's/.*://')
	tries=0
	until docker exec "$container" redis-cli ping >/dev/null 2>&1; do
		tries=$((tries + 1))
		if [ "$tries" -ge 300 ]; then
			echo "Redis did not answer within 60s" >&2
			exit 1
		fi
		sleep 0.2
	done
	export RLBENCH_REDIS_URL="redis://127.0.0.1:$port/0"
fi

runs=${RLBENCH_RUNS:-3}
cd "$ROOT/microgateway"
go test -tags ratelimitbench -count=1 -v -timeout "$((runs * 30 + 15))m" \
	-run TestRateLimiterLatency ./tests/ratelimitbench/
echo "Results: $RLBENCH_OUT"
