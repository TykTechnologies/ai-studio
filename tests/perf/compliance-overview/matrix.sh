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
if curl -s -o /dev/null "$STUDIO_URL/auth/config" 2>/dev/null; then echo "$STUDIO_URL is already in use; stop it or set STUDIO_PORT" >&2; exit 1; fi
mkdir -p "$OUT"
# run-studio.sh execs the binary, so $! is Studio itself; stop only that process.
PERF_DB=$DB nohup "$KIT/run-studio.sh" "$BIN" "$OUT/studio-$TAG.log" >/dev/null 2>&1 &
pid=$!
trap 'kill "$pid" 2>/dev/null || true' EXIT
ready=false
for i in $(seq 1 60); do
  if curl -s -o /dev/null -w '%{http_code}' "$STUDIO_URL/auth/config" 2>/dev/null | grep -q 200; then ready=true; break; fi
  kill -0 "$pid" 2>/dev/null || { echo "Studio exited; see $OUT/studio-$TAG.log" >&2; exit 1; }
  sleep 3
done
$ready || { echo "Studio not ready after 180 s; see $OUT/studio-$TAG.log" >&2; exit 1; }
if [ "$WIN" != 30 ]; then echo "== $TAG 7d"; "$KIT/bench.sh" "$OUT/$TAG-7d" "$START7" "$END" "$RUNS"; fi
if [ "$WIN" != 7 ]; then echo "== $TAG 30d"; "$KIT/bench.sh" "$OUT/$TAG-30d" "$START30" "$END" "$RUNS"; fi
kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true
