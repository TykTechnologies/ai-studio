# Coding-harness session ids: recorded traffic

These fixtures are real requests from coding harnesses, recorded through a local recording proxy. This part describes the 2026-10-20 capture (bead `midsommar-clean-jyx.52`); the later ones have their own sections below. The session-id extractors (precedence level 5, `correlation.harness_session_headers`) are tested against them. An extractor ships only for an id verified here.

Each line in the files is one request with these fields:
- `run`: the capture step;
- `method`, `path`, `status`;
- all request headers, with credentials replaced by `<redacted>`;
- `body`: a content-stripped skeleton of the JSON body.

The skeleton keeps the structure, ids, roles, types, model names and `metadata`. Every other string becomes `<str:N>`, where N is its length. The Claude Code `device_id` and `account_uuid` are replaced by placeholders. Session ids are random and are kept.

Run labels:
- `A1` is a fresh session.
- `A2` and `A3` continue it: resume by id, then continue the last session.
- `B` and `C` are two parallel fresh sessions. The proxy's label is global, so both may carry the `C` label.
- In `opencode-1.18.23/anthropic-messages.jsonl`, `A1` also holds an earlier attempt that aborted on a broken pipe, so `A1` there has two sessions. The extractor tests key on `A2`/`A3`.

The tests in `pkg/agenttrace/declared` replay these files.

## What was verified

| Harness | Version | API | Signal | Stability |
|---|---|---|---|---|
| Claude Code | 2.1.304 | Anthropic Messages | Header `X-Claude-Code-Session-Id: <uuid>` | Per session. The same across `--resume` and `--continue`, which start a new process. Distinct for parallel sessions. |
| Claude Code | 2.1.304 | Anthropic Messages | Body `metadata.user_id`: a JSON **string** `{"device_id":"<sha256 hex>","account_uuid":"","session_id":"<uuid>"}` | The same `session_id` as the header |
| Claude Code | 2.1.304 | Anthropic Messages | Header `X-Claude-Code-Agent-Id: <17 hex>` | Only on sub-agent (Agent/Task tool) requests, one id per sub-agent. Main-thread requests have none. |
| OpenCode | 1.18.23 | Anthropic Messages | Headers `X-Session-Id: ses_<26 chars>` and `X-Session-Affinity` (the same value) | Per session. The same across `--session` and `--continue`. Distinct for parallel sessions. |
| OpenCode | 1.18.23 | OpenAI Responses | Headers `X-Session-Id`, `Session-Id` and `X-Session-Affinity` (the same value), `Originator: opencode`; body `prompt_cache_key` = the session id; `store: false` | As above. `store:false` means there is no `previous_response_id` chain. |
| Codex CLI | 0.160.1 (`codex exec`, via `npx`) | OpenAI Responses | Headers `Session-Id`, `Thread-Id` and `X-Client-Request-Id`, all the session id (UUIDv7); body `prompt_cache_key` and `client_metadata.session_id` are the same; `Originator: codex_exec`; `store: false` | Per session. The same across `exec resume <id>` and `resume --last`. Distinct for parallel sessions. `X-Client-Request-Id` is per session, **not** per request. |
| Codex CLI | 0.160.1 | OpenAI Responses | Header `X-Codex-Turn-Metadata`: a JSON string with `session_id`, `thread_id`, `turn_id`, `root_turn_id`, `agent_name` (`/root`), `request_kind` (`turn`), `model`, `installation_id` and more | `turn_id` is the same for every request of one user turn and new for each turn, so it gives exact turn boundaries. `agent_name` is path-style. Only `/root` was seen; sub-agent paths were not captured. `installation_id` is a stable per-install id: never store it. |

Notes for the extractors and the assembler:
- **Header precedence.** OpenCode's `X-Session-Id` is the same header as the OpenRouter compatibility family (`x-session-id`, precedence level 3). It is already grouped while compat headers are on, but labelled with the OpenRouter source. Identify OpenCode by `User-Agent: opencode/<version>` to label it correctly.
- **Side calls share the session id.** OpenCode's first request in each session is a title-generation call with no tools. On OpenAI it goes to a different, smaller model than the one configured (`gpt-5.4-nano` here).
- **Claude Code sub-agents.** Sub-agent requests carry the parent's session id plus `X-Claude-Code-Agent-Id`. That identifies a declared sub-agent; linking it to the parent's Agent tool call still needs R5 or the tool result.
- **Codex sends store:false and resends the full history**, like OpenCode on OpenAI, so there is no `previous_response_id` chain (R3). Trailing-result detection (R1) must use only the results after the last model-output item.
- **Codex `X-Client-Request-Id`** is the session id. The spec lets the gateway set this header to its span id for OpenAI. Doing so would overwrite a client value, so the gateway must not touch it when the client already sent one.
- **Legacy metadata shape.** Older Claude Code versions are reported to send `metadata.user_id` as `user_<hash>_account_<uuid>_session_<uuid>`. That shape was not captured here, so an extractor for it must stay off by default until it is verified.

