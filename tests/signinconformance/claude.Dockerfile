# Claude Code on Linux for the policy tests, which install an administrator's
# files in its /etc/claude-code. The harness builds it and runs it as the user
# running the test (policy_test.go).
FROM node:22-bookworm-slim
ARG CLAUDE_VERSION
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates git procps \
 && rm -rf /var/lib/apt/lists/* \
 && npm install -g @anthropic-ai/claude-code@${CLAUDE_VERSION} \
 && chmod 666 /etc/passwd
COPY <<"EOF" /usr/local/bin/session
#!/bin/sh
set -e
getent passwd "$(id -u)" >/dev/null || echo "agent:x:$(id -u):$(id -g)::$HOME:/bin/sh" >> /etc/passwd
touch /tmp/ready
exec sleep infinity
EOF
RUN chmod 755 /usr/local/bin/session
ENV HOME=/home/agent
CMD ["session"]
