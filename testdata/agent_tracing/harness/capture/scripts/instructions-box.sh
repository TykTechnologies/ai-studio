#!/bin/bash
# instructions-box.sh <cmd...>: like box.sh, with the synthetic checkout at
# /work and a managed CLAUDE.md in /etc/claude-code.
set -euo pipefail
mkdir -p "$OUT/box/home" "$OUT/box/work" "$OUT/box/managed"
printf 'MANAGED-FILE: keep answers short.\n' > "$OUT/box/managed/CLAUDE.md"
exec docker run --rm -i --network host --user "$(id -u):$(id -g)" \
  -v "$OUT/box/work:/work" -v "$OUT/box/home:/home/dev" -v "$OUT/box/managed:/etc/claude-code:ro" \
  -v "$OUT/scripts:/scripts:ro" -e HOME=/home/dev -w /work \
  -e P="http://127.0.0.1:${PORT:-47921}" "${IMAGE:-gov-tests-harness}" "$@"