## 2026-12-22 capture (beads `midsommar-clean-d5wx.5` and `.79`)

Newer versions, plus hint headers, compaction, sub-agents and three more harnesses. Same line format, with two extra fields: `usage` (what the vendor reported) and, on Bedrock, `upstream_tools_dropped`. The `usage` totals are real; the body strings are still only lengths.

Run labels: `A1` fresh, `A2` resumed by id, `D*` sub-agents, `E1`/`C1`/`A3-compact` compaction. `cc-N1` has hint headers off, `cc-T1` is the interactive TUI, `cx-oai-R1` is `codex exec review`. In the Chat Completions and Google runs, `A1-parallel` asks for two reads in parallel and then a third, and `A2`/`A3` continue the session.

| Harness | User-Agent | Session | Turn | Sub-agent and parent | Compaction |
|---|---|---|---|---|---|
| Claude Code 2.1.355 with `CLAUDE_CODE_GATEWAY_HINT_HEADERS=1` | `claude-cli/2.1.355 (external, sdk-cli)`; `(external, cli)` in the TUI | `X-Claude-Code-Session-Id` (UUID) | `X-Claude-Code-Prompt-Id` (UUID), shared by the main thread and all its sub-agents. **Absent on compaction and auxiliary requests.** | `X-Claude-Code-Agent-Id` (17 hex), `-Agent-Type`, and `-Parent-Agent-Id` only from the second nesting level | Request: `X-Claude-Code-Request-Class: compaction` and `X-Claude-Code-Compaction: auto\|manual`. After an automatic one, later requests carry `X-Claude-Code-Context-Compacted: auto`; none was seen after a manual one followed by a new process. |
| Codex CLI 0.179.0 | `codex_exec/0.179.0 (...)` | `Session-Id`: the root session, also on sub-agent requests | `turn_id` in `X-Codex-Turn-Metadata`; a sub-agent has its own, plus `parent_turn_id` and `root_turn_id` | `Thread-Id` is the sub-agent's own; `X-Codex-Parent-Thread-Id`; `X-Openai-Subagent: collab_spawn\|review`; `subagent_kind` in the metadata | `request_kind: "compaction"` and a `compaction` object (`trigger`, `reason`, `phase`) in the metadata; `window_number` goes up afterwards |
| OpenCode 1.19.6 (npm `opencode-ai`) | `opencode/1.19.6 ...` | `X-Opencode-Session-Id` = `X-Session-Id` = `X-Session-Affinity` | none | A sub-agent has its own id in all three; the parent is in `X-Opencode-Parent-Session-Id` and `X-Parent-Session-Id` | no signal |
| OpenCode 2.6.6 (npm `@opencode/cli`) | `opencode/latest/2.6.6/cli` | `X-Opencode-Session-Id`; also `X-Opencode-Session`, `X-Session-Id`, `X-Session-Affinity` | none (`Traceparent` and `B3` are sent) | Only `X-Opencode-Session-Id` is the sub-agent's. **The other three hold the root session**, unlike v1. Parent headers as in v1. | no signal |
| Goose 1.64.0 | **none sent** | `Agent-Session-Id: 20261222_1` | none | A sub-agent has its own id and nothing links it to its parent | no signal |
| Copilot CLI 1.0.129, BYOK, not signed in to GitHub | `copilot-agent-runtime/1.0.129` | `X-Client-Session-Id` (UUID), kept on resume | none; `X-Initiator: user` marks the first request of a turn, `agent` the rest | Same session id as the parent; only `X-Interaction-Type: conversation-subagent` tells them apart | not captured |

Request classes seen from Claude Code: `main`, `subagent`, `compaction`, `auxiliary`. It also sends the finer `X-Claude-1p-Request-Class`, and `X-Claude-Code-Prev-Tool-Durations`. Without the hint variable only the session id was sent on main-thread requests.

