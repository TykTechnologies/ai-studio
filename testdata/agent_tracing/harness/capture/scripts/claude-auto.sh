#!/bin/bash
# Auto-compaction: a small auto-compact window and a file that fills it.
set -euo pipefail
cd /box/work/cc
python3 -I -c 'print("\n".join("line %d: the quick brown fox jumps over the lazy dog %d"%(i,i*7919%1000) for i in range(1400)))' > big.txt
export DISABLE_AUTOUPDATER=1 ANTHROPIC_API_KEY=capture-dummy-key CLAUDE_CODE_GATEWAY_HINT_HEADERS=1 CI=true
export CLAUDE_CODE_AUTO_COMPACT_WINDOW=100000 CLAUDE_AUTOCOMPACT_PCT_OVERRIDE=45
ANTHROPIC_BASE_URL="$P/L/cc-E1-autocompact/anthropic" timeout 240 claude -p --model claude-haiku-5-5 --output-format json --allowedTools Read -- "Use the Read tool on big.txt twice, one call after the other: first lines 1-700, then lines 701-1400. Then use Read on notes.txt and tell me the secret word." < /dev/null | head -c 700
