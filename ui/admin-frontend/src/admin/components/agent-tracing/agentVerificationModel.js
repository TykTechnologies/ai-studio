import { typeVerification } from "../coding-agents/governanceFacts";
import { attrsOf } from "./spanModel";

// Agents that tracing names after the coding tool, by the agent type they stand
// for. Any other name is the client's own word, whatever the type of its calls.
const TOOL_TYPES = new Map([
  ["claude_code", "claude_code"],
  ["codex_cli", "codex"],
  ["opencode", "opencode"],
]);

// Whether the type a tool's name stands for was verified on all of the calls.
const typeVerified = (type, calls) =>
  typeVerification(
    calls.map((s) => {
      const attrs = attrsOf(s);
      return attrs["tyk.identity.agent_type.id"] === type ? attrs["tyk.identity.agent_type.source"] || "" : "";
    }),
  ) === "verified";

const isCall = (s) => s.kind === "llm_inference";

/** Whether an agent name is one that tracing gives, so that its type can be verified. */
export const isToolName = (name) => TOOL_TYPES.has(name);

/**
 * How each declared agent is marked, by id: "verified" when its name is its
 * agent type, and that type was verified on all its calls and those of its
 * sub-agents. That is the rule of a coding session, whose calls these are, so
 * the two agree. Otherwise "declared". Only model calls count, as there: a tool
 * step made with another credential changes nothing.
 *
 * Without all spans (complete is false) a tool is "partly" at most. One without
 * a call to go by, as in an unsampled session, is "unknown".
 */
export const agentVerifications = (agents = [], spans = [], complete = true) => {
  const parents = new Map(agents.map((a) => [a.id, a.parent_agent_id]));
  const calls = new Map(agents.map((a) => [a.id, []]));
  for (const s of spans) {
    if (!isCall(s)) continue;
    const seen = new Set();
    for (let id = s.agent_id; calls.has(id) && !seen.has(id); id = parents.get(id)) {
      seen.add(id);
      calls.get(id).push(s);
    }
  }
  const verification = (a) => {
    // Below another agent, the name is one the client gave.
    const type = a.parent_agent_id ? undefined : TOOL_TYPES.get(a.name);
    if (!type) return "declared";
    const own = calls.get(a.id);
    if (own.length === 0) return "unknown";
    if (!typeVerified(type, own)) return "declared";
    return complete ? "verified" : "partly";
  };
  return new Map(agents.filter((a) => a.declared).map((a) => [a.id, verification(a)]));
};

/**
 * The mark of a timeline lane with the name of an agent (verification is the
 * agent's). The first lane also holds the calls of no known agent, which anyone
 * with a credential of the App can add: it is not verified unless they are too.
 */
export const laneVerification = (name, verification, laneSpans) => {
  const calls = laneSpans.filter(isCall);
  return calls.length === 0 || typeVerified(TOOL_TYPES.get(name), calls) ? verification : "declared";
};