Things to know when using these:
- **Goose ids are not unique.** They are a per-install daily counter: the Goose fixtures come from separate installs and all start with `20261222_1`. Scope them by user or App.
- **OpenCode v2 uses a WebSocket on OpenAI** (`GET /v1/responses`, 101). In run `W1` only the title call is a POST. In `A1`, `A2` and `D1` the recorder broke the WebSocket and OpenCode fell back to POST. The recorder keeps the handshake, never the frames.
- **Codex on a non-OpenAI provider** is `bedrock-responses.jsonl` (gpt-oss on Amazon Bedrock). Bedrock refuses Codex's `namespace` tools with a 400, so the recorder dropped them upstream; the recorded bodies are what Codex sent. The first turn completed. In `A2` Bedrock rejected the replayed history inside the stream, and the six records are Codex's retries of one request. Anthropic has no Responses API: Codex gets a 404 there.
- **Codex puts its tools in `input`** for some models: an `additional_tools` item and no top-level `tools` (all of `cx-oai-*`).
- **Chat Completions** is in `opencode-2.6.6/openai-chat.jsonl` (gpt-5.5 through `@ai-sdk/openai-compatible`, two parallel tool calls) and `copilot-cli-1.0.129/openai-chat.jsonl` (gpt-4.1, single tool calls). Session headers are the same as on the other APIs. Neither sends `prompt_cache_key`.
- **`max_tokens` on Chat Completions.** Copilot, and OpenCode 1.19.6 through the same provider package, send it, and gpt-5.5 and gpt-5.6-luna refuse it with a 400. The first two records of the Copilot file are such 400s: valid evidence for the headers, not for the session.
- **Google has two formats.** OpenCode 1.19.6 and Goose use `:streamGenerateContent`. OpenCode 2.6.6 uses the Interactions API: `POST /v1beta/interactions`, model in the body, `input` items of type `user_input`, `thought`, `function_call` and `function_result`, and usage in the `interaction.completed` event as `total_input_tokens`, `total_cached_tokens`, `total_output_tokens` and `total_thought_tokens`. It sends `store: false` and the full history.
- **Parallel calls on Google** are in both OpenCode files. Goose joined the two reads into one shell command, so its file has only single calls.
- The Google files each keep one title call without a status: the harness cancelled it before an answer came.
- Goose used the Responses API for gpt-5.5 even with `OPENAI_BASE_PATH=v1/chat/completions`, so there is no Goose Chat Completions fixture.
- Not captured: `CLAUDE_CODE_*` behavior in a real CI runner, Codex's TUI, WebSocket frames, Copilot signed in to GitHub.

Also scrubbed: the per-project `X-Opencode-Project` id and the kernel release in OpenCode v1's User-Agent, and all ids in Claude Code's `body.safeguards` (origin unknown; numbered, so equal ids stay equal).

## 2026-12-29 capture: instruction files (bead `midsommar-clean-p9x9.46`)

`claude-code-2.1.358/instructions.jsonl` and `codex-cli-0.180.0/instructions.jsonl` show how instruction files and skills appear in a request. They keep the texts that carry them. The files, paths and prompts are all synthetic, and each file names itself (`ROOT-FILE`, `SVC-FILE`, and so on). All other strings are still lengths. In Claude Code's environment message only the working directory and the synthetic skills are kept.

Runs (`cc-` is Claude Code, `cx-` is Codex):

| Run | What it shows |
|---|---|
| `IA1`, `IA2` | A fresh session, then a resumed one that reads files in sub-directories |
| `IA3` | Files edited between two processes of the same session |
| `IA4`, `IA5` | Compaction and the requests after it. Codex compacts and continues within `IA4`. |
| `IB1` | Files edited while the process runs |
| `IC1`, `ID1` | Skills; sub-agents |
| `IE1`, `cc-IE2` | The user pastes text that looks like an instruction block |
| `cc-IF1` | Started in `svc/api` instead of the root |
| `cc-IH1` | One line changed in a 40-line file; a file that contains reminder tags and a file header |
| `cx-IG1` | `AGENTS.override.md` |
| `cx-IH1`, `cx-IH2` | No global `AGENTS.md`; a file over the size limit |

### Claude Code 2.1.358

