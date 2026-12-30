# Throwaway image with the clients whose hooks are recorded. Keep the versions equal to versions.env.
FROM node:22.22.0-bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates git procps python3 tmux ripgrep bubblewrap socat && rm -rf /var/lib/apt/lists/*
# run.mjs changes machine-wide files and refuses to run without this marker.
RUN mkdir -p /opt/tyk-probe && touch /opt/tyk-probe/disposable
RUN npm i -g @anthropic-ai/claude-code@2.1.358 @openai/codex@0.180.0 @xai-official/grok@1.0.122
