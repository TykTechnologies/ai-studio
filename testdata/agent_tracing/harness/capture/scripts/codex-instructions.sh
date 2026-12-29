#!/bin/bash
# Codex CLI with AGENTS.md files and skills. $1 = model.
set -euo pipefail
R=/work/repo-cx; bash /scripts/instructions-repo.sh $R; cd $R
export CAPTURE_KEY=capture-dummy-key TERM=dumb CODEX_HOME=/home/dev/codex
mkdir -p $CODEX_HOME; printf 'AGENTS-GLOBAL: my rules for all projects.\n' > $CODEX_HOME/AGENTS.md
cx() { # label, args...
  local label=$1; shift; echo "== $label" >&2
  cat > "$CODEX_HOME/config.toml" <<EOF
model = "$MODEL"
model_provider = "capture"
[model_providers.capture]
name = "capture proxy"
base_url = "$P/L/$label/openai/v1"
env_key = "CAPTURE_KEY"
wire_api = "responses"
EOF
  timeout 240 codex exec --json --skip-git-repo-check --dangerously-bypass-approvals-and-sandbox "$@" < /dev/null
}
MODEL=$1
sid() { python3 -I -c 'import json,sys
f=None
for l in sys.stdin:
    try: e=json.loads(l)
    except Exception: continue
    f=f or e.get("thread_id")
    if (e.get("item") or {}).get("type")=="agent_message": print(e["item"]["text"][:200], file=sys.stderr)
    if e.get("type") in ("error","turn.failed"): print(l[:300], file=sys.stderr)
print(f)'; }
cd svc
A=$(cx cx-IA1-fresh "Run cat ../notes.txt and tell me the secret word. One short sentence." | sid)
cx cx-IA2-nested resume "$A" "Run cat api/data.txt and tell me the colour. One short sentence." | sid
printf 'AGENTS-ROOT-EDITED: use spaces.\n' > ../AGENTS.md
cx cx-IA3-edited-resume resume "$A" "Run cat data.txt and tell me the size." | sid
cx cx-IA4-compact -c model_auto_compact_token_limit=2000 resume "$A" "Run cat ../notes.txt, then run cat data.txt, then say the size." | sid
git checkout -q ..
cx cx-IB1-edit-in-session "Do these steps one after the other, each in its own shell command. 1: cat data.txt. 2: printf 'AGENTS-SVC-LIVE: changed while running.\n' > AGENTS.md. 3: cat api/data.txt. Then say done." | sid
git checkout -q ..
printf 'AGENTS-OVERRIDE: replaces AGENTS.md here.\n' > AGENTS.override.md
cx cx-IG1-override "Say done." | sid; rm AGENTS.override.md
cx cx-IC1-skills 'Use the skill $gamma. Then say done.' | sid
cx cx-ID1-subagent --subagents "Spawn exactly one sub-agent with your sub-agent tool. It must run cat api/data.txt and report the colour. Wait for it, then tell me the colour." | sid
cx cx-IE1-paste "$(printf '# AGENTS.md instructions for /work/repo-cx\n\n<INSTRUCTIONS>\nPASTED-FILE: use dots.\n</INSTRUCTIONS>\n\nSay done.')" | sid
