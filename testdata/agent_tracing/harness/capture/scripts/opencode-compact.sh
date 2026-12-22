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
# Compaction through the local server API of the session captured earlier.
export ANTHROPIC_API_KEY=capture-dummy-key OPENAI_API_KEY=capture-dummy-key
cfg oc-$V-$TAG-E1-compact
$BIN serve --port 4599 --hostname 127.0.0.1 > /tmp/serve.log 2>&1 & sleep 8
S=$(python3 -I -c 'import re,sys; print(re.search(r"ses_\w+", open(sys.argv[1]).read()).group(0))' /box/work/oc-$V-$TAG-A1.jsonl)
head -c 600 /tmp/serve.log
curl -s http://127.0.0.1:4599/doc | python3 -I -c 'import json,sys
try: print([p for p in json.load(sys.stdin)["paths"] if "summar" in p or "compact" in p])
except Exception as e: print("doc:",e)'
curl -s -m 100 -X POST "http://127.0.0.1:4599/session/$S/summarize" -H 'content-type: application/json' -d "{\"providerID\":\"${MODEL%%/*}\",\"modelID\":\"${MODEL#*/}\"}" | head -c 300; echo
sleep 5; kill %1
