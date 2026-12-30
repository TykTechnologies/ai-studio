import { agentTypeName } from "../coding-agents/format";

/** The message for a version that was just put in force. */
export const inForceMessage = (version, catalog) => {
  const refused = (version.agents || []).filter((a) => a.refused);
  return {
    severity: refused.length > 0 ? "warning" : "success",
    lines: [
      `Version ${version.version} is now the current version.`,
      ...(version.ended_rollout ? [`The rollout of version ${version.ended_rollout.version} has ended.`] : []),
      ...(version.note ? [version.note] : []),
      ...refused.map((a) => `${agentTypeName(a.agent_type, catalog)} gets no settings: ${a.refused}`),
    ],
  };
};
