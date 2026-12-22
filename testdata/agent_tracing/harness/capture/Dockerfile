# Throwaway image with the pinned harnesses. Put the goose binary (GitHub
# release tarball, digest checked) next to this file before building.
FROM node:22-bookworm
RUN apt-get update && apt-get install -y --no-install-recommends tmux ripgrep python3 libxcb1 libgomp1 libdbus-1-3 && rm -rf /var/lib/apt/lists/*
RUN npm i -g @anthropic-ai/claude-code@2.1.355 @openai/codex@0.179.0 opencode-ai@1.19.6 @github/copilot@1.0.129
RUN npm i --prefix /opt/oc2 @opencode/cli@2.6.6
COPY goose /usr/local/bin/goose
