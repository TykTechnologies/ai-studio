import { agentTypeName } from "../coding-agents/format";

/** The message for a version that was just put in force. */
export const inForceMessage = (version, catalog) => {
  const refused = (version.agents || []).filter((a) => a.refused);
  return {
    severity: refused.length > 0 ? "warning" : "success",
    lines: [
      `Version ${version.version} is now the current version.`,
      ...(version.note ? [version.note] : []),
      ...refused.map((a) => `${agentTypeName(a.agent_type, catalog)} gets no settings: ${a.refused}`),
    ],
  };
};
