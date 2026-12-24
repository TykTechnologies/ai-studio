import { agentTypeName } from "../coding-agents/format";

/** Where a policy is assigned, such as "Claude Code, Studio-wide". */
export const assignmentText = (assignment, catalog, projects = []) => {
  const agent = assignment.agent_type ? agentTypeName(assignment.agent_type, catalog) : "All agent types";
  if (!assignment.project_id) return `${agent}, Studio-wide`;
  const project = projects.find((p) => p.id === assignment.project_id)?.name || `#${assignment.project_id}`;
  return `${agent}, project ${project}`;
};
