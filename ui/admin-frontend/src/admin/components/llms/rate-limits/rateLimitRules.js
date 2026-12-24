// Built-in rate limiting (TAS-50): an LLM's rate-limit rules, as the API
// takes them (PUT /llms/{id}/rate-limit-rules replaces the whole ordered
// set). Microgateways enforce them; Studio's embedded gateway does not.

import { generateSlug } from "../../wizards/quick-start/utils";

export const LIMIT_TYPES = [
  { value: "requests", label: "Requests" },
  { value: "tokens", label: "Tokens" },
  { value: "concurrent", label: "Concurrent requests" },
];

export const ACTIONS = [
  { value: "enforce", label: "Enforce (refuse with 429)" },
  { value: "log", label: "Log only (shadow breach header)" },
];

// Counter dimensions: one counter per distinct value.
export const DIMENSIONS = [
  { value: "app_id", label: "App" },
  { value: "user_id", label: "User (App owner)" },
  { value: "identity_user_id", label: "Signed-in user" },
  { value: "agent_type", label: "Agent type" },
  { value: "api_key", label: "API key" },
  { value: "global", label: "Global (one counter)" },
  { value: "llm_slug", label: "LLM" },
  { value: "model", label: "Requested model" },
];

// Match conditions: every dimension but global.
export const MATCH_KEYS = DIMENSIONS.filter((d) => d.value !== "global");

// Dimensions read from the caller's verified identity. A Microgateway that
// predates them skips a rule that uses one.
const IDENTITY_DIMENSIONS = ["identity_user_id", "agent_type"];

/** Whether an API-shaped rule counts or matches by the caller's identity. */
export const usesIdentity = (rule) =>
  [...(rule.dimensions || []), ...Object.keys(rule.match || {})].some((d) => IDENTITY_DIMENSIONS.includes(d));

/** What a rule by the caller's identity does not cover, one line per dimension used. */
export const identityNotes = (rule) => {
  const used = [...rule.dimensions, ...rule.match.map((m) => m.key)];
  const notes = [];
  if (used.includes("identity_user_id")) {
    notes.push(
      "Signed-in user: applies only to requests made for a verified Studio user (a sign-in token, a personal key, a project member's key, or a token that resolves to a user). Requests with another App key are not limited by this rule.",
    );
  }
  if (used.includes("agent_type")) {
    notes.push(
      "Agent type: applies only where the agent type is verified, by a registered agent or a sign-in token. Requests with a personal key or the key of an App that is not an agent, and agent types a client only declares in a header, are not limited by this rule.",
    );
  }
  return notes;
};

export const DEFAULT_WINDOW_SECONDS = 60;
export const MIN_WINDOW_SECONDS = 10;
export const MAX_WINDOW_SECONDS = 3600;

const labelOf = (list, value) => list.find((o) => o.value === value)?.label || value;
export const limitTypeLabel = (v) => labelOf(LIMIT_TYPES, v);
export const dimensionLabel = (v) => labelOf(DIMENSIONS, v);

const REGEX_META = "*+?()[]{}|^$";

/**
 * The model name an allowed_models pattern stands for, or null when it is a
 * real regex. allowed_models are regexes ("^gpt-4o$"), but a rule's models
 * are compared to the requested name exactly, so only a pattern that matches
 * one literal name can be offered: optionally anchored, with escaped
 * punctuation unescaped ("^gpt-4o\.1$" is "gpt-4o.1"), and no other regex
 * syntax. A bare "." counts as itself unless a quantifier follows it.
 */
export const literalModelName = (pattern) => {
  if (typeof pattern !== "string") return null;
  let p = pattern;
  if (p.startsWith("^")) p = p.slice(1);
  if (p.endsWith("$") && !p.endsWith("\\$")) p = p.slice(0, -1);
  let out = "";
  for (let i = 0; i < p.length; i += 1) {
    const c = p[i];
    if (c === "\\") {
      const next = p[i + 1];
      if (next === undefined || /[A-Za-z0-9]/.test(next)) return null; // \d, \w, ...
      out += next;
      i += 1;
    } else if (REGEX_META.includes(c)) {
      return null;
    } else if (c === "." && "*+?{".includes(p[i + 1] ?? "")) {
      return null;
    } else {
      out += c;
    }
  }
  return out || null;
};

/**
 * The models picker's suggestions: the LLM's default and selectable models,
 * and the allowed_models patterns that name one model (literalModelName).
 * Never a raw regex; any other name can still be typed.
 */
export const rateLimitModelOptions = (llm) =>
  [
    ...new Set(
      [llm?.default_model, ...(llm?.selectable_models || []), ...(llm?.allowed_models || []).map(literalModelName)].filter(Boolean),
    ),
  ];

/** An empty rule for the add form. */
export const newRule = () => ({
  name: "",
  enabled: true,
  action: "enforce",
  limit_type: "requests",
  limit_value: "",
  window_seconds: DEFAULT_WINDOW_SECONDS,
  models: [],
  match: [],
  dimensions: ["app_id"],
});

