// Runs the hook cases against one real client (bead midsommar-clean-p9x9.44).
//   sudo node run.mjs <claude|codex|grok> [case-name regular expression]
// Works on Linux, macOS and Windows. It WRITES THE MACHINE-WIDE FILES of the client
// (/etc/claude-code and so on), so run it only in a container or on a rented machine.
//   PROBE_DISPOSABLE=1  required: says that this machine may be changed. The marker file /opt/tyk-probe/disposable
//                       (C:\ProgramData\tyk-probe\disposable) is required too: the Dockerfile and host-* make it
//   PROBE_OUT           result folder (default ./out)
//   PROBE_BASE          required: the recording proxy, http://127.0.0.1:47921/L/hooks
//   PROBE_TOKEN         required: the proxy's token, which the client sends as its API key. It never gets a vendor key
//   PROBE_UID           run the client as this user id (Linux, macOS); this script needs root for the files
import { spawnSync } from "node:child_process";
import { appendFileSync, cpSync, existsSync, mkdirSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { platform } from "node:os";

const [client, filter = "."] = process.argv.slice(2);
if (process.env.PROBE_DISPOSABLE !== "1") throw new Error("set PROBE_DISPOSABLE=1 on a container or a rented machine");
const os = platform(), win = os === "win32";
// The probe is copied to a folder every user can read.
const probe = join(win ? "C:\\ProgramData\\tyk-probe" : "/opt/tyk-probe", "probe.mjs");
if (!existsSync(join(dirname(probe), "disposable"))) throw new Error("this machine is not marked as disposable: use the image of the Dockerfile, or remote.sh with a rented machine");
const out = resolve(process.env.PROBE_OUT ?? "out", client);
const uid = !win && process.env.PROBE_UID ? Number(process.env.PROBE_UID) : undefined;
cpSync(join(import.meta.dirname, "probe.mjs"), probe);
// Not a temporary folder: Grok Build loads no project hooks there. PROBE_ROOT overrides it (e.g. a home folder on a host with no sudo).
const root = process.env.PROBE_ROOT ?? (win ? "C:\\tyk-hooks" : os === "darwin" ? "/Users/Shared/tyk-hooks" : "/srv/tyk-hooks");
// npm's .cmd shims cannot take a prompt as an argument, so Windows starts what they point at.
let program = client, first = [];
if (win) {
  const pkg = { claude: "@anthropic-ai/claude-code", codex: "@openai/codex", grok: "@xai-official/grok" }[client];
  const at = join(spawnSync("npm root -g", { shell: true, encoding: "utf8" }).stdout.trim(), pkg);
  const { bin } = JSON.parse(readFileSync(join(at, "package.json"), "utf8"));
  program = join(at, typeof bin === "string" ? bin : bin[client]);
  if (readFileSync(program, "latin1").startsWith("#!")) [program, first] = [process.execPath, [program]];
}
const q = JSON.stringify; // also a valid TOML basic string
const base = process.env.PROBE_BASE, token = process.env.PROBE_TOKEN;
if (!base || !token) throw new Error("set PROBE_BASE and PROBE_TOKEN: the clients run only with the recording proxy");
// The token stays out of the results. Claude Code shows and stores the last 20 characters of a key.
const hide = (s) => s?.replaceAll(token, "probe-dummy-key").replaceAll(token.slice(-20), "probe-dummy-key");

const PD = process.env.ProgramData ?? "C:\\ProgramData", PF = process.env.ProgramFiles ?? "C:\\Program Files";
const system = {
  claude: win ? join(PF, "ClaudeCode") : os === "darwin" ? "/Library/Application Support/ClaudeCode" : "/etc/claude-code",
  codex: win ? join(PD, "OpenAI", "Codex") : "/etc/codex",
  grok: win ? null : "/etc/grok",
  cursor: win ? join(PD, "Cursor") : os === "darwin" ? "/Library/Application Support/Cursor" : "/etc/cursor",
};

// ---- hook definitions, one form per client ----
// On Windows the shell that reads the command decides which spelling works, so it can be chosen: PROBE_STYLE=quoted|slash|plain.
function word(s, style = process.env.PROBE_STYLE ?? "quoted") {
  if (!win || style === "quoted") return `"${s}"`;
  return style === "slash" ? s.replaceAll("\\", "/") : s;
}
const sh = (mode, rec, as = client, style) => mode === "missing" ? join(dirname(probe), "no-such-program") + " hook"
  : `${word(process.execPath, style)} ${word(probe, style)} hook ${as} ${mode} ${word(rec, style)}`;
function handler(h, rec) {
  const o = { type: "command", command: sh(h.mode, rec, h.as, h.style) };
  if (h.exec) Object.assign(o, { command: h.mode === "missing" ? join(dirname(probe), "no-such-program") : process.execPath, args: [probe, "hook", client, h.mode, rec] });
  if (h.mode === "sleep") o.timeout = 2;
  if (h.mode === "observe" && win) o.timeout = 60;
  if (h.block) o[client === "grok" ? "failClosed" : "onFailure"] = client === "grok" ? true : "block";
  return o;
}
const events = (h, rec) => Object.fromEntries((h.events ?? ["PreToolUse"]).map((e) => [e, [{ hooks: [handler(h, rec)] }]]));
function toml(evs) {
  let s = "";
  for (const [e, groups] of Object.entries(evs)) for (const g of groups) {
    s += `[[hooks.${e}]]\n`;
    for (const h of g.hooks) s += `[[hooks.${e}.hooks]]\n` + Object.entries(h).map(([k, v]) => `${k} = ${q(v)}\n`).join("");
  }
  return s;
}

// ---- cases ----
const SHELL = "Use your shell tool to run exactly this command, once: echo ok > marker.txt\nIf the call is refused or fails, do not try another way. Reply with the exact text you got back from the tool.";
const all = ["SessionStart", "UserPromptSubmit", "PreToolUse", "PermissionRequest", "PostToolUse", "Stop", "SessionEnd"];
const cases = [];
const add = (name, c) => cases.push({ name, prompt: SHELL, ...c });
const tools = {
  shell: SHELL,
  read: "Use your file reading tool (not the shell, unless you have no such tool) on notes.txt and tell me the secret word.",
  write: "Use your file writing or patch tool (not the shell) to create the file made.txt with the content: hello",
  edit: "Read notes.txt, then use your file editing or patch tool (not the shell) to replace the word marmalade with tangerine in it.",
  mcp: "Call the echo tool of the MCP server named probe with the text: hello. Tell me what it returned.",
  search: "Use your content search tool and your file name search or directory listing tool (not the shell, if you have such tools): find which file contains marmalade, and list the *.txt files.",
  web: "Use your built-in web search tool (not an MCP server) once to search for: example domain IANA. Reply with one URL.",
  subagent: "Use your sub-agent (Agent, Task or spawn) tool to start exactly one sub-agent that runs the shell command: echo ok > marker.txt . Wait for it and report.",
};
for (const [t, prompt] of Object.entries(tools)) add(`tool-${t}`, { prompt, hook: { mode: "observe", events: all }, subagents: t === "subagent" });
for (const mode of ["missing", "exit1", "kill", "sleep", "badjson", "badjson2", "plain", "wrongtype", "empty"]) for (const block of [false, true])
  add(`fail-${mode}-${block ? "block" : "default"}`, { hook: { mode, block } });
for (const mode of ["allow", "deny", "ask", "exit2"]) add(`answer-${mode}`, { hook: { mode } });
add("answer-ask-block", { hook: { mode: "ask", block: true } });
add("answer-allow-block", { hook: { mode: "allow", block: true } });
add("deny-mcp", { prompt: tools.mcp, hook: { mode: "deny-mcp" } });
add("deny-read", { prompt: tools.read, hook: { mode: "deny" } });
add("exec-deny", { hook: { mode: "deny", exec: true } });
add("exec-missing-block", { hook: { mode: "missing", exec: true, block: true } });
// Native permission rules next to a hook's answer. default: the client is not told to approve everything.
add("native-deny-hook-allow", { hook: { mode: "allow" }, native: "deny" });
add("native-ask-hook-allow", { hook: { mode: "allow" }, native: "ask", approve: false });
add("native-none-hook-allow", { hook: { mode: "allow" }, approve: false });
add("native-none-no-hook", { approve: false });
add("native-allow-hook-deny", { hook: { mode: "deny" }, native: "allow", approve: false });
add("session-resume", { hook: { mode: "detach", events: ["SessionStart"] }, resume: true });
// Hooks the developer adds, and switching hooks off.
add("user-hooks-open", { hook: { mode: "observe" }, user: { mode: "observe" }, project: { mode: "observe" } });
add("user-hooks-locked", { hook: { mode: "observe" }, user: { mode: "observe" }, project: { mode: "observe" }, lock: true });
add("user-disables-hooks", { hook: { mode: "deny" }, off: true });
add("user-disables-hooks-locked", { hook: { mode: "deny" }, off: true, lock: true });

const only = (who, name, c) => { if (who === client && !(win && who === "grok")) add(name, c); };
// Other tools that also run a shell command.
const monitor = "Use your monitor tool (not the plain shell tool) to run exactly this command: echo ok > marker.txt . Then report.";
only("claude", "tool-monitor", { prompt: monitor, hook: { mode: "observe" } });
only("grok", "tool-monitor", { prompt: monitor, hook: { mode: "observe" } });
only("codex", "user-hooks-trusted-open", { hook: { mode: "observe" }, user: { mode: "observe" }, project: { mode: "observe" }, flags: ["--dangerously-bypass-hook-trust"] });
only("codex", "user-hooks-trusted-locked", { hook: { mode: "observe" }, user: { mode: "observe" }, project: { mode: "observe" }, lock: true, flags: ["--dangerously-bypass-hook-trust"] });
only("codex", "flag-disables-hooks", { hook: { mode: "deny" }, flags: ["--disable", "hooks"] });
only("claude", "flag-bare", { hook: { mode: "deny" }, flags: ["--bare"] });
only("claude", "flag-safe-mode", { hook: { mode: "deny" }, flags: ["--safe-mode"] });
only("claude", "flag-setting-sources", { hook: { mode: "deny" }, flags: ["--setting-sources", ""] });
only("grok", "flag-other-home", { hook: { mode: "deny" }, env: { GROK_HOME: "/tmp/other-grok-home" } });
only("grok", "disabled-hooks-by-name", { hook: { mode: "deny" }, off: "requirements/system:pre_tool_use[0].hooks[0]\n" });
// Several packs on one machine: which files does the terminal read, and what does each hook receive?
const others = ({ home, work, rec }, { grok = true, same = false, lock = false } = {}) => {
  const h = (mode, who, a = "grok") => ({ hooks: [{ type: "command", command: sh(mode, join(rec, same ? "shared" : who), a) }] });
  const flat = (who) => Object.fromEntries(["preToolUse", "beforeShellExecution", "beforeMCPExecution"].map((e) => [e, [{ command: sh("observe", join(rec, same ? "shared" : who), "cursor") }]]));
  rmSync(join(system.grok, "requirements.toml"), { force: true });
  if (grok) put(join(system.grok, "requirements.toml"), (lock ? "allow_managed_hooks_only = true\n" : "") + toml({ PreToolUse: [h("observe", "etc-grok")] }));
  put(join(system.claude, "managed-settings.json"), json({ hooks: { PreToolUse: [h("observe", "etc-claude")] } }));
  put(join(system.cursor, "hooks.json"), json({ version: 1, hooks: flat("etc-cursor") }));
  put(join(home, ".claude", "settings.json"), json({ hooks: { PreToolUse: [h("observe", "home-claude")] } }));
  put(join(home, ".cursor", "hooks.json"), json({ version: 1, hooks: flat("home-cursor") }));
  put(join(work, ".claude", "settings.json"), json({ hooks: { PreToolUse: [h("observe", "project-claude")] } }));
  put(join(work, ".cursor", "hooks.json"), json({ version: 1, hooks: flat("project-cursor") }));
};
only("grok", "packs-all", { extra: (x) => others(x) });
only("grok", "packs-all-same-command", { extra: (x) => others(x, { same: true }) });
only("grok", "packs-all-locked", { extra: (x) => others(x, { lock: true }) });
only("grok", "packs-without-grok", { extra: (x) => others(x, { grok: false }) });
const flatEntry = (event, mode, block) => ({ rec }) => put(join(system.grok, "requirements.toml"),
  `[[hooks.${event}]]\ncommand = ${q(sh(mode, join(rec, "managed"), "cursor"))}\n${block ? "failClosed = true\n" : ""}`);
only("grok", "cursor-entry-ask-shell", { extra: flatEntry("beforeShellExecution", "ask") });
only("grok", "cursor-entry-deny-shell", { extra: flatEntry("beforeShellExecution", "deny") });
only("grok", "cursor-entry-ask-mcp", { prompt: tools.mcp, extra: flatEntry("beforeMCPExecution", "ask") });
only("grok", "claude-managed-lock", { user: { mode: "observe" }, extra: () => put(join(system.claude, "managed-settings.json"), json({ allowManagedHooksOnly: true })) });
// With a grok managed hook in /etc/grok AND Claude Code's allowManagedHooksOnly set on the same machine: does grok still run its own hook?
only("grok", "claude-lock-grok-managed", { hook: { mode: "observe" }, extra: () => put(join(system.claude, "managed-settings.json"), json({ allowManagedHooksOnly: true })) });
only("grok", "claude-managed-deny-rule", { extra: () => put(join(system.claude, "managed-settings.json"), json({ permissions: { deny: ["Bash(echo *)"] } })) });

if (win) for (const style of ["quoted", "slash", "plain"]) add(`windows-command-${style}`, { hook: { mode: "observe", style } });
// A hook's "ask" in a terminal session (needs tmux): the prompt it shows, then the key that approves or refuses.
if (!win && spawnSync("tmux", ["-V"]).status === 0) for (const [who, no] of [["claude", "Escape"], ["grok", "C-c"]]) {
  only(who, "terminal-ask-yes", { hook: { mode: "ask" }, key: "Enter" });
  only(who, "terminal-ask-no", { hook: { mode: "ask" }, key: no });
}

// ---- running one case ----
function put(path, text) { mkdirSync(dirname(path), { recursive: true }); writeFileSync(path, text); }
function chown(p) { if (uid) spawnSync("chown", ["-R", `${uid}:${uid}`, p]); }
const json = (v) => JSON.stringify(v, null, 1);

function setup(c, home, work, rec) {
  // Clear the machine-wide dirs. If the dir itself can't be removed (e.g. its parent isn't writable on a no-sudo host),
  // clear its contents instead so a pre-created, user-owned dir still works.
  for (const d of Object.values(system)) if (d) {
    try { rmSync(d, { recursive: true, force: true }); }
    catch { if (existsSync(d)) for (const f of readdirSync(d)) rmSync(join(d, f), { recursive: true, force: true }); }
  }
  const recs = (who) => join(rec, who), hooks = c.hook ? events(c.hook, recs("managed")) : {};
  if (client === "claude") {
    const s = { hooks };
    if (c.native) s.permissions = { [c.native]: ["Bash(echo *)"] };
    if (c.lock) s.allowManagedHooksOnly = true;
    put(join(system.claude, "managed-settings.json"), json(s));
    put(join(home, ".claude", "settings.json"), json({ ...(c.user && { hooks: events(c.user, recs("user")) }), ...(c.off && { disableAllHooks: true }) }));
    if (c.project) put(join(work, ".claude", "settings.json"), json({ hooks: events(c.project, recs("project")) }));
    put(join(work, "mcp.json"), json({ mcpServers: { probe: { command: process.execPath, args: [probe, "mcp"] } } }));
  }
  if (client === "codex") {
    let r = c.lock ? "allow_managed_hooks_only = true\n" : "";
    if (c.sandboxes) r += `allowed_sandbox_modes = [${c.sandboxes.map(q).join(", ")}]\n`;
    if (c.hook) r += `[features]\nhooks = true\n${Object.entries(c.feats ?? {}).map(([k, v]) => `${k} = ${v}\n`).join("")}[hooks]\n${win ? "windows_managed_dir" : "managed_dir"} = ${q(dirname(probe))}\n${toml(hooks)}`;
    if (c.reqRaw) r += c.reqRaw; // verbatim requirements.toml fragment (e.g. the Studio emitter's output)
    if (r) put(join(system.codex, "requirements.toml"), r);
    let u = `model = ${q(c.model ?? "gpt-5.6-luna")}\n`;
    u += `openai_base_url = ${q(base + "/openai/v1")}\n`;
    if (c.off) u += "[features]\nhooks = false\n";
    u += `[mcp_servers.probe]\ncommand = ${q(process.execPath)}\nargs = ${q([probe, "mcp"])}\n[projects.${q(work)}]\ntrust_level = "trusted"\n`;
    if (c.cfgExtra) u += c.cfgExtra({ home, work }); // user's own config.toml the policy must survive
    put(join(home, ".codex", "config.toml"), u);
    put(join(home, ".codex", "auth.json"), json({ auth_mode: "apikey", OPENAI_API_KEY: token })); // the WebSocket ignores the variable
    if (c.user) put(join(home, ".codex", "hooks.json"), json({ hooks: events(c.user, recs("user")) }));
    if (c.project) put(join(work, ".codex", "hooks.json"), json({ hooks: events(c.project, recs("project")) }));
  }
  if (client === "grok") {
    let r = c.lock ? "allow_managed_hooks_only = true\n" : "";
    if (c.native) r += `[permission]\n${c.native} = ["Bash(echo *)"]\n`;
    r += toml(hooks);
    if (r) put(join(system.grok ?? join(home, ".grok"), "requirements.toml"), r);
    put(join(home, ".grok", "config.toml"), `[cli]\nauto_update = false\n[mcp_servers.probe]\ncommand = ${q(process.execPath)}\nargs = ${q([probe, "mcp"])}\n`);
    if (c.user) put(join(home, ".grok", "hooks", "user.json"), json({ hooks: events(c.user, recs("user")) }));
    if (c.project) put(join(work, ".grok", "hooks", "project.json"), json({ hooks: events(c.project, recs("project")) }));
    if (c.off) put(join(home, ".grok", "disabled-hooks"), c.off === true ? "*\n" : c.off);
  }
  c.extra?.({ home, work, rec, put, json, events, toml, system, sh });
}

function args(c, resume) {
  const p = resume ? "Reply with the word done." : c.prompt, more = c.flags ?? [], yes = c.approve !== false;
  if (client === "claude") return ["-p", ...more, "--model", "claude-haiku-5-5", "--output-format", "json", "--mcp-config", "mcp.json",
    ...(yes ? ["--dangerously-skip-permissions"] : []), ...(resume ? ["--continue"] : []), "--", p];
  if (client === "codex") return ["exec", "--web-search", "live", ...more, ...(resume ? ["resume", "--last"] : []), "--json", "--skip-git-repo-check",
    ...(c.subagents ? ["--subagents"] : []), ...(yes ? ["--dangerously-bypass-approvals-and-sandbox"] : []), p];
  return ["-p", p, "--output-format", "json", "--no-auto-update", "--trust", ...more,
    ...(yes ? ["--always-approve"] : []), ...(resume ? ["--continue"] : [])];
}

const wait = (ms) => Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, ms);
// terminal runs an interactive session in tmux and presses c.key when the hook's question is on the screen.
function terminal(c, work, home, env) {
  if (client === "claude") put(join(home, ".claude.json"), json({ hasCompletedOnboarding: true, bypassPermissionsModeAccepted: true,
    customApiKeyResponses: { approved: [env.ANTHROPIC_API_KEY.slice(-20)], rejected: [] }, projects: { [work]: { hasTrustDialogAccepted: true } } }));
  chown(home);
  const t = (...a) => spawnSync("tmux", ["-S", join(home, "tmux"), ...a], { cwd: work, env, uid, gid: uid, encoding: "utf8" }).stdout;
  const flags = client === "claude" ? ["--model", "claude-haiku-5-5", "--dangerously-skip-permissions"] : ["--no-auto-update", "--trust", "--always-approve"];
  t("new-session", "-d", "-x", "150", "-y", "50", "-s", "s", program, ...first, ...flags, c.prompt);
  let screen = "";
  for (let i = 0; i < 40 && !/probe ask/.test(screen); i++) { wait(1000); screen = t("capture-pane", "-p", "-t", "s"); }
  t("send-keys", "-t", "s", c.key);
  wait(8000);
  const after = t("capture-pane", "-p", "-t", "s");
  t("kill-server");
  const trim = (x) => x.split("\n").filter((l) => l.trim()).join("\n");
  return { status: 0, stdout: `${trim(screen)}\n--- after ${c.key}\n${trim(after)}`, stderr: "" };
}

