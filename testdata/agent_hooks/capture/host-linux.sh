#!/bin/bash
# Runs the Codex cases on a rented Linux host as an unprivileged user (no sudo). host-linux.sh <proxy base URL> <proxy token> [case regex]
# Node and the CLIs install into $HOME. A work root under $HOME is used (PROBE_ROOT) so nothing needs /srv.
# If extra-cases.mjs sits beside this script it is loaded via PROBE_EXTRA. The host must have bwrap/git/curl/xz and a
# writable /etc/codex (Codex reads its managed file only from there) and /opt/tyk-probe (the probe and the marker that
# run.mjs needs); the host's setup may still be finishing, so wait.
set -euo pipefail
base=$1 token=$2 filter=${3:-.} here=$(cd "$(dirname "$0")" && pwd)
. "$here/versions.env"
for i in $(seq 1 60); do
  if command -v bwrap >/dev/null && command -v git >/dev/null && command -v curl >/dev/null && command -v xz >/dev/null && [ -w /etc/codex ] && [ -w /opt/tyk-probe ]; then break; fi
  sleep 5
done
command -v bwrap >/dev/null && [ -w /etc/codex ] && [ -w /opt/tyk-probe ] || { echo "host setup incomplete (need bwrap/git/curl/xz and a writable /etc/codex and /opt/tyk-probe)"; exit 2; }
# Codex's sandbox needs unprivileged user namespaces.
unshare -Ur true 2>/dev/null || { echo "unprivileged user namespaces unavailable; cannot run the sandbox check"; exit 3; }
if [ ! -x "$HOME/node/bin/node" ]; then
  curl -fsSL "https://nodejs.org/dist/$NODE/node-$NODE-linux-x64.tar.xz" -o /tmp/node.tar.xz
  echo "$NODE_LINUX_X64  /tmp/node.tar.xz" | sha256sum -c -
  mkdir -p "$HOME/node" && tar -xJf /tmp/node.tar.xz -C "$HOME/node" --strip-components 1
fi
export PATH="$HOME/node/bin:$PATH"
npm i -g "@openai/codex@$CODEX"
out=$here/out; mkdir -p "$out"
touch /opt/tyk-probe/disposable # says that this machine may be changed; run.mjs needs it
extra=""; [ -f "$here/extra-cases.mjs" ] && extra="$here/extra-cases.mjs"
env PROBE_DISPOSABLE=1 PROBE_OUT="$out" PROBE_BASE="$base" PROBE_TOKEN="$token" PROBE_ROOT="$HOME/tyk-hooks" ${extra:+PROBE_EXTRA="$extra"} \
  node "$here/run.mjs" codex "$filter" 2>&1 | tee "$here/run-codex.txt"
