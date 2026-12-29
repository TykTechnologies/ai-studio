#!/bin/bash
# Runs the cases on a rented machine from here: remote.sh <mac|windows|linux> <ssh key> <user@address> <result folder> [case regex]
# The recording proxy (../../agent_tracing/harness/capture/proxy.go.txt) runs on this machine on port 47921 and holds
# the vendor keys. The rented machine reaches it through the ssh connection, so no key is copied there.
# PROBE_EXTRA (optional) is a local extra-cases file, copied to the machine as extra-cases.mjs and removed after the run.
set -euo pipefail
os=$1 key=$2 to=$3 out=$4 filter=${5:-.} here=$(cd "$(dirname "$0")" && pwd)
o=(-i "$key" -o StrictHostKeyChecking=accept-new -o ServerAliveInterval=30) tunnel=(-R 47921:127.0.0.1:47921)
base=http://127.0.0.1:47921/L/hooks
mkdir -p "$out"
files=("$here"/{probe.mjs,run.mjs,versions.env})
if [ "$os" = mac ]; then
  ssh "${o[@]}" "$to" mkdir -p tyk-capture
  scp "${o[@]}" "${files[@]}" "$here/host-mac.sh" "$to:tyk-capture/"
  ssh "${o[@]}" "${tunnel[@]}" "$to" "bash tyk-capture/host-mac.sh $base"
elif [ "$os" = linux ]; then
  ssh "${o[@]}" "$to" mkdir -p tyk-capture
  scp "${o[@]}" "${files[@]}" "$here/host-linux.sh" "$to:tyk-capture/"
  # Also after a failed run: remove the extra cases, then copy back what there is.
  trap 'ssh "${o[@]}" "$to" "rm -f tyk-capture/extra-cases.mjs"; scp -r "${o[@]}" "$to:tyk-capture" "$out/"' EXIT
  [ -n "${PROBE_EXTRA:-}" ] && scp "${o[@]}" "$PROBE_EXTRA" "$to:tyk-capture/extra-cases.mjs"
  ssh "${o[@]}" "${tunnel[@]}" "$to" "bash tyk-capture/host-linux.sh $base '$filter'"
  exit
else
  ssh "${o[@]}" "$to" 'powershell -Command "New-Item -ItemType Directory -Force C:\tyk-capture | Out-Null"'
  scp "${o[@]}" "${files[@]}" "$here/host-windows.ps1" "$to:C:/tyk-capture/"
  for git in "" -Git; do
    ssh "${o[@]}" "${tunnel[@]}" "$to" "powershell -ExecutionPolicy Bypass -File C:\\tyk-capture\\host-windows.ps1 -Base $base $git"
  done
fi
scp -r "${o[@]}" "$to:$([ "$os" = mac ] && echo tyk-capture || echo C:/tyk-capture)" "$out/"
