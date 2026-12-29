#!/bin/bash
# Runs the cases on a rented machine from here: remote.sh <mac|windows|linux> <ssh key> <user@address> <result folder> [case regex, not for windows]
# The recording proxy (../../agent_tracing/harness/capture/proxy.go.txt) runs on this machine and holds the vendor keys.
# $OUT is its folder, with proxy.sock and token (see ../README.md). The rented machine reaches the proxy through the ssh
# connection on port 47921 and gets the token, no vendor key.
# PROBE_EXTRA (optional, linux only) is a local extra-cases file, copied to the machine as extra-cases.mjs and removed after the run.
set -euo pipefail
case ${1:-} in mac | windows | linux) ;; *) echo "unknown machine type: ${1:-}" >&2; exit 1 ;; esac
os=$1 key=$2 to=$3 out=$4 filter=${5:-.} here=$(cd "$(dirname "$0")" && pwd)
o=(-i "$key" -o StrictHostKeyChecking=accept-new -o ServerAliveInterval=30) tunnel=(-R "47921:${OUT:?}/proxy.sock")
base=http://127.0.0.1:47921/L/hooks token=$(<"$OUT/token")
mkdir -p "$out"
files=("$here"/{probe.mjs,run.mjs,versions.env}) dir=tyk-capture
[ "$os" = windows ] && dir=C:/tyk-capture
filter=$(printf %q "$filter")
if [ "$os" = windows ]; then
  ssh "${o[@]}" "$to" 'powershell -Command "New-Item -ItemType Directory -Force C:\tyk-capture | Out-Null"'
else
  ssh "${o[@]}" "$to" mkdir -p "$dir"
fi
# Also after a failed run: remove the extra cases, then copy back what there is.
finish() {
  [ "$os" != linux ] || ssh "${o[@]}" "$to" "rm -f $dir/extra-cases.mjs" ||
    echo "could not remove $dir/extra-cases.mjs from $to: it may still be there" >&2
  scp -r "${o[@]}" "$to:$dir" "$out/"
}
trap finish EXIT
case $os in
mac)
  scp "${o[@]}" "${files[@]}" "$here/host-mac.sh" "$to:$dir/"
  ssh "${o[@]}" "${tunnel[@]}" "$to" "bash $dir/host-mac.sh $base $token $filter" ;;
linux)
  scp "${o[@]}" "${files[@]}" "$here/host-linux.sh" "$to:$dir/"
  [ -z "${PROBE_EXTRA:-}" ] || scp "${o[@]}" "$PROBE_EXTRA" "$to:$dir/extra-cases.mjs"
  ssh "${o[@]}" "${tunnel[@]}" "$to" "bash $dir/host-linux.sh $base $token $filter" ;;
windows)
  scp "${o[@]}" "${files[@]}" "$here/host-windows.ps1" "$to:$dir/"
  for git in "" -Git; do
    ssh "${o[@]}" "${tunnel[@]}" "$to" "powershell -ExecutionPolicy Bypass -File C:\\tyk-capture\\host-windows.ps1 -Base $base -Token $token $git"
  done ;;
esac
