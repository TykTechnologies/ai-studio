#!/usr/bin/env bash
# Scans a local Docker image with the pinned Trivy before a release pushes it.
# Reports every HIGH and CRITICAL finding, then fails on a CRITICAL one that
# has a fix, unless security/accepted-risks.json lists its id (or an alias)
# with "trivy" in scanners.
#
# Usage: scripts/trivy-image-scan.sh <local image ref>
# The scanner gets only the saved image, not the Docker socket (the release
# job is logged in to Docker Hub), and is pinned by digest.
set -euo pipefail

image=${1:?usage: $0 <local image ref>}
cd "$(dirname "$0")/.."
trivy=aquasec/trivy:0.58.1@sha256:ab70a02200597efa04748f210f793936eb647cbcdb0ea69cc30b226d6f5a22c7

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/in" "$work/cache"
docker save "$image" -o "$work/in/image.tar"
jq -r '.advisories[] | select(.scanners | index("trivy")) | .id, .aliases[]' \
	security/accepted-risks.json >"$work/in/trivyignore"

run() {
	docker run --rm --user "$(id -u):$(id -g)" \
		-v "$work/in:/work:ro" -v "$work/cache:/cache" \
		"$trivy" image --cache-dir /cache --scanners vuln --no-progress \
		--input /work/image.tar "$@"
}

echo "== $image: HIGH and CRITICAL findings (report)"
run --severity HIGH,CRITICAL --exit-code 0
echo "== $image: fixable CRITICAL findings not in security/accepted-risks.json (gate)"
run --severity CRITICAL --ignore-unfixed --ignorefile /work/trivyignore --exit-code 1
