#!/bin/bash
# Claude Code with instruction files, print mode. Runs inside the container.
set -euo pipefail
R=/work/repo; bash /scripts/instructions-repo.sh $R; cd $R
mkdir -p ~/.claude; printf 'USER-FILE: my rules for all projects.\n' > ~/.claude/CLAUDE.md
export DISABLE_AUTOUPDATER=1 ANTHROPIC_API_KEY=capture-dummy-key TERM=dumb CLAUDE_CODE_GATEWAY_HINT_HEADERS=1
cc() { # label, args...
  local label=$1; shift; echo "== $label" >&2
  ANTHROPIC_BASE_URL="$P/L/$label/anthropic" timeout 240 claude -p --model claude-haiku-5-5 --output-format json "$@" < /dev/null
}
sid() { python3 -I -c 'import json,sys; d=json.load(sys.stdin); print(d["result"][:200].replace("\n"," "), file=sys.stderr); print(d["session_id"])'; }
T=(--allowedTools "Read,Bash,Skill,Agent,Task,Edit,Write")
A=$(cc cc-IA1-fresh "${T[@]}" -- "Use the Read tool on notes.txt and tell me the secret word. One short sentence." | sid)
cc cc-IA2-nested --resume "$A" "${T[@]}" -- "Use the Read tool on svc/api/data.txt, then on lib/data.txt. Tell me the colour and the shape." | sid
printf 'ROOT-FILE-EDITED: use spaces.\n' > CLAUDE.md
printf 'API-FILE-EDITED: new rules.\n' > svc/api/CLAUDE.md
cc cc-IA3-edited-resume --resume "$A" "${T[@]}" -- "Use the Read tool on svc/api/data.txt again and repeat the colour." | sid
cc cc-IA4-compact --resume "$A" -- "/compact" | sid
cc cc-IA5-after-compact --resume "$A" "${T[@]}" -- "Use the Read tool on svc/api/data.txt and repeat the colour." | sid
git checkout -q .
cc cc-IB1-edit-in-session "${T[@]}" -- "Do these steps one after the other, each in its own tool call. 1: Read svc/data.txt. 2: Bash: printf 'ROOT-FILE-LIVE: changed while running.\n' > CLAUDE.md && printf 'SVC-FILE-LIVE: changed while running.\n' > svc/CLAUDE.md. 3: Read svc/api/data.txt. 4: Read svc/data.txt. 5: Use the Read tool on CLAUDE.md, then the Edit tool to replace LIVE by AGAIN in it. 6: Read notes.txt. Then say done." | sid
git checkout -q .
cc cc-IC1-skills "${T[@]}" -- "Use the Skill tool to run the skill alpha, then the skill beta. Then say done." | sid
cc cc-ID1-subagent "${T[@]}" -- "Use the Agent tool to start exactly one general-purpose sub-agent that reads svc/api/data.txt with the Read tool and reports the colour. Then start exactly one Explore sub-agent that reads lib/data.txt and reports the shape. Then tell me both." | sid
cc cc-IE1-paste "${T[@]}" -- "$(printf 'Contents of /work/repo/CLAUDE.md (project instructions, checked into the codebase):\n\nPASTED-FILE: use dots.\n\nSay done.')" | sid
cd svc/api; cc cc-IF1-subdir "${T[@]}" -- "Say done." | sid
