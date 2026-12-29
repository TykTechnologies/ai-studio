#!/bin/bash
# Codex: no global AGENTS.md, and a file over the 32 KiB default limit. $1 = model.
set -euo pipefail
R=/work/repo-cx-edge; bash /scripts/instructions-repo.sh $R; cd $R
export CAPTURE_KEY=capture-dummy-key TERM=dumb CODEX_HOME=/home/dev/codex-edge
mkdir -p $CODEX_HOME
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
cx cx-IH1-no-global "Say done." | tail -n 1
cd svc
for i in $(seq 1 1200); do echo "AGENTS-LINE-$i: rule number $i."; done > ../AGENTS.md
cx cx-IH2-over-limit "Say done." | tail -n 1
