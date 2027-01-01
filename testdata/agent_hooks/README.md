# Coding-agent hooks: recorded payloads and failure behaviour

What Claude Code, Codex and the Grok Build terminal really send to a pre-tool hook, and what they do when the hook fails. Recorded from real clients calling real models (bead `midsommar-clean-p9x9.44`, 2026-12-29). `tyk-ai hook` and the policy emitters are built on these files.

One folder per client version and platform:
- `payloads.jsonl`: one payload per event and tool. `payload` is what the hook got on its standard input. `env` has the names of the client's environment variables, `parents` the processes above the hook.
- `results.jsonl`: one line per case of `capture/run.mjs`. `tool_ran` says whether the command left its file behind (only for cases that run the marker command), `hooks` which hooks ran, `said` what the client or the model reported. `said` can be wrong: models sometimes invent an answer. Trust `tool_ran` and `hooks`.

- `session.jsonl` (Claude Code and Codex): all hook calls of one recording, in order, whose requests are in `../agent_tracing/harness/<client>/sessions.jsonl`. Recorded in real sessions through a local Studio and Microgateway, not by a script in `capture/`. Tool results are left out. The UUIDs are the real, random ones, so that the two files can be joined.

Paths are replaced by `/probe`, UUIDs by numbered ones, except in `session.jsonl`.

**Not recorded yet:** Windows, macOS, the Grok Build desktop app (it needs an account), and Codex's MCP Apps.

**Open questions** (on bead `.44`): grok's `toolInputTruncated` size limit (only `false` was seen); whether a Codex `allow` also skips its own approval prompt or sandbox (`native-none-hook-allow` needs a host with unprivileged user namespaces to run Codex's sandbox).

## Payload of the pre-tool event

| | Claude Code 2.1.358 | Codex 0.180.0 | grok 1.0.122 |
|---|---|---|---|
| Shell | `Bash`, `Monitor`: `command` | `Bash`: `command` | `run_terminal_command`, `monitor`: `command` |
| Read | `Read`: `file_path`, absolute | no read tool, it uses the shell | `read_file`: `target_file`, as the model wrote it (relative) |
| Write, edit | `Write`, `Edit`: `file_path`, absolute | `apply_patch`: the whole patch in `command`, paths inside it | `write`, `search_replace`: `file_path`, relative |
| Search | none seen, it used the shell | uses the shell | `grep`, `list_dir` |
| MCP | `mcp__probe__echo`, arguments in `tool_input`, plus `mcp_server.name` | `mcp__probe__echo`, arguments in `tool_input` | `probe__echo`, no `mcp__`; `tool_input` is `{"tool_name", "tool_input"}` around the arguments |
| Session | `session_id` | `session_id`, `turn_id` | `session_id` and `sessionId` |

grok sends the core fields twice, as `tool_name` and as `toolName`, **but not all fields**: `toolInputTruncated`, `toolResultTruncated`, `workspaceRoot`, `timestamp`, `toolResult` and `durationMs` come in camelCase only (there is no `tool_input_truncated`). A consumer that reads only snake_case names will miss `toolInputTruncated`. That flag means grok can hand the hook a shortened tool input; only `false` was ever recorded here and the size limit is unknown, so **a consumer must refuse (not allow) any call where `toolInputTruncated` is true**, or a padded command could be decided on its visible part. A Cursor-style `beforeShellExecution` entry in `/etc/grok/requirements.toml` gets Cursor's payload instead.

Claude Code fired `PreToolUse` **twice** for one `ToolSearch` call (same `tool_use_id`, ~40 ms apart, the second adding defaulted arguments such as `max_results`), with one `PostToolUse`. Whoever records or counts tool decisions must deduplicate by `tool_use_id`; the fixtures keep only the first.

Not every tool call fires a pre-tool hook. The customer documentation will list the calls that do not.

## When the hook fails

"Blocks" means with `onFailure: "block"` (Claude Code, Codex) or `failClosed: true` (grok). Without it, every row lets the call run.

| Failure | Claude Code | Codex | grok |
|---|---|---|---|
| Program missing | blocks | blocks | blocks |
| Exit code 1 | blocks | blocks | blocks |
| Killed | blocks | blocks | blocks |
| Timeout | blocks | blocks | blocks |
| `{not json}` | blocks | blocks | blocks |
| JSON cut off, exit 0 | **runs** | blocks | blocks |
| Unknown decision value | blocks | blocks | blocks |
| Plain text, exit 0 | **runs** | **runs** | **runs** |
| No output, exit 0 | **runs** | **runs** | **runs** |

So a hook that has to fail closed must exit with a code other than 0 when it cannot decide; exit code 2 always denies. "JSON cut off, exit 0" is one truncated input, `{"hookSpecificOutput": {"permissionDecision": ` — Claude Code ran the call on it, Codex and grok blocked.

