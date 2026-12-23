# Codex CLI on Linux with what its gateway sign-in needs: an OS keyring
# (gnome-keyring on a session bus of its own). The harness builds it and runs
# it as the user running the test (codex_test.go).
FROM node:22-bookworm-slim
ARG CODEX_VERSION
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates bubblewrap dbus gnome-keyring procps \
 && rm -rf /var/lib/apt/lists/* \
 && npm install -g @openai/codex@${CODEX_VERSION} \
 && chmod 666 /etc/passwd
# "Opens" a page by writing its address down for the harness.
COPY <<"EOF" /usr/local/bin/xdg-open
#!/bin/sh
printf %s "$1" > "$HOME/browser-url.tmp" && mv "$HOME/browser-url.tmp" "$HOME/browser-url"
EOF
COPY <<"EOF" /usr/local/bin/keyring-session
#!/bin/sh
set -e
getent passwd "$(id -u)" >/dev/null || echo "agent:x:$(id -u):$(id -g)::$HOME:/bin/sh" >> /etc/passwd
mkdir -p "$HOME/.cache" "$HOME/.local/share/keyrings"
dbus-daemon --session --address="$DBUS_SESSION_BUS_ADDRESS" --nofork --nopidfile &
while [ ! -S /tmp/bus ]; do sleep 0.1; done
printf signin | gnome-keyring-daemon --unlock --components=secrets >/dev/null
touch /tmp/ready
exec sleep infinity
EOF
RUN chmod 755 /usr/local/bin/xdg-open /usr/local/bin/keyring-session
ENV DBUS_SESSION_BUS_ADDRESS=unix:path=/tmp/bus HOME=/home/agent
CMD ["keyring-session"]
