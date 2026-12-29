#!/bin/bash
# Claude Code, interactive (tmux) and auto-compaction. Runs inside the container.
set -euo pipefail
mkdir -p /box/work/cc && cd /box/work/cc
export DISABLE_AUTOUPDATER=1 ANTHROPIC_API_KEY=$CAPTURE_KEY CLAUDE_CODE_GATEWAY_HINT_HEADERS=1
python3 -I - <<'P'
import json,os
p='/box/home/.claude.json'
d=json.load(open(p)) if os.path.exists(p) else {}
d['hasCompletedOnboarding']=True
d['customApiKeyResponses']={'approved':[os.environ['CAPTURE_KEY'][-20:]],'rejected':[]}
d.setdefault('projects',{}).setdefault('/box/work/cc',{})['hasTrustDialogAccepted']=True
json.dump(d,open(p,'w'))
P
T="tmux -S /tmp/t.sock"
$T new-session -d -x 160 -y 50 -s c "ANTHROPIC_BASE_URL=$P/L/cc-T1-interactive/anthropic claude --model claude-haiku-5-5 --allowedTools Read"
sleep 8; $T capture-pane -p -t c | rg -v '^\s*$' | head -30
$T send-keys -t c "Use the Read tool on notes.txt and tell me the secret word." ; sleep 1; $T send-keys -t c Enter
sleep 20; $T capture-pane -p -t c | rg -v '^\s*$' | tail -20
$T send-keys -t c "And the second line? Answer from memory."; sleep 1; $T send-keys -t c Enter
sleep 12; $T capture-pane -p -t c | rg -v '^\s*$' | tail -12
$T kill-server || true
