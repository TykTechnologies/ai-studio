#!/bin/bash
# Runs the cases of one client in the container: box.sh <claude|codex|grok> [case regex]
# $OUT is the folder of the recording proxy, with proxy.sock and token (see ../README.md). Results go to $OUT/out.
# The container has no network: it reaches the proxy's socket and nothing else, neither this machine nor the internet.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd) extra=()
PROBE_TOKEN=$(<"${OUT:?}/token"); export PROBE_TOKEN
[ -z "${PROBE_EXTRA:-}" ] || extra=(-v "$(realpath "$PROBE_EXTRA"):/extra-cases.mjs:ro" -e PROBE_EXTRA=/extra-cases.mjs)
mkdir -p "$OUT/out"
exec docker run --rm --network none --hostname host -v "$here:/capture:ro" -v "$OUT/out:/out" -v "$OUT/proxy.sock:/run/proxy.sock" \
  -e PROBE_DISPOSABLE=1 -e PROBE_OUT=/out -e PROBE_UID=1000 -e PROBE_TOKEN -e PROBE_BASE=http://127.0.0.1:47921/L/hooks "${extra[@]}" agent-hooks \
  sh -c 'socat TCP-LISTEN:47921,bind=127.0.0.1,fork,reuseaddr UNIX-CONNECT:/run/proxy.sock & sleep 1; exec node /capture/run.mjs "$@"' sh "$@"