**Start of a session.** One block, the first of the first user message, holds all files: `<system-reminder>\nCodebase and user instructions are shown below. ...`. Each file starts with a header, then a blank line, the content and a blank line:

    Contents of <absolute path> (<kind>):

The kinds seen are `organization-managed policy instructions`, `user's private global instructions for all projects`, `project instructions, checked into the codebase` and `user's private project instructions, not checked in`. Order: managed, user, project `CLAUDE.md`, its imports, rules, `CLAUDE.local.md`, then the `CLAUDE.md` files of sub-directories down to the working directory.

- An imported file has its own header, after the file that imports it. The `@path` stays in the importing file. An `@path` in a code block is not imported.
- A line in a file that looks like a header gets the prefix `[text of this file, not a heading from Claude Code] `, so a split at line starts worked in this block. `memory.jsonl` shows the same for an imported file, a rule and the re-read block, and for a line `Instructions no longer present:`. A path with a line break is in quotes in the header, as a JSON string. Not recorded: a header without a kind, or a `</system-reminder>` in a file of the start block. Do not take a split as proof of which file a text came from.
- The content is not the file byte for byte: HTML comments, a rule's front matter and blank lines at the end are gone. Zero-width and bidi characters stay.
- The set of files depends on the working directory. From `svc/api` the same checkout also had both `svc` files, and the imports of the root file were missing.

**Memory.** `memory.jsonl` has two requests of a repository with an auto-memory file, recorded without a network against a local server that answers `ok`; only the blocks with files are kept. The memory is not in the start block but in the next one, `<system-reminder>\nAuto-memory is shown below.\n\n`, with a header of the kind `user's auto-memory, persists across conversations`, a note, and `> ` before each line. After an edit and a resume, a block of the same form follows the re-read block. The memory's other files are not sent.

**Files loaded later.** When a tool reads a file in a sub-directory, that directory's `CLAUDE.md` files and the rules whose `paths` match follow the tool result in the same user message, one `<system-reminder>\nContents of <absolute path>:\n\n...` block per file, without a kind. Here a header look-alike in the content is **not** prefixed: only the first header counts. Reminder tags in the content are escaped (`<\/system-reminder>`, `<\system-reminder>`). A block can end with an extra newline, and the same block can have it in one request and not in the next: trim before hashing.

**Changes.**
- Between processes (resume): the first block stays as it was. A new one, `Instruction files were re-read when this session started; ...`, has the full new content of each changed file, and `Instructions no longer present: <path>` for each one that is gone. A changed sub-directory file comes again in full when a tool next reads there.
- While the process runs, a changed file that was loaded later gives a message with role `system`: `Note: <path> changed on disk since you last read it. ...` with numbered lines **around the change only**. The new content cannot be hashed from it.
  `notices.jsonl` shows what else the message can have. All of it is after an empty line, and each line of the file has its number, also an empty one, whatever line breaks the file uses:
  - `<total_tokens>N tokens left</total_tokens>` at the end, when Claude Code's reminder of the remaining tokens is on. The number is another one in each session.
  - Another changed file's `Note: ...`, or what a hook adds as context, which comes first.
  - Lines about the change itself: `...` between two places, `... [N fewer lines here than before] ...`, and after the lines `... [N lines truncated] ...`.
- While the process runs, a changed root `CLAUDE.md` gives nothing. Its new text appears only if a tool reads the file, as a normal tool result.
- After compaction the start block is sent again, with the current content, but in a later message (`messages[3]` here). Sub-directory files come again when a tool reads there.

**Sub-agents.** A `general-purpose` sub-agent gets the same start block. An `Explore` one gets none, but does get the files loaded later.

**Skills.** The list (`- <name>: <description>`) is in the environment message, role `system`, without paths. A skill that runs is a text block after the tool result: `Base directory for this skill: <absolute directory>\n\n<body>`, without the front matter.

**Pasted text.** A pasted copy of the start block arrives unescaped, as the user's own text block. In a fresh session it differs from the real one only by position: the real one is the first block of the first message.

**Shape of system messages.** The `content` of a `system` message (environment, `Note: ...`) is a list of blocks in one request and can be a plain string in a later one.

`AGENTS.md` files were in the checkout and were not loaded.

