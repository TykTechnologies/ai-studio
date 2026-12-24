import { agentTypeName } from "../coding-agents/format";

export const projectText = (id, projects = []) => projects.find((p) => p.id === id)?.name || `#${id}`;

/** Where a policy is assigned, such as "Claude Code, Studio-wide". */
export const assignmentText = (assignment, catalog, projects = []) => {
  const agent = assignment.agent_type ? agentTypeName(assignment.agent_type, catalog) : "All agent types";
  if (!assignment.project_id) return `${agent}, Studio-wide`;
  return `${agent}, project ${projectText(assignment.project_id, projects)}`;
};
