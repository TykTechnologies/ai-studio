#!/bin/bash
# box.sh <cmd...>: runs one command in the throwaway harness container. HOME is
# a directory under $OUT; the container never sees a vendor key.
set -euo pipefail
CAPTURE_KEY=$(<"$OUT/token"); export CAPTURE_KEY # the token of the running proxy, sent as the API key
mkdir -p "$OUT/box/home" "$OUT/box/work"
exec docker run --rm -i --network host --user "$(id -u):$(id -g)" \
  -v "$OUT/box:/box" -v "$OUT/scripts:/scripts:ro" -e HOME=/box/home -w /box/work \
  -e CAPTURE_KEY -e P="http://127.0.0.1:${PORT:-47921}" "${IMAGE:-gov-tests-harness}" "$@"
