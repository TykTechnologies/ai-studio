// Turns the raw results of run.mjs into the fixtures of this folder:
//   node fixtures.mjs <PROBE_OUT folder> <testdata/agent_hooks>
// Cases of a PROBE_EXTRA file are private and are left out.
// payloads.jsonl keeps one payload per event, tool and mode of the tool-* cases; results.jsonl one line per case.
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostname } from "node:os";

const [from, to] = process.argv.slice(2);
const names = { claude: "claude-code", codex: "codex-cli", grok: "grok-cli" };
const lines = (f) => readFileSync(f, "utf8").trim().split("\n").map((l) => JSON.parse(l)).filter((r) => {
  if (typeof r.private !== "boolean") throw new Error(`${f}: a record does not say whether its case is private; record again`);
  return !r.private;
});
// The run folder of a case becomes a developer's machine; ids are random and are numbered, so that equal ids stay equal.
const ids = new Map();
// The shell prompt in a tty capture can show the real host name; strip it and any user@host prompt.
const host = hostname();
// The text is the inside of JSON: a rule must not start within an escape (\n, \u0041), or the line is no longer JSON.
// That also holds for JSON in a string of JSON.
const cleanText = (s) => s
  .replaceAll(host || "\0", "host")
  .replace(/probe-[0-9a-f]{32}/g, "probe-dummy-key") // the proxy's token, also in a byte array
  .replace(/\b([a-z_][a-z0-9_-]*)@[A-Za-z0-9][A-Za-z0-9.-]*:/g, "$1@host:")
  .replace(/(?<!\\(?=[bfnrtu])|\\u[0-9a-f]{0,3}(?=[0-9a-f]))[\w.+-]+@[\w-]+(\.[\w-]+)*\.[a-z]{2,}\b/gi, "user@example.com")
  .replace(/(\/srv|\/home\/[^\/"\s]+|\/Users\/Shared|C:\\{1,4}|C:\/)\/?tyk-hooks(\/|\\{1,4})(claude|codex|grok)-[a-z0-9-]+/gi, "/probe")
  .replace(/-(srv|home-[a-z0-9_-]+?|Users-Shared|C-)-tyk-hooks-[a-z0-9-]+-work/g, "-probe-work")
  .replace(/%2F(?:srv|home%2F[^%"\s]+)%2Ftyk-hooks%2F[a-z0-9-]+%2F/g, "%2Fprobe%2F")
  // Any other home folder, such as the one Node is installed in on a rented machine.
  .replace(/(?<!\/probe)((?:\\{1,4}|\/|%2F)(?:home|Users)(?:\\{1,4}|\/|%2F))(?!Shared\b|\.)[^\\\/"'\s%:,;()[\]{}<>]+/gi, "$1user")
  .replace(/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/g, (id) => {
    if (!ids.has(id)) ids.set(id, `00000000-0000-4000-8000-${String(ids.size + 1).padStart(12, "0")}`);
    return ids.get(id);
  });
// grok returns some tool output as a JSON array of bytes, which is cleaned as the text that it is. An array of numbers
// that is not valid UTF-8 text stays as it is.
const clean = (s) => cleanText(s).replace(/\[\d{1,3}(?:,\d{1,3})+\]/g, (a) => {
  const text = Buffer.from(a.slice(1, -1).split(",").map(Number)).toString("utf8");
  return JSON.stringify([...Buffer.from(text)]) === a ? JSON.stringify([...Buffer.from(cleanText(text))]) : a;
});
// Stops when a rule above broke a line.
function jsonLines(file, out) {
  out.forEach((l) => JSON.parse(l));
  writeFileSync(file, out.join("\n") + "\n");
}
// What the client said about the call: the end of its own report, without usage and ids.
function said(r) {
  const out = [];
  for (const m of (r.stdout ?? "").matchAll(/"(?:result|text|aggregated_output)":\s*("(?:[^"\\]|\\.)*")/g)) out.push(JSON.parse(m[1]));
  const err = (r.stderr ?? "").split("\n").filter((l) => l && !/^Reading additional input/.test(l)).map((l) => l.replace(/^\d{4}-\S+Z\s+/, ""));
  return clean([...out.filter(Boolean).slice(-2), ...err].join("\n")).slice(0, 700);
}
// Web search results are third-party page text; a public fixture keeps only the length, not the text (same as the harness fixtures).
const resultFields = ["tool_response", "toolResult", "tool_result", "result", "toolResponse"];
function stripWebResults(c, payload) {
  if (!/^tool-web/.test(c)) return payload;
  const p = { ...payload };
  for (const f of resultFields) if (f in p) p[f] = `<web search result omitted, ${JSON.stringify(p[f]).length} chars>`;
  return p;
}
for (const [client, name] of Object.entries(names)) {
  const dir = join(from, client);
  if (!existsSync(dir)) continue;
  const [version, machine] = readFileSync(join(dir, "version.txt"), "utf8").trim().split("\n");
  const target = join(to, `${name}-${version.match(/\d+\.\d+\.\d+/)[0]}`, machine.replace(" ", "-"));
  mkdirSync(target, { recursive: true });
  const seen = new Set(), payloads = [];
  for (const { case: c, event, payload, env, parents } of lines(join(dir, "payloads.jsonl"))) {
    // One payload per event, tool, MCP server and model over all cases: the first in file order. That also drops the second
    // PreToolUse that Claude Code fires for one tool_use_id (~40 ms apart, it adds max_results).
    // Consumers of the live hook must dedup by tool_use_id themselves (see README).
    const key = [event, payload.tool_name ?? payload.source, c.startsWith("cursor-entry"), payload.mcp_server_name, payload.model].join();
    if (!/^(tool-|session-|cursor-entry)/.test(c) || seen.has(key)) continue;
    seen.add(key);
    payloads.push(clean(JSON.stringify({ case: c, event, payload: stripWebResults(c, payload), env: env.filter((e) => !/^(CODEX_HOME|GROK_XAI)/.test(e)), parents })));
  }
  jsonLines(join(target, "payloads.jsonl"), payloads);
  // A case may appear more than once when it was re-recorded; keep the last line for each, in first-seen order.
  const byCase = new Map();
  for (const r of lines(join(dir, "results.jsonl"))) byCase.set(r.case, r);
  jsonLines(join(target, "results.jsonl"), [...byCase.values()].map((r) => clean(JSON.stringify({
    case: r.case, tool_ran: r.tool_ran, hooks: r.hooks, detached_finished: r.detached_finished,
    marker_present: r.marker_present, exit: r.exit, seconds: r.seconds, said: said(r) }))));
  console.log(target, payloads.length, "payloads");
}
