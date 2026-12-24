#!/usr/bin/env bash
# Compares the pinned vendor schemas of coding agents
# (pkg/agentpolicy/vendorschema) with what the vendors publish now. Key order
# and spacing do not count. Needs the network, so no test or build runs it.
#
#   scripts/agent-schemas-drift.sh            report only. Exits 1 if a copy
#                                             differs.
#   scripts/agent-schemas-drift.sh --update   also replace the copies that
#                                             differ, and their checksum and date
#                                             in sources.json. It checks neither
#                                             the new schema nor its license:
#                                             review both and run the tests of
#                                             pkg/agentpolicy.
#
# Both exit 2 if a schema could not be fetched; the others are still handled.
set -euo pipefail

cd "$(dirname "$0")/../pkg/agentpolicy/vendorschema"
update=${1:-}
case "$update" in "" | --update) ;; *) echo "usage: $0 [--update]" >&2; exit 2 ;; esac

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
drift=0
failed=0

jq -r '.[].id' sources.json >"$tmp/ids"
while IFS= read -r id; do
  if [[ ! $id =~ ^[a-z0-9-]+$ ]]; then echo "sources.json: bad id $id" >&2; exit 2; fi
  url=$(jq -r --arg id "$id" '.[] | select(.id == $id).url' sources.json)
  new="$tmp/$id.json"
  # An error page or a truncated file is not a schema.
  if ! curl -fsSL --proto '=https' --proto-redir '=https' --retry 2 --max-time 60 --max-filesize 10000000 -o "$new" --url "$url" ||
    ! jq -e '.properties | length > 0' "$new" >/dev/null 2>&1; then
    echo "$id: could not get a schema from $url"
    failed=1
    continue
  fi
  if diff <(jq -S . "$id/schema.json") <(jq -S . "$new") >"$tmp/diff"; then
    echo "$id: up to date"
    continue
  fi
  drift=1
  echo "$id: differs from $url ($(grep -c '^>' "$tmp/diff" || true) lines added, $(grep -c '^<' "$tmp/diff" || true) removed)"
  jq -rn --slurpfile old "$id/schema.json" --slurpfile new "$new" '
    ($old[0].properties | keys) as $o | ($new[0].properties | keys) as $n |
    (($n - $o)[] | "  new setting: \(.)"), (($o - $n)[] | "  removed setting: \(.)")'
  if [ "$update" = --update ]; then
    # Everything that can fail comes before the first write.
    if command -v sha256sum >/dev/null; then sum=$(sha256sum "$new"); else sum=$(shasum -a 256 "$new"); fi
    sum=${sum%% *}
    if [[ ! $sum =~ ^[0-9a-f]{64}$ ]]; then echo "$id: no checksum" >&2; exit 2; fi
    jq --arg id "$id" --arg sum "$sum" --arg day "$(date -u +%F)" \
      'map(if .id == $id then .sha256 = $sum | .retrieved = $day else . end)' sources.json >"$tmp/sources.json"
    cp "$new" "$id/schema.json"
    cp "$tmp/sources.json" sources.json
    echo "  updated"
  fi
done <"$tmp/ids"

if [ "$failed" = 1 ]; then exit 2; fi
if [ "$drift" = 1 ] && [ "$update" != --update ]; then exit 1; fi
