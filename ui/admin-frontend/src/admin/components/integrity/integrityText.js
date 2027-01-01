import { formatTime } from "../coding-agents/format";

export const KINDS = { tool_definition: "Tool definition", instruction_file: "Instruction file" };

const HIDING = {
  bidi_characters: "Characters that change the order in which text is shown",
  tag_characters: "Letters that are never shown",
  hidden_characters: "Characters that are never shown",
  hidden_in_path: "The file's path hides text",
};
const FLAGS = {
  ...HIDING,
  combined_files: "Several instruction files as one text",
  possibly_cut: "May be cut by the agent",
  partial_content: "Only a part of the file",
  changed_in_session: "Changed during a session",
  changed_maybe_pasted: "Changed during a session, or pasted by the user",
  not_approved: "Not on the approved list",
};
export const COMBINED = "combined_files";

export const hides = (flags) => (flags || []).some((f) => Object.hasOwn(HIDING, f));
export const flagText = (flag) => (Object.hasOwn(FLAGS, flag) ? FLAGS[flag] : flag);

/** Why there is an alert, in a few words. */
export const reasons = (alert) => {
  const flags = alert.flags || [];
  // Once a change is sure, that it may have been a pasted text is no news.
  const out = flags.filter((f) => f !== "changed_maybe_pasted" || !flags.includes("changed_in_session")).map(flagText);
  if (alert.previous_version_id) out.unshift("Changed since it was approved");
  return out;
};

export const subjectName = (s) => {
  if (s.kind === "instruction_file") return s.display_name;
  return s.display_name || (s.display_server ? "Description of the server" : "Description of the tools");
};

export const userName = (user) => (user ? user.name || user.email || `User ${user.id}` : "");

export const sessionCount = (alert) =>
  alert.more_sessions ? `More than ${alert.sessions.toLocaleString("en-US")}` : alert.sessions.toLocaleString("en-US");

/** Whether and since when a tool is not watched, "" for one that is. */
export const notWatchedText = (watch) => {
  if (!watch || watch.watched) return "";
  return `Not watched since ${formatTime(watch.changed_at)}, by ${userName(watch.changed_by) || "an administrator"}`;
};

/** The text of an alert's version comes with the trace, which can be after the alert. */
export const NO_TEXT_YET = "If the alert is new, the text may not have arrived yet. Reload the page in a minute.";

export const NO_TEXT = {
  forbidden: "To see the text you need permission to read agent traces and their content.",
  not_captured:
    "There is no captured request with this version. Agent tracing did not capture its content, or it is no longer kept.",
  redacted_or_cut: "The captured request does not have this text in full: it was redacted or shortened when it was captured.",
};

/** Why the text of an instruction file is not compared with an earlier one. */
export const NO_COMPARISON = {
  only_changed_lines: "There is no comparison: the agent sent only the lines that changed, not the whole file.",
  no_earlier_text:
    "There is no comparison: this request has no earlier text of the file. Agents remove earlier texts when they compact a conversation, and a new session has none.",
  redacted_or_cut: "There is no comparison: the captured request was redacted or shortened, so an earlier text may be missing or not complete.",
  not_captured: "There is no comparison: the request in which the file changed was not captured, or is no longer kept.",
};

/** What a version is compared with. */
export const comparedWith = (kind, previous) => {
  if (kind !== "instruction_file") return "Compared with the approved version.";
  const pasted = previous.maybe_pasted ? " The earlier text may be one that the user pasted, and not the file." : "";
  return previous.approved
    ? `Compared with the approved version of the file at the same path, from the same session.${pasted}`
    : `Compared with an earlier text of the file from the same session. Nobody approved that text.${pasted}`;
};
export const changedInSession = (alert) =>
  (alert.flags || []).some((f) => f === "changed_in_session" || f === "changed_maybe_pasted");
