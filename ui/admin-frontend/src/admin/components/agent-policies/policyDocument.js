// The policy document (pkg/agentpolicy/policy_v1.schema.json) as the editor
// handles it. AI Studio checks it; nothing here decides if it is valid.

import { MODES, OUTCOMES } from "./toolRules";

export const isObject = (v) => typeof v === "object" && v !== null && !Array.isArray(v);

export const format = (doc) => JSON.stringify(doc, null, 2);

export const NEW_POLICY = format({ schema_version: 1 });

/** { doc } or { error } of the text in the editor. */
export const parse = (text) => {
  try {
    return { doc: JSON.parse(text) };
  } catch (err) {
    return { error: err.message };
  }
};

/** The value at path, and whether the way there has nothing but objects. */
export const lookup = (doc, path) => {
  let value = doc;
  for (const key of path) {
    if (value === undefined) return { reachable: true, value };
    if (!isObject(value)) return { reachable: false };
    value = value[key];
  }
  return { reachable: true, value };
};

/**
 * A copy of doc with value at path, and everything else as it was. Without a
 * value the key goes, and so do the objects below the section that it leaves
 * empty.
 */
export const setIn = (doc, path, value) => {
  const [key, ...rest] = path;
  const next = rest.length > 0 ? setIn(doc?.[key] ?? {}, rest, value) : value;
  const { [key]: old, ...others } = doc || {};
  if (next === undefined || (rest.length > 0 && value === undefined && Object.keys(next).length === 0)) return others;
  return { ...doc, [key]: next };
};

/** Keys of value that paths, the fields of a form, do not lead to. */
export const unknownKeys = (value, paths, at = []) => {
  if (!isObject(value)) return [];
  return Object.keys(value).flatMap((key) => {
    const below = paths.filter((p) => p[0] === key).map((p) => p.slice(1));
    const here = [...at, key];
    if (below.length === 0) return [here.join(".")];
    return below.some((p) => p.length === 0) ? [] : unknownKeys(value[key], below, here);
  });
};

/** The entries of a text field with one per line. */
export const toLines = (text) =>
  text
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean);

const isText = (v) => typeof v === "string";
const isLine = (v) => isText(v) && !v.includes("\n");
const isLines = (v) => Array.isArray(v) && v.every((line) => isText(line) && toLines(line)[0] === line);
const hasOnly = (v, keys) => isObject(v) && Object.keys(v).every((k) => keys.includes(k));

export const SERVER_KINDS = ["name", "url", "command"];
const isServerValue = (v, kind) => (kind === "command" ? isLines(v.command) : isLine(v[kind]));

/** The key of an MCP server that says which one it is: the first of kinds. */
export const serverKind = (server, kinds) => kinds.find((k) => server[k] !== undefined);

// Whether a field of the form can show a value. If not, the value can only be
// edited as JSON.
const FITS = {
  text: isLine,
  lines: isLines,
  switch: (v) => typeof v === "boolean",
  select: (v, field) => field.options.some(([option]) => option === v),
  servers: (v, field) =>
    Array.isArray(v) &&
    v.every((s) => {
      if (!hasOnly(s, SERVER_KINDS)) return false;
      const { name, ...rest } = s;
      const pair = field.named && name !== undefined && Object.keys(rest).length === 1;
      return pair ? isLine(name) && isServerValue(s, Object.keys(rest)[0]) : Object.keys(s).length === 1 && isServerValue(s, Object.keys(s)[0]);
    }),
  required: (v) =>
    Array.isArray(v) &&
    v.every(
      (s) =>
        hasOnly(s, SERVER_KINDS) && Object.keys(s).length === 2 && isLine(s.name) && isServerValue(s, serverKind(s, ["url", "command"]))
    ),
  hooks: (v, field) =>
    Array.isArray(v) &&
    v.every(
      (h) =>
        hasOnly(h, ["event", "command", "timeout_seconds"]) &&
        field.events.some(([event]) => event === h.event) &&
        isText(h.command) &&
        (h.timeout_seconds === undefined || Number.isInteger(h.timeout_seconds))
    ),
  rules: (v, field) =>
    Array.isArray(v) &&
    v.every(
      (r) =>
        hasOnly(r, ["id", "rule", "outcome", "reason", "mode", "on_unavailable"]) &&
        isLine(r.id) &&
        isLine(r.rule) &&
        field.outcomes.some(([outcome]) => outcome === r.outcome) &&
        (r.reason === undefined || isText(r.reason)) &&
        (r.mode === undefined || field.modes.some(([mode]) => mode === r.mode)) &&
        [undefined, "allow", "deny"].includes(r.on_unavailable)
    ),
};

export const fits = (field, section) => {
  const { reachable, value } = lookup(section, field.path);
  return reachable && (value === undefined || FITS[field.kind](value, field));
};

/** Whether the form can show a section at all. */
export const sectionFits = (section) =>
  section === undefined || (isObject(section) && [undefined, "default", "lock"].includes(section.enforcement));

const RULES = "One rule per line, such as shell:git push *, read:**/.env, write:~/.ssh/** or mcp:jira/*.";

