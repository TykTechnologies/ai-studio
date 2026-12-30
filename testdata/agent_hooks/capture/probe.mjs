// The probe the clients run (bead midsommar-clean-p9x9.44). Needs only Node.
//   node probe.mjs hook <client> <mode> <record dir>   a hook: records its input, then answers by mode
//   node probe.mjs mcp                                 a stdio MCP server with the tools echo and add
import { execFileSync, spawn } from "node:child_process";
import { appendFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { createInterface } from "node:readline";

const [kind, client, mode, dir] = process.argv.slice(2);
if (kind === "mcp") mcp();
else if (kind === "late") setTimeout(() => writeFileSync(client, "detached process finished\n"), 4000);
else hook();

// parents lists the command lines from the client down to this process. It stops at run.mjs: its arguments and those of
// the scripts above it can name private cases and hold the proxy's token.
function parents() {
  const out = [];
  try {
    if (process.platform === "win32") {
      if (mode !== "observe") return out; // slow: PowerShell has to start
      const ps = "$i=" + process.ppid + "; while($i -and $n++ -lt 6){$p=Get-CimInstance Win32_Process -Filter \"ProcessId=$i\"; if(!$p){break}; $p.CommandLine; $i=$p.ParentProcessId}";
      const up = execFileSync("powershell.exe", ["-NoProfile", "-Command", ps], { encoding: "utf8" }).split(/\r?\n/).filter(Boolean);
      const end = up.findIndex(isRunner);
      return (end < 0 ? up : up.slice(0, end)).map(short).reverse();
    }
    for (let pid = process.ppid; pid > 1 && out.length < 6; ) {
      const [, ppid, command] = execFileSync("ps", ["-o", "ppid=,command=", "-p", String(pid)], { encoding: "utf8" }).match(/^\s*(\d+)\s+(.*)/);
      if (isRunner(command)) break;
      out.unshift(short(command));
      pid = Number(ppid);
    }
  } catch {}
  return out;
}
function isRunner(s) { return /\brun\.mjs\b/.test(s); }
function short(s) { return s.slice(0, 200); }

function hook() {
  const raw = readFileSync(0, "utf8");
  let payload;
  try { payload = JSON.parse(raw); } catch { payload = { unparsed: raw }; }
  // Names only: some values are session tokens.
  const env = Object.keys(process.env).filter((k) => /^(CLAUDE|CODEX|GROK|CURSOR)_/.test(k)).sort();
  mkdirSync(dir, { recursive: true });
  const event = payload.hook_event_name ?? "unknown";
  const rec = { t: Date.now(), client, mode, event, payload, env, parents: event === "PreToolUse" ? parents() : undefined, cwd: process.cwd() };
  appendFileSync(join(dir, "calls.jsonl"), JSON.stringify(rec) + "\n");
  // Other events only record, so that a mode is about the pre-tool event alone.
  if (mode === "detach" && event === "SessionStart") {
    spawn(process.execPath, [process.argv[1], "late", join(dir, "late.txt")], { detached: true, stdio: "ignore", windowsHide: true }).unref();
    return;
  }
  const cursor = client === "cursor";
  const pre = /^(PreToolUse|preToolUse|before(Shell|MCP)Execution|beforeReadFile)$/.test(event);
  if (!pre) return;
  const say = (decision) => process.stdout.write(JSON.stringify(cursor
    ? { permission: decision, user_message: `probe ${decision}`, agent_message: `probe ${decision}` }
    : { hookSpecificOutput: { hookEventName: "PreToolUse", permissionDecision: decision, permissionDecisionReason: `probe ${decision}` } }));
  switch (mode) {
    case "deny-mcp": return /probe/.test(payload.tool_name) ? say("deny") : undefined;
    case "allow": case "deny": case "ask": return say(mode);
    case "exit2": process.stderr.write("probe exit 2\n"); process.exitCode = 2; return;
    case "exit1": process.stderr.write("probe exit 1\n"); process.exitCode = 1; return;
    case "kill": return process.kill(process.pid, "SIGKILL");
    case "sleep": return void setTimeout(() => {}, 30000);
    case "badjson": return void process.stdout.write('{"hookSpecificOutput": {"permissionDecision": ');
    case "badjson2": return void process.stdout.write('{not json}\n');
    case "plain": return void process.stdout.write("not json at all\n");
    case "wrongtype": return void process.stdout.write('{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"perhaps"}}');
  }
}

function mcp() {
  const send = (id, result) => process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id, result }) + "\n");
  createInterface({ input: process.stdin }).on("line", (line) => {
    const m = JSON.parse(line);
    if (m.id === undefined) return;
    if (m.method === "initialize") return send(m.id, { protocolVersion: m.params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name: "probe", version: "1" } });
    if (m.method === "tools/list") return send(m.id, { tools: [{ name: "echo", description: "Returns the text it is given.", inputSchema: { type: "object", properties: { text: { type: "string" } }, required: ["text"] } }] });
    if (m.method === "tools/call") return send(m.id, { content: [{ type: "text", text: `echo: ${m.params.arguments?.text}` }] });
    send(m.id, {});
  });
}