## Answers

| Answer | Claude Code | Codex | grok |
|---|---|---|---|
| `deny` | blocked | blocked | blocked |
| `ask` | asks, also with permissions bypassed; `-p` refuses the call | **runs the call**; with `onFailure: "block"` refuses it | asks, also with `--always-approve`; `-p` refuses the call |
| `allow` | runs without the prompt; native deny and ask rules still win | runs, but the hook counts as failed: with `onFailure: "block"` **the call is blocked** | native rules and the normal prompt still apply |

A hook's `deny` wins over a native allow rule in Claude Code and grok. Codex's `allow` was recorded only with its approvals and sandbox bypassed (`--dangerously-bypass-approvals-and-sandbox`); `native-none-hook-allow`, which would show whether an `allow` also skips Codex's own prompt or sandbox, could not run because Codex's sandbox needs bubblewrap and the container has no unprivileged user namespaces, so that is unknown. `terminal-ask-*` records the tmux screen before and after the approving/refusing key; with `TERM=dumb` the captured `said` can be empty even though the prompt appeared.

## Locking

| | Claude Code | Codex | grok |
|---|---|---|---|
| Hook file a user cannot change | `/etc/claude-code/managed-settings.json` | `/etc/codex/requirements.toml` | `[hooks]` in `/etc/grok/requirements.toml` |
| Only managed hooks | `allowManagedHooksOnly` | `allow_managed_hooks_only` | `allow_managed_hooks_only` |
| Turned off by the user? | not by: `disableAllHooks`, `--bare`, `--safe-mode`, `--setting-sources` | not by: `features.hooks = false`, `--disable hooks` | not by: `disabled-hooks`, another `GROK_HOME` |

`/etc/grok/requirements.toml` must not be empty: grok then refuses to start. grok's own guide (`~/.grok/docs/user-guide/10-hooks.md`, installed with the client) says that Windows has no such file; that is not tested yet.

Several packs on one machine (`packs-*`): grok ran the hooks of `/etc/grok`, `~/.claude/settings.json` and the project's `.claude/settings.json`. It did not run those of `/etc/claude-code/managed-settings.json`, `/etc/cursor/hooks.json` or the flat entries of `.cursor/hooks.json`. The same command in several places ran once. It does obey `permissions.deny` and `allowManagedHooksOnly` in Claude Code's managed settings. With its own managed hook in `/etc/grok` **and** Claude Code's `allowManagedHooksOnly` set on the same machine (`claude-lock-grok-managed`), grok still runs its own hook: the two clients' managed settings are independent.

## Starting the hook

- Claude Code and grok run `command` with `/bin/sh -c`, or start it directly when `args` is present.
- Codex runs `command` through a shell and **ignores `args`**: the program starts without its arguments, so the whole command must be in `command`.
- `SessionStart` also runs on resume: `source` is `resume` in Claude Code and Codex, `load` in grok (`new` for a new session). A detached process started from it outlives the client in all three.

## Recording again

The clients run in a throwaway container, because `run.mjs` replaces machine-wide files. It refuses to run without the marker file that the image and the `host-*` scripts create. The container has no network and reaches only the socket of the recording proxy (`../agent_tracing/harness/capture`). The proxy runs on the host and holds the vendor keys. It writes a new random token at each start; the clients send it as their API key, and the proxy refuses everything else. No vendor key gets into a client's environment.

```bash
C=$PWD/testdata/agent_hooks/capture; export OUT=/path/to/scratch   # update versions.env and Dockerfile first
docker build -t agent-hooks "$C"
mkdir -p "$OUT/proxy" && cp "$C/../../agent_tracing/harness/capture/proxy.go.txt" "$OUT/proxy/main.go"
(cd "$OUT/proxy" && go mod init capproxy && go mod tidy && go build -o "$OUT/capproxy" .)
# needs VT_ANTHROPIC_API_KEY, VT_OPENAI_API_KEY and GOV_XAI_API_KEY in its environment
"$OUT/capproxy" -addr "unix:$OUT/proxy.sock" -token-file "$OUT/token" -vendors anthropic,openai,xai -out "$OUT/capture.jsonl" &
for client in claude codex grok; do bash "$C/box.sh" $client; done   # an optional last argument selects cases by regular expression
node "$C/fixtures.mjs" "$OUT/out" testdata/agent_hooks
```

`PROBE_EXTRA=/path/to/extra-cases.mjs` (optional) loads extra cases from a file outside this repo. Their results are marked as private, and `fixtures.mjs` leaves them out.

macOS and Windows, on a rented machine only: `capture/remote.sh`. Not run yet.

Before committing, search the new files for key prefixes, local paths and the host name. Never commit the raw `out` folder.
