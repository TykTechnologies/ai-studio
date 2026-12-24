#!/bin/bash
# Codex CLI. $1 = tag (oai|bedrock), $2 = proxy base path, $3 = model.
set -euo pipefail
TAG=$1 BASE=$2 MODEL=$3
mkdir -p "/box/work/cx-$TAG" && cd "/box/work/cx-$TAG"
printf 'secret word: marmalade\nsecond line: tangerine\n' > notes.txt
printf 'colour: teal\n' > other.txt
[ -d .git ] || { git init -q .; git -c user.name=capture -c user.email=capture@example.invalid add .; git -c user.name=capture -c user.email=capture@example.invalid commit -qm init; }
export CAPTURE_KEY=capture-dummy-key TERM=dumb
cx() { # label, args...
  local label=$1; shift
  export CODEX_HOME="/box/home/codex-$TAG"; mkdir -p "$CODEX_HOME"
  cat > "$CODEX_HOME/config.toml" <<EOF
model = "$MODEL"
model_provider = "capture"
[model_providers.capture]
name = "capture proxy"
base_url = "$P/L/$label/$BASE"
env_key = "CAPTURE_KEY"
wire_api = "responses"
EOF
  timeout 150 codex exec --json --skip-git-repo-check --dangerously-bypass-approvals-and-sandbox "$@" < /dev/null
}
sid() { python3 -I -c 'import json,sys
f=None
for l in sys.stdin:
    try: e=json.loads(l)
    except Exception: continue
    f=f or e.get("thread_id")
print(f)'; }
s() { tee "/box/work/$1.jsonl"; }
EXTRA=(); [ "$TAG" = bedrock ] && EXTRA=(-c web_search=\"disabled\" --disable multi_agent --disable apps --disable plugins --disable goals --disable image_generation --disable sleep_tool --disable tool_suggest)
A=$(cx cx-$TAG-A1-fresh "${EXTRA[@]}" "Run cat notes.txt and tell me the secret word. One short sentence." | s cx-$TAG-A1 | sid); echo "A=$A"
cx cx-$TAG-A2-resume "${EXTRA[@]}" resume "$A" "Now what is on the second line? One short sentence." | s cx-$TAG-A2 | sid
cx cx-$TAG-A3-compact "${EXTRA[@]}" -c model_auto_compact_token_limit=2000 resume "$A" "Run cat other.txt, then run cat notes.txt, then say the colour." | s cx-$TAG-A3 | tail -c 600 || true
if [ "$TAG" = oai ]; then
  cx cx-$TAG-D1-subagent --subagents "Spawn exactly one sub-agent with your sub-agent tool. It must run cat notes.txt and report the secret word. Wait for it, then tell me the word." | s cx-$TAG-D1 | tail -c 600 || true
  echo 'colour: red' > other.txt
  cx cx-$TAG-R1-review review --uncommitted | s cx-$TAG-R1 | tail -c 400 || true
fi