**`notices.jsonl`** (2 January 2027, bead `midsommar-clean-p9x9.132`) has the last request of seven sessions, recorded like `memory.jsonl`, with `CLAUDE_CODE_TOTAL_TOKENS_REMINDER=padded-countdown`. Runs `IK1` and `IK2` have the same edit, `IK3` a file whose last line looks like the reminder, `IK4` two changed files, `IK5` a hook with context, `IK6` a change of 3,000 lines and `IK7` removed lines. In two sessions each, nothing around the text differed in the other forms above, nor in those of Codex below.

### Codex CLI 0.180.0

**Start of a session.** One `input` message with role `user` holds all files:

    # AGENTS.md instructions for <working directory>

    <INSTRUCTIONS>
    <global file>

    --- project-doc ---

    <root file><blank line><file of the sub-directory>
    </INSTRUCTIONS>

- **There is no boundary between project files and no path of any file.** The only path is the working directory. `--- project-doc ---` separates the global file from all project files together, and is absent when there is no global file. Nothing in a file is escaped, so a file can contain that line, or a header.
- Project files are kept as they are, with blank lines at the end and hidden characters. The global file loses its last newline.
- `AGENTS.override.md` replaces `AGENTS.md` of its directory, without a sign of it.
- All project files together are cut at 32,768 bytes, in the middle of a line and without a notice. In `IH2` the `svc` file is missing completely. That run had no global file, so it is not known whether the global file counts towards the limit.
- Files below the working directory are not loaded, also not when a command reads there.

**Changes.** On resume after an edit, a second message of the same form starts with `These AGENTS.md instructions replace all previously provided AGENTS.md instructions.` and has all files again. The first message stays. Within one run nothing was sent for an edit. After compaction there is one message with the current content, without that sentence.

**Sub-agents** get the same message.

**Skills.** The list is a `developer` message, `<skills_instructions>`, with a short path per skill (`r1/gamma/SKILL.md`) and a table of roots. A skill the user names is a `user` message: `<skill>\n<name>..</name>\n<path>absolute path</path>\n<whole file>\n</skill>`, with the front matter. The model can also read the file with a command; that is a normal tool result.

**Where the real message is, and pasted text.** A pasted copy has the same form and role as a real message. What the fixtures show:

| Message | Position | Content parts |
|---|---|---|
| Real, start of a session | Before the first prompt | 2: the instructions, then `<environment_context>` |
| Real, after compaction (`IA4`) | After the old prompts that Codex keeps (`input[5]` or `[6]`) | 2, the same |
| Real, replacement on resume (`IA3`) | After earlier turns (`input[14]`), directly before the new turn's prompt | 1 |
| Pasted (`IE1`) | The turn's prompt, here the last message | 1 |

So a replacement cannot be told from a paste reliably. A pasted copy in an earlier turn was not recorded.

### Not captured

Interactive use of both clients (several turns in one process), Windows paths, Codex on macOS, `CLAUDE.md` files over Claude Code's size limits, plugins' skills, and other harnesses.

### Re-capturing

As below, with these steps instead of the harness runs. `box.sh` is replaced by `instructions-box.sh`, which mounts the checkout at `/work`. When 47921 is in use, export `PORT` for both the proxy and the box. The Claude Code edge script uses the user-level file that `claude-instructions.sh` creates, so run them in this order:

```bash
ibox() { bash "$OUT/scripts/instructions-box.sh" bash "/scripts/$@"; }
ibox claude-instructions.sh; ibox claude-instructions-edge.sh
ibox codex-instructions.sh gpt-5.6-luna; ibox codex-instructions-edge.sh gpt-5.6-luna
python3 -I "$C/keep_instructions.py" "$OUT/out/capture.jsonl" "$OUT/out/raw.jsonl" > "$OUT/out/kept.jsonl"
python3 -I "$C/sanitize.py" "$OUT/out/kept.jsonl" testdata/agent_tracing/harness
```

## 2026-12-31 capture: whole sessions with their hooks (bead `midsommar-clean-kh3ib.1`)

`claude-code-2.1.358/sessions.jsonl`, `codex-cli-0.180.0/sessions.jsonl` and `opencode-2.7.0/sessions.jsonl` are whole sessions through a Studio and a Microgateway to the real vendor. Paths are therefore the gateway's, such as `/llm/call/signin/v1/responses`. The hook payloads of the same Claude Code and Codex sessions are in `../../agent_hooks/<client>/linux-x64/session.jsonl`, with the same IDs.

Extra fields: `start_ms` and `end_ms`, counted from the first call of the file, and `response_tool_ids`, the IDs of the tool calls in the answer. The lines are in the order the calls started.

