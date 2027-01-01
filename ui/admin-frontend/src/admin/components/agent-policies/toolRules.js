// What the editor knows of tool rules (tool_rules in policy_v1.schema.json).
// AI Studio checks them; this only says early what it will refuse, and warns
// of rules that do less or more than they seem to.

export const OUTCOMES = [
  ["deny", "Deny"],
  ["ask", "Ask the user"],
  ["allow", "Allow without asking"],
];

export const MODES = [
  ["log_only", "Log only"],
  ["enforce", "Enforce"],
];

// A rule starts in log-only mode, so that its decisions can be looked at first.
export const NEW_RULE = { id: "", rule: "", outcome: "deny", mode: "log_only" };

export const MAX_ID = 64;
export const MAX_REASON = 1024;
export const ID_PATTERN = /^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$/;

/** Why AI Studio would refuse the ID of rules[i], "" if it would not. */
export const idProblem = (rules, i) => {
  const { id } = rules[i];
  if (id === "") return "Needed. It names the rule in the decision log.";
  if (id.length > MAX_ID) return `At most ${MAX_ID} characters.`;
  if (!ID_PATTERN.test(id)) return "Letters, digits, dots, - and _, with a letter or digit at both ends.";
  return rules.findIndex((r) => r.id === id) < i ? "Another rule has this ID." : "";
};

/** Only an enforced deny can block while a call cannot be checked. */
export const canBlockUnchecked = (rule) => rule.outcome === "deny" && (rule.mode ?? "enforce") === "enforce";

const slug = (text) =>
  text
    .replace(/[^A-Za-z0-9]+/g, "-")
    .replace(/^-|-$/g, "")
    .toLowerCase();

/** An ID for a rule that is not in taken. */
export const suggestId = (rule, taken) => {
  const base = slug(rule.replace(/^shell:/, "")).slice(0, MAX_ID - 4).replace(/-$/, "") || slug(rule);
  let id = base;
  for (let n = 2; id !== "" && taken.includes(id); n += 1) id = `${base}-${n}`;
  return id;
};

/**
 * rules with rules[i] changed. Its ID follows the rule until someone edits the
 * ID, unless it is fixed.
 */
export const changeRule = (rules, i, change, fixed) => {
  const old = rules[i];
  const next = { ...old, ...change };
  const others = rules.filter((_, j) => j !== i).map((r) => r.id);
  if (!fixed && change.rule !== undefined && (old.id === "" || old.id === suggestId(old.rule, others))) {
    next.id = suggestId(next.rule, others);
  }
  if (!next.reason) delete next.reason;
  if (!next.on_unavailable || !canBlockUnchecked(next)) delete next.on_unavailable;
  return rules.map((r, j) => (j === i ? next : r));
};

// These run another command in a way that the check never follows, so with a
// wildcard an allow has no effect (alwaysRun and more in
// pkg/agentpolicy/toolrule). sudo is not one of them: it is followed.
const RUNS_OTHERS =
  /^(ssh|su|xargs|watch|screen|tmux|parallel|script|chroot|nsenter|wsl|bunx|(npm|pnpm) exec|(docker|podman|nerdctl)( compose)? (exec|run)|kubectl exec)( |\*|$)/;

/** What the author of a rule should know: a text of a sentence or two, and the rule it suggests, if any. */
export const ruleHints = ({ rule, outcome }) => {
  const [, kind, pattern] = /^(shell|read):(.*)$/s.exec(rule) || [];
  if (outcome === "allow") {
    return kind === "shell" && pattern.includes("*") && RUNS_OTHERS.test(pattern)
      ? [
          { text: "This command runs other commands, which the check cannot follow. With a wildcard the rule does not allow it: the agent asks as usual. Only a rule for the exact command allows it." },
        ]
      : [];
  }
  if (kind === "read") {
    return [{ text: "This covers the agent's file tools, not a shell command that reads the file, such as cat. Add a shell rule for those. Codex reads almost all files with shell commands, so there this rule covers hardly anything: also deny reading them in the Permissions section." }];
  }
  // An option right after other words, at the end of the pattern.
  const [, before, option] = (kind === "shell" && /^([^*]*[^*\s]) (--?[A-Za-z][\w-]*)( ?\*)?$/.exec(pattern)) || [];
  if (!option) return [];
  const misses = `This misses ${option} after other words, such as ${before} … ${option}.`;
  // *-f* would also match the name my-feature. With the space it does not match
  // the option right after the command, so that needs both rules.
  return option.startsWith("--")
    ? [{ text: `${misses} To cover it anywhere, use:`, suggested: `shell:${before} *${option}*` }]
    : [{ text: `${misses} To cover it there too, add a second rule:`, suggested: `shell:${before} * ${option}*` }];
};

/** What blocking unchecked calls costs. */
export const uncheckedWarning = ({ rule }) =>
  (rule.startsWith("shell:")
    ? "This also blocks commands that can't be fully checked, such as those that contain code. That is a large share of ordinary commands, and most of them on Windows."
    : rule.startsWith("read:")
      ? "This also blocks every search in a folder with the agent's own search tool, because the call doesn't say which files it reads. A search in one named file is checked."
      : "This also blocks ordinary calls that can't be fully checked.") +
  ' Run the rule in log only first, and look at its "not fully checked" entries in the decision log.';
