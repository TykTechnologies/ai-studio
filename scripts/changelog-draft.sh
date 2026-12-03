#!/usr/bin/env bash
# Combines the changelog fragments in changes/ into a release-notes draft on
# stdout, grouped by section and then by group. See changes/README.md.
#
#   scripts/changelog-draft.sh            # draft from changes/
#   scripts/changelog-draft.sh DIR        # draft from another directory
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
dir=${1:-$ROOT/changes}

sections=(new security fixes upgrade config known-issues)
declare -A titles=(
  [new]="What's new"
  [security]="Security"
  [fixes]="Fixes"
  [upgrade]="Upgrade notes"
  [config]="New configuration"
  [known-issues]="Known issues"
)

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

shopt -s nullglob
errors=0
for f in "$dir"/*.md; do
  [ "$(basename "$f")" = README.md ] && continue
  if [ "$(head -n1 "$f")" != "---" ]; then
    echo "changelog: $f: no front matter (must start with ---)" >&2
    errors=$((errors + 1)); continue
  fi
  # Front matter is the lines between the first two "---" lines.
  front=$(awk 'NR == 1 { next } /^---[[:space:]]*$/ { exit } { print }' "$f")
  section=$(printf '%s\n' "$front" | sed -n 's/^section:[[:space:]]*//p' | head -n1 | sed 's/[[:space:]]*$//')
  group=$(printf '%s\n' "$front" | sed -n 's/^group:[[:space:]]*//p' | head -n1 | sed 's/[[:space:]]*$//')
  if [ -z "$section" ] || [ -z "${titles[$section]+x}" ]; then
    echo "changelog: $f: section must be one of: ${sections[*]} (got '${section}')" >&2
    errors=$((errors + 1)); continue
  fi
  # Entries with no group sort first: their key is "0", the others "1<group>".
  key=0; [ -n "$group" ] && key="1$group"
  mkdir -p "$tmp/$section/$key"
  awk 'NR == 1 { next } !body && /^---[[:space:]]*$/ { body = 1; next } body { print }' "$f" \
    > "$tmp/$section/$key/$(basename "$f")"
done
[ "$errors" -eq 0 ] || exit 1

first=1
for section in "${sections[@]}"; do
  [ -d "$tmp/$section" ] || continue
  [ "$first" = 1 ] || echo
  first=0
  echo "## ${titles[$section]}"
  while IFS= read -r keydir; do
    key=$(basename "$keydir")
    if [ "$key" != 0 ]; then
      printf '\n### %s\n' "${key#1}"
    fi
    n=0
    for body in "$keydir"/*.md; do
      # Bullets of one group form one list; "new" entries are paragraphs.
      if [ "$n" = 0 ] || [ "$section" = new ]; then echo; fi
      n=$((n + 1))
      # Drop leading and trailing blank lines of each entry.
      sed -e :a -e '/^\n*$/{$d;N;ba' -e '}' "$body" | sed '/./,$!d'
    done
  done < <(find "$tmp/$section" -mindepth 1 -maxdepth 1 -type d | LC_ALL=C sort)
done
