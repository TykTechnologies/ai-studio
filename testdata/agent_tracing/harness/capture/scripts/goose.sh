#!/bin/bash
# Goose. $1 = provider (anthropic|openai), $2 = tag, $3 = model.
set -uo pipefail
PROV=$1 TAG=$2 MODEL=$3
D=/box/work/gs-$TAG; mkdir -p $D; cd $D
printf 'secret word: marmalade\nsecond line: tangerine\n' > notes.txt
export HOME=/box/home/goose-$TAG; mkdir -p $HOME
export GOOSE_PROVIDER=$PROV GOOSE_MODEL=$MODEL GOOSE_DISABLE_KEYRING=1 GOOSE_MODE=auto GOOSE_TELEMETRY_ENABLED=false GOOSE_TELEMETRY_OFF=1 TERM=dumb
export ANTHROPIC_API_KEY=capture-dummy-key OPENAI_API_KEY=capture-dummy-key
gs() { local l=$1; shift; ANTHROPIC_HOST="$P/L/$l/anthropic/" OPENAI_HOST="$P/L/$l/openai/" timeout 150 goose run "$@" </dev/null 2>&1 | tail -15; }
gs gs-$TAG-A1-fresh -n cap1 --with-builtin developer -t "Run cat notes.txt with the shell tool and tell me the secret word. One short sentence."
gs gs-$TAG-A2-resume -n cap1 --resume --with-builtin developer -t "Now what is on the second line? One short sentence."
if [ $TAG = ant ]; then
  gs gs-$TAG-D1-subagent -n cap2 --with-builtin developer --with-builtin summon -t "Use the delegate tool to start exactly one sub-agent that runs cat notes.txt and reports the secret word. Then tell me the word."
  GOOSE_AUTO_COMPACT_THRESHOLD=0.001 gs gs-$TAG-C1-compact -n cap1 --resume --with-builtin developer -t "Repeat the secret word."
fi
