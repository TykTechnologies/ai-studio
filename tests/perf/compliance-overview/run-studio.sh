#!/usr/bin/env bash
# Run a Studio binary (enterprise build) against the perf database.
#   ./run-studio.sh <studio-binary> [log-file]
# Env: PERF_PG_PORT (55432), PERF_DB (perf), STUDIO_PORT (18600),
#      TYK_AI_LICENSE (used as is when set), else LICENSE_FILE (a gitignored
#      env file holding TYK_AI_LICENSE=..., default <repo>/dev/.env.secrets;
#      read, never printed),
#      TYK_AI_SECRET_KEY (a fixed local-only default; the data holds no secrets).
set -euo pipefail
BIN=${1:?studio binary}
LOG=${2:-/dev/stdout}
PG_PORT=${PERF_PG_PORT:-55432}
DB=${PERF_DB:-perf}
PORT=${STUDIO_PORT:-18600}
LICENSE_FILE=${LICENSE_FILE:-$(git -C "$(dirname "$0")" rev-parse --show-toplevel)/dev/.env.secrets}
if [ -z "${TYK_AI_LICENSE:-}" ]; then
  TYK_AI_LICENSE=$(grep -E '^TYK_AI_LICENSE=' "$LICENSE_FILE" 2>/dev/null | head -1 | cut -d= -f2-) || true
fi
[ -n "$TYK_AI_LICENSE" ] || { echo "no TYK_AI_LICENSE in the environment or $LICENSE_FILE (set LICENSE_FILE)" >&2; exit 1; }
export TYK_AI_LICENSE
export DATABASE_TYPE=postgres
export DATABASE_URL="postgres://postgres:pg@127.0.0.1:${PG_PORT}/${DB}?sslmode=disable"
export SERVER_PORT=$PORT
export PROXY_PORT=$((PORT + 1000))
export GRPC_PORT=$((PORT + 32000))
export GATEWAY_MODE=standalone
export DOCS_DISABLED=true
export TYK_AI_SECRET_KEY=${TYK_AI_SECRET_KEY:-perfkit-local-only-not-a-secret!}
export SITE_URL="http://127.0.0.1:${PORT}"
export ALLOW_REGISTRATIONS=false
export LOG_LEVEL=${LOG_LEVEL:-info}
exec "$BIN" >"$LOG" 2>&1