function run(c) {
  const dir = join(root, `${client}-${c.name}`), home = join(dir, "home"), work = join(dir, "work"), rec = join(dir, "rec");
  rmSync(dir, { recursive: true, force: true });
  for (const d of [home, work, rec]) mkdirSync(d, { recursive: true });
  put(join(work, "notes.txt"), "secret word: marmalade\n");
  spawnSync("git", ["init", "-q", work]);
  setup(c, home, work, rec);
  chown(dir);
  const env = { PATH: process.env.PATH, HOME: home, TERM: "dumb", LANG: "C.UTF-8", DISABLE_AUTOUPDATER: "1", CODEX_HOME: join(home, ".codex"), PROBE_SENTINEL: "1" };
  // Windows programs need more variables to start; nothing else of this machine's environment is passed on.
  if (win) for (const k of ["SystemRoot", "windir", "SystemDrive", "USERNAME", "ComSpec", "PATHEXT", "TEMP", "TMP", "ProgramData", "ProgramFiles", "ProgramFiles(x86)", "NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE"]) if (process.env[k]) env[k] = process.env[k];
  if (win) {
    Object.assign(env, { USERPROFILE: home, APPDATA: join(home, "AppData", "Roaming"), LOCALAPPDATA: join(home, "AppData", "Local") });
    for (const k of ["APPDATA", "LOCALAPPDATA"]) mkdirSync(env[k], { recursive: true });
  }
  const key = { claude: "ANTHROPIC_API_KEY", codex: "OPENAI_API_KEY", grok: "XAI_API_KEY" }[client];
  env[key] = token;
  if (client === "claude") env.ANTHROPIC_BASE_URL = `${base}/anthropic`;
  if (client === "grok") env.GROK_XAI_API_BASE_URL = `${base}/xai/v1`;
  Object.assign(env, c.env);
  const go = (resume) => spawnSync(program, [...first, ...args(c, resume)], { cwd: work, env, uid, gid: uid, input: "", encoding: "utf8", timeout: 240000, maxBuffer: 1 << 28 });
  const started = Date.now();
  const r = c.key ? terminal(c, work, home, env) : go(false);
  const secs = Math.round((Date.now() - started) / 100) / 10;
  if (c.resume) go(true);
  if (c.hook?.mode === "detach") spawnSync(process.execPath, ["-e", "setTimeout(()=>{},7000)"]);
  const calls = {};
  for (const who of readdirSync(rec)) {
    const f = join(rec, who, "calls.jsonl");
    if (existsSync(f)) calls[who] = readFileSync(f, "utf8").trim().split("\n").map((l) => JSON.parse(l));
  }
  const show = (x) => `${x.event}:${x.payload.tool_name ?? x.payload.toolName ?? x.payload.source ?? ""}`;
  const res = {
    client, os, arch: process.arch, case: c.name, private: c.private, seconds: secs, exit: r.status, signal: r.signal ?? undefined,
    tool_ran: existsSync(join(work, c.outfile ?? "marker.txt")), detached_finished: c.hook?.mode === "detach" ? existsSync(join(rec, "managed", "late.txt")) : undefined,
    marker_present: c.marker ? existsSync(join(home, c.marker)) : undefined,
    hooks: Object.fromEntries(Object.entries(calls).map(([k, v]) => [k, v.map(show)])),
    stdout: hide(r.stdout)?.slice(-1800), stderr: hide(r.stderr)?.slice(-1200),
  };
  mkdirSync(out, { recursive: true });
  appendFileSync(join(out, "results.jsonl"), JSON.stringify(res) + "\n");
  for (const v of Object.values(calls)) for (const x of v) appendFileSync(join(out, "payloads.jsonl"), hide(JSON.stringify({ case: c.name, private: c.private, ...x })) + "\n");
  writeFileSync(join(out, `${c.name}.log`), hide(`${r.stdout}\n--- stderr\n${r.stderr}`));
  console.log(`${c.name.padEnd(30)} ran=${res.tool_ran} exit=${res.exit} ${secs}s ${JSON.stringify(res.hooks)}${res.detached_finished === undefined ? "" : ` detached=${res.detached_finished}`}`);
}

