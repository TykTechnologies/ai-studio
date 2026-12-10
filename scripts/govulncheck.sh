#!/usr/bin/env bash
# govulncheck for every shipped build: the root module (CE, and EE through
# enterprise.work), the enterprise module and the Microgateway (CE and EE).
#
# A vulnerability counts when govulncheck finds a call path to it. Each one
# must be fixed or listed with "govulncheck" in its scanners in
# security/accepted-risks.json; anything else fails the run. Register
# entries that no build reports any more are listed so they can be removed.
#
# Usage: scripts/govulncheck.sh [--report-only]
#   --report-only  print the findings but exit 0 (non-blocking CI)
# Env:
#   CE_ONLY=1      skip the enterprise builds (fork pull requests)
#   GOVULNCHECK    command to run (default: a pinned go run)
set -euo pipefail

cd "$(dirname "$0")/.."
root=$PWD
register=security/accepted-risks.json
report_only=false
[ "${1:-}" = --report-only ] && report_only=true

govulncheck=${GOVULNCHECK:-go run golang.org/x/vuln/cmd/govulncheck@v1.10.0}

# name|directory|GOWORK|build tags
targets=("Studio CE|.|off|" "Microgateway CE|microgateway|off|")
if [ -z "${CE_ONLY:-}" ]; then
	targets+=(
		"Studio EE|.|$root/enterprise.work|enterprise"
		"Enterprise module|enterprise|off|enterprise"
		"Microgateway EE|microgateway|off|enterprise"
	)
fi

accepted=$(jq -r '.advisories[] | select(.scanners | index("govulncheck")) | .id' "$register" | sort -u)
reason() { jq -r --arg id "$1" '.advisories[] | select(.id == $id) | .reason' "$register"; }

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
: >"$tmp/all"
failed=false

for t in "${targets[@]}"; do
	IFS='|' read -r name dir gowork tags <<<"$t"
	echo "== $name"
	args=(-format json)
	[ -n "$tags" ] && args+=(-tags "$tags")
	if ! (cd "$dir" && GOWORK=$gowork $govulncheck "${args[@]}" ./...) >"$tmp/out.json"; then
		echo "::error::govulncheck failed for $name"
		failed=true
		continue
	fi
	# Only findings with a call path into the vulnerable function.
	jq -r 'select(.finding != null and .finding.trace[0].function != null) | .finding.osv' "$tmp/out.json" |
		sort -u >"$tmp/found"
	cat "$tmp/found" >>"$tmp/all"
	while read -r id; do
		[ -n "$id" ] || continue
		if grep -qxF "$id" <<<"$accepted"; then
			echo "accepted: $id ($(reason "$id"))"
		else
			summary=$(jq -r --arg id "$id" 'select(.osv != null and .osv.id == $id) | .osv.summary' "$tmp/out.json" | head -1)
			echo "::error title=govulncheck ($name)::$id: $summary"
			failed=true
		fi
	done <"$tmp/found"
done

# Only meaningful when every build was checked.
if [ -z "${CE_ONLY:-}" ]; then
	while read -r id; do
		[ -n "$id" ] || continue
		grep -qxF "$id" "$tmp/all" ||
			echo "::notice::$id is in $register but no build reports it any more; remove it from the register"
	done <<<"$accepted"
fi

if [ "$failed" = true ]; then
	echo "govulncheck: unaccepted vulnerabilities (or a failed run) above. Fix them or add them to $register with a reason."
	[ "$report_only" = true ] && exit 0
	exit 1
fi
echo "govulncheck: no unaccepted vulnerabilities"