// The sections of the form. start is what a section has when it is added.
export const SECTIONS = [
  {
    key: "gateway",
    title: "Gateway",
    description: "Where the agent sends its model requests. Locked, it may use no other provider.",
    start: { base_urls: {} },
    fields: [
      { path: ["base_urls", "anthropic"], kind: "text", label: "Base URL for the Anthropic format" },
      { path: ["base_urls", "openai"], kind: "text", label: "Base URL for the OpenAI format" },
      { path: ["base_urls", "openai_responses"], kind: "text", label: "Base URL for the OpenAI Responses format" },
      {
        path: ["base_urls", "google_ai"],
        kind: "text",
        label: "Base URL for the Google AI format",
        help: "For Gemini CLI, which reads it only from an environment variable, so users can always change it.",
      },
      {
        path: ["internal_networks"],
        kind: "lines",
        label: "Internal networks",
        help: "IPv4 blocks outside the private ranges in which the agent may accept the gateway's address. One per line.",
      },
    ],
  },
  {
    key: "credential",
    title: "Sign-in to the gateway",
    start: { mode: "gateway_login" },
    communityStart: { mode: "static" },
    fields: [
      {
        path: ["mode"],
        kind: "select",
        label: "How the agent signs in",
        enterprise: ["gateway_login", "helper", "oauth"],
        options: [
          ["gateway_login", "Its built-in gateway login"],
          ["helper", "A helper command (tyk-ai token)"],
          ["oauth", "Its built-in OAuth login"],
          ["static", "A key that the user sets"],
        ],
      },
    ],
  },
  {
    key: "models",
    title: "Models",
    start: {},
    fields: [
      {
        path: ["allow"],
        kind: "lines",
        label: "Allowed models",
        help: "The only models offered, one per line. Empty: every model that the gateway offers.",
      },
      { path: ["deny"], kind: "lines", label: "Denied models", help: "One per line." },
      { path: ["default"], kind: "text", label: "Default model" },
    ],
  },
  {
    key: "mcp",
    title: "MCP servers",
    start: {},
    fields: [
      {
        path: ["mode"],
        kind: "select",
        label: "What the allowed and denied servers do",
        initial: "enforce",
        help:
          "Only recorded, the lists block nothing. The hook of tyk-ai then records each call to a server that would not have been allowed. " +
          "It sees only the name of a server: if a decision depends on a URL or a command, it records the call as not evaluable. " +
          "The servers set up for every user are not affected.",
        options: [
          ["enforce", "Enforced"],
          ["log_only", "Only recorded, nothing is blocked"],
        ],
      },
      { path: ["allow"], kind: "servers", named: true, label: "Allowed servers", only: "Users may only add the servers listed here" },
      { path: ["deny"], kind: "servers", label: "Denied servers" },
      { path: ["required"], kind: "required", label: "Servers set up for every user" },
    ],
  },
  {
    key: "permissions",
    title: "Permissions",
    description: "Deny wins over ask, and ask over allow.",
    start: {},
    fields: [
      { path: ["allow"], kind: "lines", label: "Allow", help: RULES },
      { path: ["ask"], kind: "lines", label: "Ask", help: RULES },
      { path: ["deny"], kind: "lines", label: "Deny", help: RULES },
    ],
  },
  {
    key: "tool_rules",
    title: "Tool rules",
    description:
      "Rules that AI Studio's own hook checks before the agent uses a tool, and records. Deny wins over ask, and ask over allow. A call that no rule matches is left to the agent's own permissions. Each developer has to sign in once with tyk-ai login: before that, the rules of the installed machine pack apply, without later changes.",
    enterprise: true,
    start: { rules: [] },
    // Shown while the section is in use.
    notice: (doc) =>
      doc.sandbox?.enforcement === "lock"
        ? undefined
        : "For Codex, also lock the Sandbox section. Tool rules for Codex rely on it.",
    fields: [{ path: ["rules"], kind: "rules", label: "Tool rules", outcomes: OUTCOMES, modes: MODES }],
  },
  {
    key: "hooks",
    title: "Hooks",
    description: "Commands that the agent runs on its events. Locked, only these hooks run.",
    start: { commands: [] },
    fields: [
      {
        path: ["commands"],
        kind: "hooks",
        label: "Hooks",
        events: [
          ["session_start", "Session start"],
          ["session_end", "Session end"],
          ["user_prompt", "User prompt"],
          ["pre_tool_use", "Before a tool is used"],
          ["post_tool_use", "After a tool is used"],
          ["stop", "Stop"],
        ],
      },
    ],
  },
  {
    key: "client_version",
    title: "Agent version",
    description: "Versions of the agent that may be used, both ends included.",
    start: {},
    fields: [
      { path: ["min"], kind: "text", label: "Oldest version", help: "Such as 2.1.0" },
      { path: ["max"], kind: "text", label: "Newest version" },
    ],
  },
  {
    key: "telemetry",
    title: "Telemetry",
    description: "OpenTelemetry export by the agent itself.",
    start: { enabled: true },
    fields: [
      { path: ["enabled"], kind: "switch", label: "Export telemetry" },
      { path: ["endpoint"], kind: "text", label: "Endpoint" },
      { path: ["log_prompts"], kind: "switch", label: "Include what the user types" },
    ],
  },
  {
    key: "sandbox",
    title: "Sandbox",
    description: "What the commands that the agent runs may write. Locked, it is the least strict mode the user may choose.",
    start: { mode: "workspace_write" },
    fields: [
      {
        path: ["mode"],
        kind: "select",
        label: "Mode",
        options: [
          ["read_only", "Read only"],
          ["workspace_write", "Write in the workspace"],
          ["off", "Off"],
        ],
      },
      {
        path: ["network", "allow"],
        kind: "lines",
        label: "Allowed hosts",
        only: "Commands may only reach the hosts listed here",
        help: "One per line. *.example.com stands for its subdomains.",
      },
      { path: ["network", "deny"], kind: "lines", label: "Denied hosts", help: "One per line." },
    ],
  },
  {
    key: "headers",
    title: "Request headers",
    description: "Extra headers on the agent's requests to the gateway.",
    start: {},
    fields: [
      { path: ["hints"], kind: "switch", label: "The agent's own hint headers" },
      { path: ["project"], kind: "switch", label: "The project (X-Tyk-Project)" },
      { path: ["agent_type"], kind: "switch", label: "The agent type" },
    ],
  },
];