/** A stored rule in form shape: match as a list of {key, value} rows. */
export const toFormRule = (rule) => ({
  ...rule,
  models: rule.models || [],
  dimensions: rule.dimensions || [],
  match: Object.entries(rule.match || {}).map(([key, value]) => ({ key, value })),
});

/** A form rule as the API takes it (match as an object). */
export const fromFormRule = (rule) => {
  const out = {
    name: rule.name.trim(),
    enabled: rule.enabled,
    action: rule.action,
    limit_type: rule.limit_type,
    limit_value: Number(rule.limit_value),
    window_seconds: rule.limit_type === "concurrent" ? 0 : Number(rule.window_seconds),
    models: rule.models,
    dimensions: rule.dimensions,
    match: Object.fromEntries(rule.match.map(({ key, value }) => [key, value.trim()])),
  };
  if (rule.id) out.id = rule.id;
  return out;
};

/** The rule set as PUT takes it: the server keeps ids, positions and counters. */
export const toPayload = (rules) =>
  rules.map(({ id, name, enabled, action, limit_type, limit_value, window_seconds, models, match, dimensions }) => ({
    ...(id ? { id } : {}),
    name,
    enabled,
    action,
    limit_type,
    limit_value,
    window_seconds,
    models: models || [],
    match: match || {},
    dimensions: dimensions || [],
  }));

/**
 * Checks a form rule the way the API does (pkg/ratelimit Rule.Validate);
 * returns {field: message}, empty when valid.
 */
export const validateRule = (rule) => {
  const errors = {};
  if (!rule.name.trim()) errors.name = "Name is required";
  const value = Number(rule.limit_value);
  if (rule.limit_value === "" || !Number.isInteger(value) || value <= 0) {
    errors.limit_value = "Limit must be a whole number above 0";
  }
  if (rule.limit_type !== "concurrent") {
    const w = Number(rule.window_seconds);
    if (!Number.isInteger(w) || w < MIN_WINDOW_SECONDS || w > MAX_WINDOW_SECONDS) {
      errors.window_seconds = `Window must be between ${MIN_WINDOW_SECONDS} and ${MAX_WINDOW_SECONDS} seconds`;
    }
  }
  const keys = rule.match.map((m) => m.key);
  if (rule.match.some((m) => !m.key || !m.value.trim())) {
    errors.match = "Each condition needs a dimension and a value";
  } else if (new Set(keys).size !== keys.length) {
    errors.match = "Each dimension can be matched once";
  }
  if (rule.dimensions.length === 0 && rule.match.length === 0) {
    errors.dimensions = "Choose at least one dimension or add a match condition";
  }
  return errors;
};

/**
 * The dimensions after ticking or unticking dim. Global (one counter) is
 * exclusive in the form: ticking it clears the others, and ticking another
 * clears it. The API still accepts a mix (rate-limiter plugin 1.2.x rules).
 */
export const toggleDimension = (dimensions, dim) => {
  if (dimensions.includes(dim)) return dimensions.filter((d) => d !== dim);
  if (dim === "global") return ["global"];
  return [...dimensions.filter((d) => d !== "global"), dim];
};

/**
 * The LLM's slug as the gateway computes it (gosimple/slug), or null when the
 * name has characters that library maps differently (non-ASCII, "_", "&",
 * "@", quotes), so no warning is guessed from it.
 */
export const llmSlug = (name) => (name && /^[A-Za-z0-9 .,:;()/+-]+$/.test(name) ? generateSlug(name) || null : null);

/**
 * Warnings (not errors) for a form rule that can never apply or that grows
 * without bound: llm is { name, hasAllowedModels }.
 */
export const ruleWarnings = (rule, llm = {}) => {
  const warnings = [];
  const match = Object.fromEntries(rule.match.filter((m) => m.key).map((m) => [m.key, m.value.trim()]));
  const slug = llmSlug(llm.name);
  if (match.llm_slug && slug && match.llm_slug !== slug) {
    warnings.push(`The LLM condition "${match.llm_slug}" never holds: this LLM's slug is "${slug}", so the rule never applies.`);
  }
  if (match.model && rule.models.length > 0 && !rule.models.includes(match.model)) {
    warnings.push(`The model condition "${match.model}" is not in Models, so the rule never applies.`);
  }
  if (rule.dimensions.includes("model") && rule.models.length === 0 && llm.hasAllowedModels === false) {
    warnings.push(
      "This LLM has no allowed models, so callers can name any model and each name gets its own counter. Add allowed models to the LLM, or list the models here.",
    );
  }
  return warnings;
};

/** One line describing a rule's limit, for the list. */
export const describeLimit = (rule) => {
  const unit = rule.limit_type === "tokens" ? "tokens" : rule.limit_type === "concurrent" ? "in flight" : "requests";
  const per = rule.limit_type === "concurrent" ? "" : ` per ${rule.window_seconds} s`;
  const by = (rule.dimensions || []).length ? ` by ${rule.dimensions.map(dimensionLabel).join(", ")}` : "";
  return `${rule.limit_value} ${unit}${per}${by}`;
};

/** Moves the item at from to to in a copy of list. */
export const move = (list, from, to) => {
  const out = [...list];
  const [item] = out.splice(from, 1);
  out.splice(to, 0, item);
  return out;
};
