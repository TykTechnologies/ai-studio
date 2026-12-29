#!/bin/bash
# Installs the clients on a rented Mac and runs every case. Run as a sudoer: host-mac.sh <proxy base URL> <proxy token> [case regex]
# The clients run as a user of their own without administrator rights.
set -euo pipefail
base=$1 token=$2 here=$(cd "$(dirname "$0")" && pwd)
. "$here/versions.env"
if [ ! -x /opt/node/bin/node ]; then
  arch=x64 sum=$NODE_DARWIN_X64; [ "$(uname -m)" != arm64 ] || arch=arm64 sum=$NODE_DARWIN_ARM64
  curl -fsSL "https://nodejs.org/dist/$NODE/node-$NODE-darwin-$arch.tar.gz" -o /tmp/node.tgz
  echo "$sum  /tmp/node.tgz" | shasum -a 256 -c -
  sudo mkdir -p /opt/node && sudo tar -xzf /tmp/node.tgz -C /opt/node --strip-components 1
fi
export PATH=/opt/node/bin:/usr/bin:/bin:/usr/sbin:/sbin
sudo env PATH="$PATH" npm i -g "@anthropic-ai/claude-code@$CLAUDE" "@openai/codex@$CODEX" "@xai-official/grok@$GROK"
id tykprobe >/dev/null 2>&1 || sudo sysadminctl -addUser tykprobe -password "$(openssl rand -hex 16)" -home /Users/tykprobe
uid=$(id -u tykprobe) out=$here/out
sudo mkdir -p /opt/tyk-probe && sudo touch /opt/tyk-probe/disposable # run.mjs refuses to run without it
# PROBE_EXTRA (optional) points run.mjs at an extra cases file kept outside this repo; passed through if set.
for c in claude codex grok; do
  sudo env PATH="$PATH" PROBE_DISPOSABLE=1 PROBE_OUT="$out" PROBE_UID="$uid" PROBE_BASE="$base" PROBE_TOKEN="$token" ${PROBE_EXTRA:+PROBE_EXTRA="$PROBE_EXTRA"} node "$here/run.mjs" "$c" "${3:-.}" 2>&1 | tee -a "$here/run-$c.txt"
done
# Can a user without administrator rights create or change the machine-wide files?
for d in "/Library/Application Support/ClaudeCode" /etc/codex /etc/grok "/Library/Application Support/Cursor"; do
  sudo -u tykprobe sh -c 'mkdir -p "$1" 2>/dev/null && touch "$1/x" 2>/dev/null && echo "WRITABLE by a user: $1" || echo "not writable: $1"' - "$d"
done | tee "$here/writable.txt"
sudo chown -R "$(id -un)" "$out"