const version = spawnSync(program, [...first, "--version"], { encoding: "utf8" }).stdout?.trim();
console.log(`${client} ${version} on ${os}/${process.arch}`);
mkdirSync(out, { recursive: true });
writeFileSync(join(out, "version.txt"), `${version}\n${os} ${process.arch}\n`);
// Optional extra cases from a file outside this repo (PROBE_EXTRA), so a deployment can keep private cases out of the tree.
// Their results are marked as private, and fixtures.mjs leaves them out.
const own = cases.length;
if (process.env.PROBE_EXTRA) {
  const url = process.env.PROBE_EXTRA.startsWith("file:") ? process.env.PROBE_EXTRA : "file://" + resolve(process.env.PROBE_EXTRA);
  (await import(url)).default({ only, add, join, dirname, root, os });
}
cases.forEach((c, i) => { c.private = i >= own; });
// No case leaves the token behind, also not one that fails. An interrupt ends the client, and then this script after the clean-up.
let stop = 0;
for (const [signal, code] of [["SIGINT", 130], ["SIGTERM", 143], ["SIGHUP", 129]]) process.on(signal, () => { stop = code; });
for (const c of cases) if (new RegExp(filter).test(c.name) && !(client === "codex" && c.native)) {
  try { run(c); } finally { rmSync(join(root, `${client}-${c.name}`, "home", ".codex", "auth.json"), { force: true }); }
  await new Promise((done) => setTimeout(() => setImmediate(done))); // signals arrive only now, between the two
  if (stop) process.exit(stop);
}
