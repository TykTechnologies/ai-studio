#!/usr/bin/env bash
# Time the five requests the Compliance overview makes on load and save
# their responses (for comparing builds).
#   ./bench.sh <out-dir> <start YYYY-MM-DD> <end YYYY-MM-DD> [runs]
# Env: STUDIO_URL (http://127.0.0.1:18600), PERF_API_KEY (perf-admin-key).
# Writes <out-dir>/timings.tsv (mode, run, endpoint, seconds) and
# <out-dir>/<endpoint>.json (last isolated run's body, jq -S sorted).
#  isolated: each request alone, one after another (server time per request)
#  page:     the page's load requests at once (first and last to finish).
#            PAGE_EPS sets them: default all five (the pre-.4 UI); the .4 UI
#            loads "summary high-risk-apps policy-violations" (others on tab open)
#  FLUSH=1:  before every isolated request and every page load, start Postgres
#            cold: churn shared_buffers (an index scan of ~200 MB of table f in
#            db perf_flush) and drop the OS page cache of every file under
#            base/ (dd iflag=nocache, i.e. posix_fadvise DONTNEED), in
#            container $PG_CONTAINER (perf-pg). Reference for a large
#            customer install whose window is not in memory.
set -euo pipefail
flush() { [ "${FLUSH:-0}" = 1 ] || return 0
  docker exec "${PG_CONTAINER:-perf-pg}" sh -c 'psql -U postgres -d perf_flush -qAtc "set enable_seqscan=off; set enable_bitmapscan=off; select sum(length(pad)) from f where id < 220000" >/dev/null && find /var/lib/postgresql/data/base -type f -exec dd if={} iflag=nocache count=0 status=none \;'; }
OUT=${1:?out dir}; START=${2:?start}; END=${3:?end}; RUNS=${4:-3}
URL=${STUDIO_URL:-http://127.0.0.1:18600}
KEY=${PERF_API_KEY:-perf-admin-key}
mkdir -p "$OUT"
EPS=(summary high-risk-apps policy-violations budget-alerts errors)
q() { local ep=$1; local extra=""; [ "$ep" = high-risk-apps ] && extra="&limit=10"
      echo "$URL/api/v1/compliance/$ep?start_date=$START&end_date=$END$extra"; }
call() { curl -sS -o "$2" -w '%{http_code} %{time_total}\n' -H "Authorization: Bearer $KEY" "$(q "$1")"; }
printf 'mode\trun\tendpoint\tseconds\n' > "$OUT/timings.tsv"
for run in $(seq 1 "$RUNS"); do
  for ep in "${EPS[@]}"; do
    flush
    read -r code secs < <(call "$ep" "$OUT/$ep.raw")
    [ "$code" = 200 ] || { echo "$ep -> HTTP $code: $(head -c 300 "$OUT/$ep.raw")" >&2; exit 1; }
    printf 'isolated\t%s\t%s\t%s\n' "$run" "$ep" "$secs" >> "$OUT/timings.tsv"
  done
done
for ep in "${EPS[@]}"; do jq -S . "$OUT/$ep.raw" > "$OUT/$ep.json" && rm "$OUT/$ep.raw"; done
for run in $(seq 1 "$RUNS"); do
  flush
  t0=$(date +%s.%N); pids=()
  for ep in ${PAGE_EPS:-${EPS[*]}}; do
    ( read -r code secs < <(call "$ep" /dev/null)
      [ "$code" = 200 ] || { echo "page $ep -> HTTP $code" >&2; exit 1; }
      printf 'page\t%s\t%s\t%s\n' "$run" "$ep" "$secs" >> "$OUT/timings.tsv" ) & pids+=($!)
  done
  failed=0; for p in "${pids[@]}"; do wait "$p" || failed=1; done
  [ "$failed" = 0 ] || exit 1
  printf 'page\t%s\tfirst\t%s\n' "$run" "$(awk -F'\t' -v r="$run" '$1=="page" && $2==r && $3!="all" && $3!="first" {print $4}' "$OUT/timings.tsv" | sort -n | head -1)" >> "$OUT/timings.tsv"
  printf 'page\t%s\tall\t%s\n' "$run" "$(echo "$(date +%s.%N) - $t0" | bc)" >> "$OUT/timings.tsv"
done
# Summary: median per mode and endpoint.
awk -F'\t' 'NR>1{k=$1"\t"$3; v[k]=v[k]" "$4} END{for(k in v){n=split(v[k],a," "); asort(a); printf "%s\tmedian %.3fs\tmin %.3fs\tmax %.3fs\n", k, a[int((n+1)/2)], a[1], a[n]}}' "$OUT/timings.tsv" | sort
