#!/bin/bash
# OpenCode. $1 = v1|v2, $2 = tag (ant|oai), $3 = model.
set -euo pipefail
V=$1 TAG=$2 MODEL=$3
BIN=opencode; [ "$V" = v2 ] && BIN=/opt/oc2/node_modules/.bin/opencode
D="/box/work/oc-$V-$TAG"; mkdir -p "$D"; cd "$D"
printf 'secret word: marmalade\nsecond line: tangerine\n' > notes.txt
printf 'colour: teal\n' > other.txt
X="/box/home/oc-$V-$TAG"; mkdir -p "$X"/{config,data,cache,state}
export XDG_CONFIG_HOME=$X/config XDG_DATA_HOME=$X/data XDG_CACHE_HOME=$X/cache XDG_STATE_HOME=$X/state
export CAPTURE_KEY=capture-dummy-key OPENCODE_DISABLE_AUTOUPDATE=1 TERM=dumb
cfg() { cat > opencode.json <<EOF
{"\$schema": "https://opencode.ai/config.json", "autoupdate": false, "share": "disabled",
 "provider": {
  "anthropic": {"options": {"baseURL": "$P/L/$1/anthropic/v1", "apiKey": "{env:CAPTURE_KEY}"}},
  "openai": {"options": {"baseURL": "$P/L/$1/openai/v1", "apiKey": "{env:CAPTURE_KEY}"}}}}
EOF
}
FLAGS=(--format json); [ "$V" = v2 ] && FLAGS+=(--standalone --auto)
[ "$V" = v1 ] && FLAGS+=(--pure)
export ANTHROPIC_API_KEY=capture-dummy-key OPENAI_API_KEY=capture-dummy-key
oc() { local label=$1; shift; cfg "$label"; timeout 150 $BIN run "${FLAGS[@]}" -m "$MODEL" "$@" < /dev/null; }
sid() { python3 -I -c 'import json,sys
f=None
for l in sys.stdin:
    try: e=json.loads(l)
    except Exception: continue
    f=f or e.get("sessionID") or (e.get("part") or {}).get("sessionID")
print(f)'; }
s() { tee "/box/work/$1.jsonl"; }
L=oc-$V-$TAG
A=$(oc $L-A1-fresh "Use the read tool on notes.txt and tell me the secret word. One short sentence." | s $L-A1 | sid); echo "A=$A"
[ "$A" = None ] && { tail -c 1500 /box/work/$L-A1.jsonl; exit 1; }
oc $L-A2-session --session "$A" "Now what is on the second line? One short sentence." | s $L-A2 | sid
oc $L-D1-subagent "Use the task tool to start exactly one general sub-agent that reads notes.txt and reports the secret word. Then tell me the word." | s $L-D1 | sid
