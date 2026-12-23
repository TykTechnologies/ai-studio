#!/bin/bash
# Claude Code, print mode. Runs inside the container.
set -euo pipefail
mkdir -p /box/work/cc && cd /box/work/cc
printf 'secret word: marmalade\nsecond line: tangerine\n' > notes.txt
printf 'colour: teal\n' > other.txt
export DISABLE_AUTOUPDATER=1 ANTHROPIC_API_KEY=capture-dummy-key TERM=dumb
cc() { # label, args...
  local label=$1; shift
  ANTHROPIC_BASE_URL="$P/L/$label/anthropic" timeout 240 claude -p --model claude-haiku-5-5 --output-format json "$@" < /dev/null
}
sid() { python3 -I -c 'import json,sys; print(json.load(sys.stdin)["session_id"])'; }
save() { tee "/box/work/$1.json"; }

# Hint headers off, for comparison.
cc cc-N1-nohints --allowedTools Read -- "Use the Read tool on notes.txt and tell me the secret word. One short sentence." | save cc-N1 | sid

export CLAUDE_CODE_GATEWAY_HINT_HEADERS=1
A=$(cc cc-A1-fresh --allowedTools Read -- "Use the Read tool on notes.txt and tell me the secret word. One short sentence." | save cc-A1 | sid); echo "A=$A"
cc cc-A2-resume --resume "$A" --allowedTools Read -- "Use the Read tool on notes.txt and other.txt in parallel. What is the colour? One short sentence." | save cc-A2 | sid
cc cc-A3-compact --resume "$A" -- "/compact" | save cc-A3 | sid
cc cc-A4-after-compact --resume "$A" --allowedTools Read -- "Repeat the secret word." | save cc-A4 | sid
cc cc-D1-subagent --allowedTools "Agent,Task,Read" -- "Delegate this with the Agent tool to exactly one general-purpose sub-agent: it must read notes.txt and report the secret word. Then tell me the word in one sentence." | save cc-D1 | sid
cc cc-D2-nested --allowedTools "Agent,Task,Read" -- "Use the Agent tool to start one general-purpose sub-agent. Instruct it to itself use the Agent tool to start one further general-purpose sub-agent that reads other.txt and reports the colour, and to pass the answer back (if it has no Agent tool it should say so and read the file itself). Then tell me the colour in one sentence." | save cc-D2 | sid
