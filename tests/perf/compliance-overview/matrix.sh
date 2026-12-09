#!/usr/bin/env bash
# Run bench.sh for one build: ./matrix.sh <tag> <binary> <db> <outroot> <runs> [7|30|both]
# Starts Studio on the db, benches the 7- and 30-day windows ending the day
# before ANCHOR (the generator's -v anchor; default tomorrow UTC, as there),
# stops Studio. START7/START30/END override the dates; STUDIO_PORT and
# PAGE_EPS pass through.
set -euo pipefail
TAG=$1 BIN=$2 DB=$3 OUT=$4 RUNS=$5 WIN=${6:-both}
KIT=$(cd "$(dirname "$0")" && pwd)
ANCHOR=${ANCHOR:-$(date -u -d tomorrow +%F)}
END=${END:-$(date -u -d "$ANCHOR -1 day" +%F)}
START7=${START7:-$(date -u -d "$END -7 days" +%F)}
START30=${START30:-$(date -u -d "$END -30 days" +%F)}
export STUDIO_URL=${STUDIO_URL:-http://127.0.0.1:${STUDIO_PORT:-18600}}
pkill -x "$(basename "$BIN")" 2>/dev/null || true; sleep 1
PERF_DB=$DB nohup "$KIT/run-studio.sh" "$BIN" "$OUT/studio-$TAG.log" >/dev/null 2>&1 &
for i in $(seq 1 60); do curl -s -o /dev/null -w '%{http_code}' "$STUDIO_URL/auth/config" 2>/dev/null | grep -q 200 && break; sleep 3; done
if [ "$WIN" != 30 ]; then echo "== $TAG 7d"; "$KIT/bench.sh" "$OUT/$TAG-7d" "$START7" "$END" "$RUNS"; fi
if [ "$WIN" != 7 ]; then echo "== $TAG 30d"; "$KIT/bench.sh" "$OUT/$TAG-30d" "$START30" "$END" "$RUNS"; fi
pkill -x "$(basename "$BIN")" || true; sleep 2
