#!/usr/bin/env bash
# Compare the five responses of two bench.sh output dirs.
#   ./compare.sh <dirA> <dirB>
# Prints, per endpoint: IDENTICAL (byte-identical after jq -S), EQUAL-NORMALIZED
# (same after sorting every array and rounding numbers to 1e-6; only order of
# ties or float noise differs), MISSING (no response saved), or the normalized diff.
A=$1 B=$2; rc=0
norm='walk(if type=="number" then ((.*1000000|round)/1000000) elif type=="array" then sort_by(tostring) else . end)'
for ep in summary high-risk-apps policy-violations budget-alerts errors; do
  if [ ! -s "$A/$ep.json" ] || [ ! -s "$B/$ep.json" ]; then echo "$ep: MISSING"; rc=1; continue; fi
  if cmp -s "$A/$ep.json" "$B/$ep.json"; then echo "$ep: IDENTICAL"; continue; fi
  if diff <(jq -S "$norm" "$A/$ep.json") <(jq -S "$norm" "$B/$ep.json") >/dev/null; then echo "$ep: EQUAL-NORMALIZED"; continue; fi
  echo "$ep: DIFFERENT"; rc=1
  diff <(jq -S "$norm" "$A/$ep.json") <(jq -S "$norm" "$B/$ep.json") | head -40
done
exit $rc