| Run | What it shows |
|---|---|
| `cc-L1-tool` | Interactive. The first call of the session is a side request (`auxiliary`), just before the first `main` call. |
| `cc-L2-subagent` | A sub-agent in the background: the main thread answers first, then the sub-agent goes on with the same prompt ID. When it is done, Claude Code starts a prompt of its own, with a new prompt ID. |
| `cc-L3-compact` | `/compact` after a finished turn |
| `cc-L4-after-compact` | The next prompt |
| `cc-L5-autocompact` | Another session, with `-p`: two automatic compactions within one prompt |
| `cx-L1-tool`, `cx-L2-subagent`, `cx-L3-compact` | One Codex session, resumed twice: a tool call, a sub-agent, two automatic compactions within one turn. Calls that return a tool result end with a `custom_tool_call_output` item, except seq 8 and 11, where a `message` item follows it. |
| `oc-L1-tool`, `oc-L2-subagent` | One OpenCode session: a title call next to the first call, and a sub-agent in the background. The credential was a configured key; OpenCode's own sign-in sends a bearer token. |

IDs in the traffic and in the hook:

| | Tool call | Turn |
|---|---|---|
| Claude Code | The same `toolu_` ID, also for a sub-agent | `prompt_id` is `X-Claude-Code-Prompt-Id`. The hooks around a manual `/compact` have a prompt ID that no request carries. |
| Codex | Different: `call_` in the traffic, `exec-` in the hook, and not one hook call per traffic call | The same `turn_id`. A sub-agent's hook has the sub-agent's own turn, not `root_turn_id`. |

## Re-capturing after a harness upgrade

The tooling is in `capture/`. The harnesses run in a throwaway container with their own HOME. The proxy runs on the host and holds the vendor keys. A harness sends the random token of the proxy's run as its API key, and the proxy replaces it with the vendor's, so no key reaches a harness. The proxy refuses other callers and other endpoints than those in `endpoints`.

```bash
C=$PWD/testdata/agent_tracing/harness/capture
export OUT=/path/to/scratch VENDORS_ENV=/path/to/vendors.env   # VT_ANTHROPIC_API_KEY, VT_OPENAI_API_KEY, VT_GOOGLEAI_API_KEY, VT_BEDROCK_*
mkdir -p "$OUT/proxy" "$OUT/image" "$OUT/out" && cp -r "$C/scripts" "$OUT/"
cp "$C/proxy.go.txt" "$OUT/proxy/main.go"
(cd "$OUT/proxy" && go mod init capproxy && go mod tidy && go build -o "$OUT/capproxy" .)
bash "$OUT/scripts/proxy.sh" &

cp "$C/Dockerfile" "$OUT/image/"   # and the goose binary
docker build -t gov-tests-harness "$OUT/image"

box() { bash "$OUT/scripts/box.sh" bash "/scripts/$@"; }
box claude.sh; box claude-tui.sh; box claude-auto.sh
box codex.sh oai openai/v1 gpt-5.6-luna; box codex.sh bedrock bedrock/v1 openai.gpt-oss-120b
box opencode.sh v1 ant anthropic/claude-haiku-5-5   # and v2, and "oai openai/gpt-5.6-luna"
box opencode-ws.sh v2 oai openai/gpt-5.6-luna
box opencode-compact.sh v1 ant anthropic/claude-haiku-5-5; box opencode2-compact.sh
box copilot.sh ant anthropic anthropic claude-haiku-5-5; box copilot.sh oai openai openai/v1 gpt-5.6-luna responses
box goose.sh anthropic ant claude-haiku-5-5; box goose.sh openai oai gpt-5.6-luna
box chat.sh opencode chat gpt-5.5; box copilot.sh chat-41 openai openai/v1 gpt-4.1 completions
box chat.sh opencode gem gemini-3.1-flash-lite   # and opencode1, goose

python3 -I "$C/summarize.py" cc- "$OUT/out/capture.jsonl"   # eyeball the signals
python3 -I "$C/sanitize.py" "$OUT/out/capture.jsonl" testdata/agent_tracing/harness
```

Update the versions in `Dockerfile` and `sanitize.py` first. `out/raw.jsonl` holds full bodies: never commit it.

Before committing:
1. Grep the new files for key prefixes, local paths, the host name and 64-hex hashes.
2. Update the tables above.
3. Keep the old version directory until the extractor's version range drops it.
