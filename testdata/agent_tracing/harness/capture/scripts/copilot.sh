#!/bin/bash
# GitHub Copilot CLI, BYOK, no GitHub sign-in. $1 = tag, $2 = provider type,
# $3 = base path, $4 = model, $5 = wire api.
set -uo pipefail
TAG=$1 TYPE=$2 BASE=$3 MODEL=$4 WIRE=${5:-completions}
D=/box/work/cp-$TAG; mkdir -p $D; cd $D
printf 'secret word: marmalade\nsecond line: tangerine\n' > notes.txt
export COPILOT_HOME=/box/home/copilot-$TAG COPILOT_OFFLINE=true COPILOT_AUTO_UPDATE=false TERM=dumb
export COPILOT_PROVIDER_TYPE=$TYPE COPILOT_PROVIDER_API_KEY=capture-dummy-key COPILOT_PROVIDER_WIRE_API=$WIRE COPILOT_MODEL=$MODEL
cp() { local l=$1; shift; COPILOT_PROVIDER_BASE_URL="$P/L/$l/$BASE" timeout 150 copilot --allow-all-tools --output-format json "$@" </dev/null; }
S=$(cat /proc/sys/kernel/random/uuid)
cp cp-$TAG-A1-fresh --session-id "$S" -p "Read notes.txt and tell me the secret word. One short sentence." | tail -c 500; echo
cp cp-$TAG-A2-resume --resume="$S" -p "Now what is on the second line? One short sentence." | tail -c 300; echo
[ "$TAG" = ant ] && cp cp-$TAG-D1-subagent -p "Use the task tool to start exactly one sub-agent that reads notes.txt and reports the secret word; wait for it. Then tell me the word." | tail -c 300
true
