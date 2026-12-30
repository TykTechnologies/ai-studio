import { agentTypeName } from "../coding-agents/format";

const nameOf = (id, rows) => rows.find((r) => r.id === id)?.name || `#${id}`;
export const projectText = (id, projects = []) => nameOf(id, projects);
export const teamText = (id, teams = []) => nameOf(id, teams);

/** The teams of a rollout, such as "Platform and Design". */
export const teamsText = (ids, teams) => {
  const names = ids.map((id) => teamText(id, teams));
  return names.length > 1 ? `${names.slice(0, -1).join(", ")} and ${names.at(-1)}` : names.join();
};

/** Where a policy is assigned, such as "Claude Code, Studio-wide". */
export const assignmentText = (assignment, catalog, projects, teams) => {
  const agent = assignment.agent_type ? agentTypeName(assignment.agent_type, catalog) : "All agent types";
  if (assignment.group_id) return `${agent}, team ${teamText(assignment.group_id, teams)}`;
  if (!assignment.project_id) return `${agent}, Studio-wide`;
  return `${agent}, project ${projectText(assignment.project_id, projects)}`;
};
