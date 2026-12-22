#!/bin/bash
# Chat Completions and Gemini sessions. $1 = goose|opencode|opencode1 (v2 and v1),
# $2 = chat|gem, $3 = model.
set -uo pipefail
H=$1 F=$2 M=$3; case $H in goose) L=gs-$F;; opencode) L=oc-v2-$F OC="/opt/oc2/node_modules/.bin/opencode run --standalone --auto";; *) L=oc-v1-$F OC="opencode run";; esac
D=/box/work/$L; mkdir -p $D; cd $D
printf 'secret word: marmalade\nsecond line: tangerine\n' > notes.txt; printf 'colour: teal\n' > other.txt; printf 'number: 41\n' > third.txt
export HOME=/box/home/$L TERM=dumb OPENAI_API_KEY=capture-dummy-key GOOGLE_API_KEY=capture-dummy-key GOOGLE_GENERATIVE_AI_API_KEY=capture-dummy-key; mkdir -p $HOME
P1="Read notes.txt and other.txt with two tool calls in parallel, in one step. Then read third.txt in a separate step. Then give the secret word, the colour and the number in one sentence."
# Goose has no read tool and would read both files with one shell command.
[ $H = goose ] && P1="Make exactly two separate shell tool calls in parallel in one step: 'cat notes.txt' and 'cat other.txt'. Don't combine them. Then run 'cat third.txt' in a separate step. Then give the secret word, the colour and the number in one sentence."
P2="Read notes.txt again and tell me its second line."
P3="Repeat all four values, comma separated. Don't use tools."
if [ $H = goose ]; then
  export GOOSE_MODEL=$M GOOSE_DISABLE_KEYRING=1 GOOSE_MODE=auto GOOSE_TELEMETRY_OFF=1 GOOSE_TELEMETRY_ENABLED=false
  [ $F = chat ] && export GOOSE_PROVIDER=openai OPENAI_BASE_PATH=v1/chat/completions || export GOOSE_PROVIDER=google
  run() { l=$1; shift; OPENAI_HOST=$P/L/$l/openai/ GOOGLE_HOST=$P/L/$l/google/ timeout 120 goose run --with-builtin developer -n s1 "$@" </dev/null 2>&1 | tail -6; }
  run $L-A1-parallel -t "$P1"; run $L-A2-resume --resume -t "$P2"; run $L-A3-resume --resume -t "$P3"
else
  export OPENCODE_DISABLE_AUTOUPDATE=1
  run() { l=$1; shift
    cat > opencode.json <<EOF
{"autoupdate": false, "share": "disabled", "provider": {
 "compat": {"npm": "@ai-sdk/openai-compatible", "name": "compat", "options": {"baseURL": "$P/L/$l/openai/v1", "apiKey": "capture-dummy-key"}, "models": {"$M": {"name": "$M", "tool_call": true}}},
 "google": {"options": {"baseURL": "$P/L/$l/google/v1beta", "apiKey": "capture-dummy-key"}}}}
EOF
    timeout 120 $OC -m $([ $F = chat ] && echo compat || echo google)/$M "$@" </dev/null 2>&1 | tail -6; }
  run $L-A1-parallel "$P1"; run $L-A2-continue --continue "$P2"; run $L-A3-continue --continue "$P3"
fi
