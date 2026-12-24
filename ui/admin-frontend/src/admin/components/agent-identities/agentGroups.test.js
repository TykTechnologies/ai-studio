import { GROUP_BY, groupLabel, groupStarts, listSort } from "./agentGroups";

const agent = (id, attributes) => ({ id: String(id), attributes });

describe("agentGroups", () => {
  const rows = [
    agent(1, { agent_type: "coding", project_id: 4 }),
    agent(2, { agent_type: "coding", project_id: null }),
    agent(3, { agent_type: "support", project_id: 4 }),
    agent(4, { agent_type: "", project_id: 5 }),
  ];

  it("marks the first row of each group on the page", () => {
    expect([...groupStarts(rows, GROUP_BY.AGENT_TYPE)]).toEqual(["1", "3", "4"]);
    expect([...groupStarts(rows, GROUP_BY.PROJECT)]).toEqual(["1", "2", "3", "4"]);
    expect(groupStarts(rows, GROUP_BY.NONE).size).toBe(0);
  });

  it("labels groups by agent type and project name", () => {
    expect(groupLabel(rows[0], GROUP_BY.AGENT_TYPE)).toBe("coding");
    expect(groupLabel(rows[3], GROUP_BY.AGENT_TYPE)).toBe("No agent type");
    expect(groupLabel(rows[0], GROUP_BY.PROJECT, { 4: "Payments" })).toBe("Payments");
    expect(groupLabel(rows[3], GROUP_BY.PROJECT, {})).toBe("Project 5");
    expect(groupLabel(rows[1], GROUP_BY.PROJECT, {})).toBe("No project");
  });

  it("asks the server to sort by the group column while grouping", () => {
    expect(listSort(GROUP_BY.PROJECT, "-name")).toBe("project_id");
    expect(listSort(GROUP_BY.NONE, "-name")).toBe("-name");
  });
});
