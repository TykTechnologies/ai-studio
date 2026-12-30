import { agentTypeName } from "../coding-agents/format";
import { isMachineOnly } from "./machineOnly";

const project = (a) => a.project_id || null;
const studioWide = (a) => !project(a) && !a.group_id;

/**
 * The assignment that applies to an agent type in a project (null: in
 * projects without one of their own), as in applicablePolicy of the models
 * package: first the agent type in the project, then the project, then the
 * agent type Studio-wide. It is for someone in no team: the policy of a team
 * comes before the Studio-wide one, see memberNote.
 */
export const applicablePolicy = (assignments, agentType, projectId) =>
  (projectId && assignments.find((a) => a.agent_type === agentType && project(a) === projectId)) ||
  (projectId && assignments.find((a) => !a.agent_type && project(a) === projectId)) ||
  assignments.find((a) => a.agent_type === agentType && studioWide(a)) ||
  null;

// Who gets another policy than applicablePolicy says, if it is not a project's.
const memberNote = (agentType, assignments) =>
  assignments.some((a) => a.group_id && a.agent_type === agentType && !a.invalid)
    ? " Members of a team with a policy of its own get that one."
    : "";

const machineEffect = (name) => `${name} keeps the settings that are installed on the machines. AI Studio does not send them.`;

// A project's policy comes before a team's, so removing the team's changes
// nothing there.
const teamRemovalEffect = (removed, rest, { catalog, teamName, policyName }) => {
  const name = agentTypeName(removed.agent_type, catalog);
  if (isMachineOnly(removed.agent_type)) return machineEffect(name);
  const next = applicablePolicy(rest, removed.agent_type, null);
  const then =
    !next || next.invalid
      ? "run without a managed policy"
      : `get "${policyName(next.pack_id)}", the Studio-wide policy,`;
  const others = rest.some((a) => a.group_id && a.agent_type === removed.agent_type)
    ? " Those who are also in another team with a policy get that one."
    : "";
  return `Members of ${teamName(removed.group_id)} then ${then} for ${name} in all projects that have no policy of their own.${others}`;
};

/**
 * What agents get once an assignment is removed, as sentences. assignments
 * are those of all policies.
 */
export const removalEffects = (removed, assignments, { catalog, projectName, teamName, policyName }) => {
  const rest = assignments.filter((a) => a.key !== removed.key);
  if (removed.group_id) return [teamRemovalEffect(removed, rest, { catalog, teamName, policyName })];
  const place = project(removed);
  const where = place
    ? `in project ${projectName(place)}`
    : "in all projects that have no policy of their own";
  const effect = (agentType) => {
    const name = agentTypeName(agentType, catalog);
    if (isMachineOnly(agentType)) return machineEffect(name);
    const next = applicablePolicy(rest, agentType, place);
    const note = next && !studioWide(next) ? "" : memberNote(agentType, rest);
    if (!next || next.invalid) return `Signed-in ${name} clients then run without a managed policy ${where}.${note}`;
    const source = project(next) ? "the project's policy for all agent types" : "its Studio-wide policy";
    return `${name} then gets "${policyName(next.pack_id)}" ${where}, ${source}.${note}`;
  };
  if (removed.agent_type) return [effect(removed.agent_type)];

  // All agent types of a project: those with a policy of their own there keep
  // it, and those with a Studio-wide one get that.
  const types = (rows) => rows.map((a) => a.agent_type).filter(Boolean);
  const inPlace = rest.filter((a) => project(a) === place);
  const own = types(inPlace);
  // Or a team's, or both.
  const studio = [...new Set(types(rest.filter((a) => !project(a))))].filter((t) => !own.includes(t));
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
