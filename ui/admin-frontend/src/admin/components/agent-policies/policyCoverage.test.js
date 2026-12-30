import { applicablePolicy, removalEffects } from "./policyCoverage";

const row = (id, agent_type, project_id, pack_id = `p${id}`) => ({ id, key: `${id}`, agent_type, project_id, pack_id });
const ofTeam = (id, agent_type, group_id) => ({ ...row(id, agent_type, null), key: `team-${id}`, group_id });
const typeInProject = row(1, "codex", 7);
const wholeProject = row(2, "", 7);
const studioWide = row(3, "codex", null);
const names = {
  catalog: [{ id: "codex", name: "Codex" }, { id: "claude_code", name: "Claude Code" }, { id: "opencode", name: "OpenCode" }, { id: "grok_build", name: "Grok Build" }],
  projectName: (id) => (id === 7 ? "Checkout" : `#${id}`),
  teamName: (id) => `team ${id}`,
  policyName: (id) => id.toUpperCase(),
};

// The order of applicablePolicy in models/sign_in_client.go.
it("takes the agent type in the project, then the project, then the agent type Studio-wide", () => {
  const all = [studioWide, wholeProject, typeInProject, row(4, "claude_code", null), row(5, "codex", 8)];
  expect(applicablePolicy(all, "codex", 7)).toBe(typeInProject);
  expect(applicablePolicy([studioWide, wholeProject], "codex", 7)).toBe(wholeProject);
  expect(applicablePolicy([studioWide, row(4, "", 8)], "codex", 7)).toBe(studioWide);
  expect(applicablePolicy([wholeProject], "codex", null)).toBeNull();
  expect(applicablePolicy([typeInProject], "codex", null)).toBeNull();
  expect(applicablePolicy([ofTeam(1, "codex", 4)], "codex", null)).toBeNull();
});

it.each([
  ["the project's policy", typeInProject, [typeInProject, wholeProject, studioWide],
    [`Codex then gets "P2" in project Checkout, the project's policy for all agent types.`]],
  ["what is on the machines, for OpenCode", row(1, "opencode", null), [row(1, "opencode", null), wholeProject],
    ["OpenCode keeps the settings that are installed on the machines. AI Studio does not send them."]],
  ["what is on the machines, for Grok Build", row(1, "grok_build", null), [row(1, "grok_build", null)],
    ["Grok Build keeps the settings that are installed on the machines. AI Studio does not send them."]],
  ["what is on the machines, for OpenCode in a team", ofTeam(3, "opencode", 4), [ofTeam(3, "opencode", 4), row(4, "opencode", null)],
    ["OpenCode keeps the settings that are installed on the machines. AI Studio does not send them."]],
  ["the Studio-wide policy", typeInProject, [typeInProject, studioWide, row(4, "", 8)],
    [`Codex then gets "P3" in project Checkout, its Studio-wide policy.`]],
  ["nothing in the project", typeInProject, [typeInProject, row(4, "claude_code", null)],
    ["Signed-in Codex clients then run without a managed policy in project Checkout."]],
  ["a policy without a version", typeInProject, [typeInProject, { ...studioWide, invalid: true }],
    ["Signed-in Codex clients then run without a managed policy in project Checkout."]],
  ["nothing Studio-wide", studioWide, [typeInProject, wholeProject, studioWide],
    ["Signed-in Codex clients then run without a managed policy in all projects that have no policy of their own."]],
  ["nothing for a whole project", wholeProject, [wholeProject, row(4, "", 8)],
    ["Signed-in clients of all agent types then run without a managed policy in project Checkout."]],
  ["an own policy without a version", wholeProject, [wholeProject, { ...typeInProject, invalid: true }, studioWide],
    [
      "Signed-in Codex clients then run without a managed policy in project Checkout.",
      "Signed-in clients of all other agent types then run without a managed policy in project Checkout.",
    ]],
  ["something for some of a project", wholeProject, [wholeProject, typeInProject, studioWide, row(4, "claude_code", null)],
    [
      "Codex keeps its own policy in project Checkout.",
      `Claude Code then gets "P4" in project Checkout, its Studio-wide policy.`,
      "Signed-in clients of all other agent types then run without a managed policy in project Checkout.",
    ]],
  ["another team's policy", ofTeam(3, "codex", 4), [ofTeam(3, "codex", 4), ofTeam(4, "codex", 5), studioWide],
    ['Members of team 4 then get "P3", the Studio-wide policy, for Codex in all projects that have no policy of their own. Those who are also in another team with a policy get that one.']],
  ["nothing for a team", ofTeam(3, "codex", 4), [ofTeam(3, "codex", 4), wholeProject, row(4, "claude_code", null)],
    ["Members of team 4 then run without a managed policy for Codex in all projects that have no policy of their own."]],
  ["the teams' policies, without a Studio-wide one", studioWide, [studioWide, ofTeam(3, "codex", 4)],
    ["Signed-in Codex clients then run without a managed policy in all projects that have no policy of their own. Members of a team with a policy of its own get that one."]],
  ["the teams' policies in a project", wholeProject, [wholeProject, studioWide, ofTeam(4, "codex", 4), ofTeam(5, "claude_code", 4)],
    [
      `Codex then gets "P3" in project Checkout, its Studio-wide policy. Members of a team with a policy of its own get that one.`,
      "Signed-in Claude Code clients then run without a managed policy in project Checkout. Members of a team with a policy of its own get that one.",
      "Signed-in clients of all other agent types then run without a managed policy in project Checkout.",
    ]],
])("says what is left: %s", (_, removed, all, want) => {
  expect(removalEffects(removed, all, names)).toEqual(want);
});
