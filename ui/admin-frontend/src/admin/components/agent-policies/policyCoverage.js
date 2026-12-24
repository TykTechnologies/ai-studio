import { agentTypeName } from "../coding-agents/format";

const project = (a) => a.project_id || null;

/**
 * The assignment that applies to an agent type in a project (null: in
 * projects without one of their own), as in applicablePolicy of the models
 * package: first the agent type in the project, then the project, then the
 * agent type Studio-wide.
 */
export const applicablePolicy = (assignments, agentType, projectId) =>
  (projectId && assignments.find((a) => a.agent_type === agentType && project(a) === projectId)) ||
  (projectId && assignments.find((a) => !a.agent_type && project(a) === projectId)) ||
  assignments.find((a) => a.agent_type === agentType && !project(a)) ||
  null;

/**
 * What agents get once an assignment is removed, as sentences. assignments
 * are those of all policies.
 */
export const removalEffects = (removed, assignments, { catalog, projectName, policyName }) => {
  const rest = assignments.filter((a) => a.id !== removed.id);
  const place = project(removed);
  const where = place
    ? `in project ${projectName(place)}`
    : "in all projects that have no policy of their own";
  const effect = (agentType) => {
    const name = agentTypeName(agentType, catalog);
    const next = applicablePolicy(rest, agentType, place);
    if (!next || next.invalid) return `Signed-in ${name} clients then run without a managed policy ${where}.`;
    const source = project(next) ? "the project's policy for all agent types" : "its Studio-wide policy";
    return `${name} then gets "${policyName(next.pack_id)}" ${where}, ${source}.`;
  };
  if (removed.agent_type) return [effect(removed.agent_type)];

  // All agent types of a project: those with a policy of their own there keep
  // it, and those with a Studio-wide one get that.
  const types = (rows) => rows.map((a) => a.agent_type).filter(Boolean);
  const inPlace = rest.filter((a) => project(a) === place);
  const own = types(inPlace);
  const studio = types(rest.filter((a) => !project(a))).filter((t) => !own.includes(t));
  const others = own.length + studio.length > 0 ? "all other" : "all";
  return [
    // One without a published version gives them nothing, before and after.
    ...inPlace.filter((a) => a.agent_type).map((a) =>
      a.invalid
        ? effect(a.agent_type)
        : `${agentTypeName(a.agent_type, catalog)} keeps its own policy ${where}.`,
    ),
    ...studio.map(effect),
    `Signed-in clients of ${others} agent types then run without a managed policy ${where}.`,
  ];
};
