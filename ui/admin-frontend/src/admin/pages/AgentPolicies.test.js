import React from "react";
import { act, fireEvent, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import testTheme from "../utils/testTheme";
import AgentPolicies from "./AgentPolicies";
import AgentPolicyDetail from "./AgentPolicyDetail";
import { useLoaded } from "../components/agent-policies/useAgentPolicies";
import apiClient from "../utils/apiClient";

jest.mock("../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), put: jest.fn(), delete: jest.fn() },
}));
let mockEnterprise = true;
jest.mock("../context/EditionContext", () => ({ useEdition: () => ({ isEnterprise: mockEnterprise }) }));
let mockGranted = () => true;
jest.mock("../context/PermissionsContext", () => ({ usePermissions: () => ({ can: (p) => mockGranted(p), canAnywhere: (p) => mockGranted(p) }) }));

const eng = { id: "eng", name: "Engineering", description: "For all.", current_version: "2", updated_at: "2026-12-01T10:00:00Z" };
const draft = { id: "draft", name: "Draft", description: "", current_version: "", updated_at: "2026-12-01T10:00:00Z" };
const version = (n) => ({ pack_id: "eng", version: n, checksum: `sum-of-version-${n}`, published_by: 1, published_at: "2026-12-01T10:00:00Z" });
const policyOf = (n) => ({ schema_version: 1, models: { default: `model-${n}` } });
const answer = (data) => Promise.resolve({ data: { data } });
const only = (list, packId) => (packId ? list.filter((a) => a.pack_id === packId) : list);
let routes;

const renderAt = (path) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/admin/agent-policies" element={<AgentPolicies />} />
          <Route path="/admin/agent-policies/:id" element={<AgentPolicyDetail />} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>,
  );
const action = async (name, item) => {
  fireEvent.click(await screen.findByLabelText(`Actions for ${name}`));
  fireEvent.click(await screen.findByRole("menuitem", { name: item }));
};

beforeEach(() => {
  jest.clearAllMocks();
  mockGranted = () => true;
  mockEnterprise = true;
  routes = {
    "/policy-packs": [eng, draft],
    "/policy-packs/eng": eng,
    "/policy-packs/draft": draft,
    "/policy-packs/eng/versions": [version("2"), version("1")],
    "/policy-packs/draft/versions": [],
    "/policy-packs/eng/rollouts": [],
    "/policy-packs/draft/rollouts": [],
    "/policy-packs/eng/versions/1": { ...version("1"), policy: policyOf("1") },
    "/policy-packs/eng/versions/2": { ...version("2"), policy: policyOf("2") },
    "/policy-assignments": [
      { id: 1, agent_type: "claude_code", pack_id: "eng", pack_version: "2" },
      { id: 2, agent_type: "", project_id: 7, pack_id: "eng", pack_version: "2" },
      { id: 3, agent_type: "codex", pack_id: "other", pack_version: "1" },
    ],
    "/policy-team-assignments": [],
    "/groups": [{ id: "4", attributes: { name: "Platform" } }, { id: "5", attributes: { name: "Design" } }],
    "/agent-types": [{ id: "claude_code", name: "Claude Code" }, { id: "opencode", name: "OpenCode" }, { id: "grok_build", name: "Grok Build" }],
    "/projects": [{ id: "7", attributes: { name: "Checkout" } }],
  };
  apiClient.get.mockImplementation((url, config) =>
    routes[url] ? answer(only(routes[url], config?.params?.pack_id)) : Promise.reject({ response: { status: 404, data: { errors: [{ detail: `no ${url}` }] } } }),
  );
});

describe("AgentPolicies", () => {
  it("lists the policies and where they are assigned", async () => {
    renderAt("/admin/agent-policies");
    const table = await screen.findByRole("table", { name: "Agent policies" });
    expect(await within(table).findByText("Claude Code, Studio-wide")).toBeInTheDocument();
    expect(await within(table).findByText("All agent types, project Checkout")).toBeInTheDocument();
    expect(within(table).queryByText(/codex/)).not.toBeInTheDocument();
    expect(within(table).getByText("Not published")).toBeInTheDocument();
    expect(within(table).getByText("Nothing")).toBeInTheDocument();
  });

  it("does not ask for projects without the permission to read them", async () => {
    mockGranted = (p) => p === "policy-packs:read";
    renderAt("/admin/agent-policies");
    expect(await screen.findByText("All agent types, project #7")).toBeInTheDocument();
    expect(apiClient.get.mock.calls.map(([url]) => url)).not.toContain("/projects");
  });

  it("does not say that there are no policies if they could not be loaded", async () => {
    const policies = routes["/policy-packs"];
    delete routes["/policy-packs"];
    renderAt("/admin/agent-policies");
    expect(await screen.findByText("no /policy-packs")).toBeInTheDocument();
    expect(screen.queryByText("No policies")).not.toBeInTheDocument();
    routes["/policy-packs"] = policies;
    fireEvent.click(screen.getByRole("button", { name: "Reload" }));
    expect(await screen.findByText("Engineering")).toBeInTheDocument();
    expect(screen.queryByText("no /policy-packs")).not.toBeInTheDocument();
  });

  it("creates a policy and opens it", async () => {
    apiClient.post.mockRejectedValueOnce({ response: { status: 409, data: { errors: [{ detail: "it exists" }] } } });
    apiClient.post.mockImplementationOnce(() => answer(draft));
    renderAt("/admin/agent-policies");
    fireEvent.click(await screen.findByRole("button", { name: "Add policy" }));
    fireEvent.change(screen.getByLabelText(/^ID/), { target: { value: " draft " } });
    fireEvent.change(screen.getByLabelText(/^Name/), { target: { value: "Draft" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("it exists")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("No version is published yet.")).toBeInTheDocument();
    expect(apiClient.post).toHaveBeenLastCalledWith("/policy-packs", { id: "draft", name: "Draft", description: "" });
  });
});

describe("AgentPolicyDetail", () => {
  it("shows the current version and where it is assigned", async () => {
    renderAt("/admin/agent-policies/eng");
    expect(await screen.findByTestId("policy-document")).toHaveTextContent('"default": "model-2"');
    await waitFor(() =>
      expect(screen.getByTestId("policy-assigned")).toHaveTextContent(
        "Assigned to: Claude Code, Studio-wide; All agent types, project Checkout.",
      ),
    );
  });

  it("offers nothing that needs a permission the user lacks", async () => {
    mockGranted = (p) => p.endsWith(":read");
    const view = renderAt("/admin/agent-policies");
    await screen.findByText("Engineering");
    expect(screen.queryByRole("button", { name: "Add policy" })).not.toBeInTheDocument();
    view.unmount();
    renderAt("/admin/agent-policies/eng");
    fireEvent.click(await screen.findByRole("tab", { name: "Versions" }));
    expect(screen.queryByRole("button", { name: "Edit details" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Delete" })).not.toBeInTheDocument();
    fireEvent.click(await screen.findByLabelText("Actions for version 1"));
    expect(await screen.findByRole("menuitem", { name: "View" })).toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: /Roll back/ })).not.toBeInTheDocument();
  });

  it("offers roll back to someone who may only publish", async () => {
    mockGranted = (p) => p === "policy-packs:read" || p === "policy-packs:publish";
    renderAt("/admin/agent-policies/eng");
    fireEvent.click(await screen.findByRole("tab", { name: "Versions" }));
    expect(screen.queryByRole("button", { name: "Delete" })).not.toBeInTheDocument();
    await action("version 1", "View");
    expect(await screen.findByText(/"model-1"/)).toBeInTheDocument();
    fireEvent.click(screen.getByLabelText("Actions for version 1"));
    expect(await screen.findByRole("menuitem", { name: /Roll back/ })).toBeInTheDocument();
  });

  const startRollback = async () => {
    renderAt("/admin/agent-policies/eng");
    fireEvent.click(await screen.findByRole("tab", { name: "Versions" }));
    await action("version 1", "Roll back to this version");
    expect(await screen.findByText(/Version 1 replaces version 2 for: Claude Code, Studio-wide/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Roll back" }));
  };
  const needs = (...agents) => ({
    response: {
      status: 409,
      data: {
        errors: [{ detail: "confirm" }],
        needs_confirmation: agents.map((agent_type) => ({
          agent_type,
          not_enforced: [{ code: "not_enforced", field: "sandbox.mode", message: `${agent_type} can still write.` }],
        })),
      },
    },
  });

  it("rolls back once every agent type that needs it is confirmed", async () => {
    apiClient.post.mockRejectedValueOnce(needs("claude_code", "codex"));
    apiClient.post.mockImplementationOnce(() => {
      routes["/policy-packs/eng"] = { ...eng, current_version: "1" };
      return answer({ ...version("1"), note: "Generic gets nothing.", agents: [{ agent_type: "codex", refused: "no address" }] });
    });
    await startRollback();
    const go = await screen.findByRole("button", { name: "Continue" });
    expect(screen.getByTestId("confirm-claude_code")).toHaveTextContent("claude_code can still write.");
    fireEvent.click(screen.getByLabelText("I accept this for Claude Code"));
    expect(go).toBeDisabled();
    fireEvent.click(screen.getByLabelText("I accept this for codex"));
    fireEvent.click(go);
    expect(await screen.findByText("Version 1 is now the current version.")).toBeInTheDocument();
    expect(screen.getByText("Generic gets nothing.")).toBeInTheDocument();
    expect(screen.getByText("codex gets no settings: no address")).toBeInTheDocument();
    expect(apiClient.post.mock.calls).toEqual([
      ["/policy-packs/eng/rollback", { version: "1", confirmed_agent_types: [] }],
      ["/policy-packs/eng/rollback", { version: "1", confirmed_agent_types: ["claude_code", "codex"] }],
    ]);
    await waitFor(() => expect(apiClient.get.mock.calls.filter(([url]) => url === "/policy-packs/eng")).toHaveLength(2));
  });

  it("asks again if more is needed, and changes nothing when cancelled", async () => {
    apiClient.post.mockRejectedValueOnce(needs("claude_code")).mockRejectedValueOnce(needs("codex"));
    await startRollback();
    fireEvent.click(await screen.findByLabelText("I accept this for Claude Code"));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByLabelText("I accept this for codex")).not.toBeChecked();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByTestId("confirm-codex")).not.toBeInTheDocument());
    expect(apiClient.post).toHaveBeenCalledTimes(2);
    expect(screen.queryByText(/is now the current version/)).not.toBeInTheDocument();
    expect(screen.queryByText(/Could not roll back/)).not.toBeInTheDocument();
  });

  it("sends all that was confirmed, and nothing else", async () => {
    apiClient.post.mockRejectedValueOnce(needs("claude_code")).mockRejectedValueOnce(needs("codex"));
    apiClient.post.mockImplementationOnce(() => answer(version("1")));
    await startRollback();
    fireEvent.click(await screen.findByLabelText("I accept this for Claude Code"));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    fireEvent.click(await screen.findByLabelText("I accept this for codex"));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByText("Version 1 is now the current version.")).toBeInTheDocument();
    expect(apiClient.post.mock.calls.map(([, body]) => body.confirmed_agent_types)).toEqual([
      [],
      ["claude_code"],
      ["claude_code", "codex"],
    ]);
  });

  it("does not offer to roll back to the current version", async () => {
    renderAt("/admin/agent-policies/eng");
    fireEvent.click(await screen.findByRole("tab", { name: "Versions" }));
    fireEvent.click(await screen.findByLabelText("Actions for version 2"));
    expect(await screen.findByRole("menuitem", { name: "Roll back to this version" })).toHaveAttribute("aria-disabled", "true");
  });

  describe("with an active rollout", () => {
    const rollout = { id: 8, pack_id: "eng", version: "3", group_ids: [4, 5], state: "active", created_at: "2026-12-02T10:00:00Z", created_by_name: "Ada" };
    beforeEach(() => {
      routes["/policy-packs/eng/versions"] = [version("3"), version("2"), version("1")];
      routes["/policy-packs/eng/rollouts"] = [rollout, { ...rollout, id: 7, version: "1", group_ids: [9], state: "cancelled" }];
    });
    const banner = () => screen.findByTestId("policy-rollout");
    const ended = () => {
      routes["/policy-packs/eng/rollouts"] = [{ ...rollout, state: "completed" }];
      return answer({ ...rollout, state: "completed" });
    };

    it("shows the teams, and who gets what", async () => {
      renderAt("/admin/agent-policies/eng?tab=versions");
      await waitFor(async () => expect(await banner()).toHaveTextContent("Version 3 goes to some teams first: Platform and Design. Everyone else gets version 2."));
      expect(await banner()).toHaveTextContent("by Ada");
      expect(within(screen.getByRole("row", { name: /For some teams/ })).getByText(/^3/)).toBeInTheDocument();
      fireEvent.click(screen.getByLabelText("Actions for version 3"));
      expect(await screen.findByRole("menuitem", { name: "Roll back to this version" })).toHaveAttribute("aria-disabled", "true");
    });

    it("completes it once every agent type that needs it is confirmed", async () => {
      apiClient.post.mockRejectedValueOnce(needs("claude_code")).mockImplementationOnce(ended);
      renderAt("/admin/agent-policies/eng");
      fireEvent.click(within(await banner()).getByRole("button", { name: "Complete rollout" }));
      expect(await screen.findByText("Version 3 replaces version 2 for everyone who gets the policy.")).toBeInTheDocument();
      expect(apiClient.post).not.toHaveBeenCalled();
      fireEvent.click(screen.getByRole("button", { name: "Complete" }));
      fireEvent.click(await screen.findByLabelText("I accept this for Claude Code"));
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      expect(await screen.findByText("Version 3 is now the current version.")).toBeInTheDocument();
      expect(apiClient.post.mock.calls).toEqual([
        ["/policy-packs/eng/rollouts/8/complete", { confirmed_agent_types: [] }],
        ["/policy-packs/eng/rollouts/8/complete", { confirmed_agent_types: ["claude_code"] }],
      ]);
      await waitFor(() => expect(screen.queryByTestId("policy-rollout")).not.toBeInTheDocument());
    });

    it("cancels it, also in the Community Edition", async () => {
      mockEnterprise = false;
      apiClient.post.mockImplementationOnce(ended);
      renderAt("/admin/agent-policies/eng");
      fireEvent.click(within(await banner()).getByRole("button", { name: "Cancel rollout" }));
      expect(await screen.findByText(/ go back to version 2\. Version 3 stays/)).toBeInTheDocument();
      fireEvent.click(screen.getByRole("button", { name: "End rollout" }));
      expect(await screen.findByText("The rollout of version 3 is cancelled. Everyone gets version 2.")).toBeInTheDocument();
      expect(apiClient.post.mock.calls[0][0]).toBe("/policy-packs/eng/rollouts/8/cancel");
      await waitFor(() => expect(screen.queryByTestId("policy-rollout")).not.toBeInTheDocument());
    });

    it("shows that someone else ended it", async () => {
      apiClient.post.mockImplementationOnce(() => {
        ended();
        return Promise.reject({ response: { status: 409, data: { errors: [{ detail: "it has ended" }] } } });
      });
      renderAt("/admin/agent-policies/eng");
      fireEvent.click(within(await banner()).getByRole("button", { name: "Cancel rollout" }));
      fireEvent.click(await screen.findByRole("button", { name: "End rollout" }));
      expect(await screen.findByText("it has ended")).toBeInTheDocument();
      await waitFor(() => expect(screen.queryByTestId("policy-rollout")).not.toBeInTheDocument());
    });

    it("cannot be ended without the permission to publish", async () => {
      mockGranted = (p) => p === "policy-packs:read";
      renderAt("/admin/agent-policies/eng");
      expect(await banner()).toHaveTextContent("some teams first: #4 and #5");
      expect(within(await banner()).queryByRole("button")).not.toBeInTheDocument();
    });

    it("says that rolling back ends it, and for which teams", async () => {
      apiClient.post.mockImplementationOnce(() => answer({ ...version("1"), ended_rollout: { ...rollout, state: "cancelled" } }));
      renderAt("/admin/agent-policies/eng?tab=versions");
      await action("version 1", "Roll back to this version");
      expect(await screen.findByText(/It also ends the rollout of version 3: Platform and Design get version 1 too\./)).toBeInTheDocument();
      fireEvent.click(screen.getByRole("button", { name: "Roll back" }));
      expect(await screen.findByText("The rollout of version 3 has ended.")).toBeInTheDocument();
    });
  });

  it("shows why a roll back or a deletion is refused", async () => {
    apiClient.post.mockRejectedValueOnce({ response: { status: 402, data: { errors: [{ detail: "Locks need Enterprise." }] } } });
    apiClient.delete.mockRejectedValueOnce({ response: { status: 409, data: { errors: [{ detail: "It is assigned." }] } } });
    await startRollback();
    expect(await screen.findByText("Locks need Enterprise.")).toBeInTheDocument();
    fireEvent.click(await screen.findByRole("button", { name: "Delete" }));
    fireEvent.click(await screen.findByRole("button", { name: "Delete policy" }));
    expect(await screen.findByText("It is assigned.")).toBeInTheDocument();
  });

  const pick = (label, option) => {
    fireEvent.mouseDown(screen.getByRole("combobox", { name: new RegExp(label) }));
    fireEvent.click(screen.getByRole("option", { name: option }));
  };
  const openAssign = async () => {
    renderAt("/admin/agent-policies/eng?tab=assignments");
    fireEvent.click(await screen.findByRole("button", { name: "Assign" }));
    await screen.findByText("Assign Engineering");
    await screen.findByLabelText("Project");
  };
  const previewed = () => answer({ agents: [{ agent_type: "claude_code" }, { agent_type: "codex" }] });

  it("assigns the policy, after a confirmation", async () => {
    apiClient.post.mockImplementation(previewed);
    apiClient.put.mockRejectedValueOnce(needs("codex"));
    apiClient.put.mockImplementationOnce(() => answer({ id: 9, note: "Generic gets nothing." }));
    await openAssign();
    expect(apiClient.post).toHaveBeenCalledWith("/policy-packs/eng/preview", { version: "2" });
    pick("Agent type", "All agent types of a project");
    expect(screen.getByRole("button", { name: "Assign" })).toBeDisabled();
    pick("Agent type", "codex");
    expect(screen.getByText('This replaces "other", which is assigned there now.')).toBeInTheDocument();
    pick("Project", "Checkout");
    expect(screen.queryByText(/This replaces/)).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Assign" }));
    fireEvent.click(await screen.findByLabelText("I accept this for codex"));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByText("Generic gets nothing.")).toBeInTheDocument();
    const target = { agent_type: "codex", project_id: 7, pack_id: "eng" };
    expect(apiClient.put.mock.calls).toEqual([
      ["/policy-assignments", { ...target, confirmed_agent_types: [] }],
      ["/policy-assignments", { ...target, confirmed_agent_types: ["codex"] }],
    ]);
  });

  const machines = "Install the files for managed machines, and again for each new version.";
  const portalOf = (names) => `Users of ${names} copy them from the setup in the Portal, and again for each new version.`;
  const community = "Files for managed machines need the Enterprise Edition.";
  it.each([
    ["OpenCode", true, `AI Studio does not send OpenCode its settings. ${machines}`],
    ["OpenCode", false, `AI Studio does not send OpenCode its settings. The Portal has no setup for OpenCode. ${community}`],
    ["copilot", true, `AI Studio does not send copilot its settings. ${machines}`],
    ["copilot", false, `AI Studio does not send copilot its settings. ${portalOf("copilot")} ${community}`],
    ["All agent types of a project", true,
      `The assignment follows the policy: agents get each new version once it is published. AI Studio does not send copilot, gemini_cli, Grok Build and OpenCode their settings. ${machines}`],
    ["All agent types of a project", false,
      `The assignment follows the policy: agents get each new version once it is published. AI Studio does not send copilot, gemini_cli, Grok Build and OpenCode their settings. ${portalOf("copilot and gemini_cli")} The Portal has no setup for Grok Build and OpenCode. ${community}`],
  ])("says how %s gets the policy (Enterprise Edition: %s)", async (agentType, enterprise, text) => {
    mockEnterprise = enterprise;
    apiClient.post.mockImplementation(() => answer({ agents: [{ agent_type: "codex" }, { agent_type: "copilot" }, { agent_type: "opencode" }] }));
    await openAssign();
    pick("Agent type", "codex");
    expect(screen.getByText("The assignment follows the policy: agents get each new version once it is published.")).toBeInTheDocument();
    pick("Agent type", agentType);
    expect(screen.getByText(text)).toBeInTheDocument();
  });

  it("does not assign a version that was published meanwhile", async () => {
    apiClient.post.mockImplementation(previewed);
    apiClient.put.mockImplementationOnce(() => {
      routes["/policy-packs/eng"] = { ...eng, current_version: "3" };
      return Promise.reject(needs("codex"));
    });
    await openAssign();
    pick("Agent type", "codex");
    fireEvent.click(screen.getByRole("button", { name: "Assign" }));
    fireEvent.click(await screen.findByLabelText("I accept this for codex"));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByText(/^Version 3 is the current version now/)).toBeInTheDocument();
    expect(apiClient.put).toHaveBeenCalledTimes(1);
  });

  it("shows why an assignment is refused", async () => {
    apiClient.post.mockImplementation(previewed);
    apiClient.put.mockRejectedValueOnce({ response: { status: 400, data: { errors: [{ detail: "Codex cannot use it." }] } } });
    await openAssign();
    pick("Agent type", "codex");
    fireEvent.click(screen.getByRole("button", { name: "Assign" }));
    expect(await screen.findByText("Codex cannot use it.")).toBeInTheDocument();
  });

  it.each([
    ["there are no projects", () => answer([])],
    ["the edition has no projects", () => Promise.reject({ response: { status: 402 } })],
  ])("shows the scope where %s", async (_, projects) => {
    apiClient.post.mockImplementation(previewed);
    const get = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url, config) => (url === "/projects" ? projects() : get(url, config)));
    renderAt("/admin/agent-policies/eng?tab=assignments");
    fireEvent.click(await screen.findByRole("button", { name: "Assign" }));
    fireEvent.mouseDown(await screen.findByRole("combobox", { name: /^Agent type/ }));
    expect(screen.getAllByRole("option").map((o) => o.textContent)).toEqual(["Claude Code", "codex"]);
    fireEvent.click(screen.getByRole("option", { name: "codex" }));
    expect(screen.getByRole("combobox", { name: /^Project/ })).toHaveTextContent("All projects (Studio-wide)");
    expect(screen.getByRole("button", { name: "Assign" })).toBeEnabled();
  });

  it("assigns nothing while the projects are unknown", async () => {
    apiClient.post.mockImplementation(previewed);
    renderAt("/admin/agent-policies/eng?tab=assignments");
    await screen.findByText("All agent types, project Checkout", { exact: false });
    const get = apiClient.get.getMockImplementation();
    let fail;
    apiClient.get.mockImplementation((url, config) =>
      url === "/projects" ? new Promise((_, reject) => (fail = reject)) : get(url, config),
    );
    fireEvent.click(screen.getByRole("button", { name: "Assign" }));
    const dialog = within(await screen.findByRole("dialog"));
    await waitFor(() => expect(fail).toBeDefined());
    expect(dialog.getByRole("progressbar")).toBeInTheDocument();
    expect(dialog.queryByLabelText(/^Agent type/)).not.toBeInTheDocument();
    expect(dialog.getByRole("button", { name: "Assign" })).toBeDisabled();
    await act(async () => fail({ response: { status: 500, data: { errors: [{ detail: "no projects now" }] } } }));
    expect(dialog.getByText("no projects now")).toBeInTheDocument();
    expect(dialog.queryByLabelText(/^Agent type/)).not.toBeInTheDocument();
    expect(dialog.getByRole("button", { name: "Assign" })).toBeDisabled();
  });

  it("falls back to the first tab for a name that is none", async () => {
    renderAt("/admin/agent-policies/eng?tab=constructor");
    expect(await screen.findByRole("tab", { name: "Policy" })).toHaveAttribute("aria-selected", "true");
  });

  const claude = "Claude Code, Studio-wide";
  it("says what applies without an assignment before it removes one", async () => {
    apiClient.delete.mockResolvedValue({});
    renderAt("/admin/agent-policies/eng?tab=assignments");
    await action("All agent types, project Checkout", "Remove");
    const dialog = within(await screen.findByRole("dialog"));
    expect(dialog.getByText('Claude Code then gets "Engineering" in project Checkout, its Studio-wide policy.')).toBeInTheDocument();
    // From another policy's assignment: the list of this one is not enough.
    expect(dialog.getByText('codex then gets "other" in project Checkout, its Studio-wide policy.')).toBeInTheDocument();
    expect(dialog.getByText(/^Signed-in clients of all other agent types then run without/)).toBeInTheDocument();
    fireEvent.click(dialog.getByRole("button", { name: "Cancel" }));
    expect(apiClient.delete).not.toHaveBeenCalled();
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await action(claude, "Remove");
    expect(await screen.findByText(/^Signed-in Claude Code clients then run without a managed policy/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Remove assignment" }));
    expect(await screen.findByText(`Removed: ${claude}.`)).toBeInTheDocument();
    expect(apiClient.delete).toHaveBeenCalledWith("/policy-assignments/1");
  });

  describe("teams", () => {
    const ofTeam = (id, group_id, priority, pack_id = "eng") => ({ id, agent_type: "codex", group_id, priority, pack_id, pack_version: "2" });

    it("lists them with their priority, and removes one", async () => {
      // The same ID as an assignment of the other kind.
      routes["/policy-team-assignments"] = [ofTeam(1, 4, 1), ofTeam(2, 5, 2, "other")];
      apiClient.delete.mockResolvedValue({});
      renderAt("/admin/agent-policies/eng?tab=assignments");
      const table = await screen.findByRole("table", { name: "Assignments" });
      expect(await within(table).findByText("Team Platform, priority 1")).toBeInTheDocument();
      expect(within(table).queryByText(/Design/)).not.toBeInTheDocument();
      expect(screen.getByTestId("policy-assigned")).toHaveTextContent("codex, team Platform.");
      await action("codex, team Platform", "Remove");
      expect(
        await screen.findByText(/^Members of Platform then get "other", the Studio-wide policy, for codex .* another team with a policy get that one\.$/),
      ).toBeInTheDocument();
      fireEvent.click(screen.getByRole("button", { name: "Remove assignment" }));
      await waitFor(() => expect(apiClient.delete).toHaveBeenCalledWith("/policy-team-assignments/1"));
    });

    it("assigns the policy to one", async () => {
      routes["/policy-team-assignments"] = [ofTeam(1, 5, 1, "other")];
      apiClient.post.mockImplementation(previewed);
      apiClient.put.mockImplementation(() => answer(ofTeam(2, 4, 1)));
      await openAssign();
      pick("Agent type", "codex");
      expect(screen.queryByLabelText("Priority")).not.toBeInTheDocument();
      pick("Team", "Platform");
      expect(screen.getByRole("combobox", { name: /^Project/ })).toHaveAttribute("aria-disabled", "true");
      expect(screen.getByText(/Now: 1 Design\./)).toBeInTheDocument();
      fireEvent.change(screen.getByLabelText("Priority"), { target: { value: "1" } });
      fireEvent.click(screen.getByRole("button", { name: "Assign" }));
      await screen.findByText("Assigned.");
      expect(apiClient.put.mock.calls).toEqual([
        ["/policy-team-assignments", { agent_type: "codex", group_id: 4, priority: 1, pack_id: "eng", confirmed_agent_types: [] }],
      ]);
    });

    it("keeps the priority if none is given, and says which policy is replaced", async () => {
      routes["/policy-team-assignments"] = [ofTeam(1, 4, 3, "other")];
      apiClient.post.mockImplementation(previewed);
      apiClient.put.mockImplementation(() => answer(ofTeam(1, 4, 3)));
      await openAssign();
      pick("Agent type", "codex");
      pick("Team", "Platform");
      expect(screen.getByText(/^This replaces "other"/)).toBeInTheDocument();
      expect(screen.getByText(/Leave it empty to keep it/)).toBeInTheDocument();
      fireEvent.click(screen.getByRole("button", { name: "Assign" }));
      await screen.findByText("Assigned.");
      expect(apiClient.put).toHaveBeenCalledWith("/policy-team-assignments", {
        agent_type: "codex", group_id: 4, pack_id: "eng", confirmed_agent_types: [],
      });
    });

    it("are not offered in the Community Edition", async () => {
      mockEnterprise = false;
      apiClient.post.mockImplementation(previewed);
      await openAssign();
      pick("Agent type", "codex");
      expect(screen.queryByLabelText(/^Team/)).not.toBeInTheDocument();
      expect(apiClient.get.mock.calls.map(([url]) => url)).not.toContain("/groups");
    });
  });

  it("does not offer a removal whose effect it cannot tell", async () => {
    renderAt("/admin/agent-policies/eng?tab=assignments");
    await screen.findByLabelText(`Actions for ${claude}`);
    delete routes["/policy-assignments"];
    await action(claude, "Remove");
    expect((await screen.findAllByText("no /policy-assignments")).length).toBeGreaterThan(0);
    expect(screen.queryByRole("button", { name: "Remove assignment" })).not.toBeInTheDocument();
  });

  it("shows assignments read-only without a full administrator", async () => {
    mockGranted = (p) => p !== "*";
    renderAt("/admin/agent-policies/eng?tab=assignments");
    expect(await screen.findByRole("table", { name: "Assignments" })).toHaveTextContent("Claude Code");
    expect(screen.queryByRole("button", { name: "Assign" })).not.toBeInTheDocument();
    expect(screen.queryByLabelText(`Actions for ${claude}`)).not.toBeInTheDocument();
  });

  it("offers no assignment before a version is published", async () => {
    renderAt("/admin/agent-policies/draft?tab=assignments");
    expect(await screen.findByRole("button", { name: "Assign" })).toBeDisabled();
  });

  const blobOf = (data) => ({ text: async () => JSON.stringify(data) });
  const openPack = async () => {
    apiClient.post.mockImplementationOnce(previewed);
    renderAt("/admin/agent-policies/eng?tab=versions");
    await action("version 1", "Files for managed machines");
    await screen.findByLabelText("Agent type");
    pick("Agent type", "codex");
    pick("Platform", "Linux");
  };

  it("downloads the files of a version for managed machines, after a confirmation", async () => {
    const saved = [];
    URL.createObjectURL = jest.fn(() => "blob:x");
    URL.revokeObjectURL = jest.fn();
    const click = jest.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function save() {
      saved.push(this.download);
    });
    await openPack();
    // Errors of a download come as a blob too.
    const refused = needs("codex");
    refused.response.data = blobOf(refused.response.data);
    apiClient.post.mockRejectedValueOnce(refused);
    apiClient.post.mockResolvedValueOnce({ data: "zip", headers: { "content-disposition": 'attachment; filename="eng-v1-codex-linux.zip"' } });
    fireEvent.click(screen.getByRole("button", { name: "Download" }));
    fireEvent.click(await screen.findByLabelText("I accept this for codex"));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await waitFor(() => expect(saved).toEqual(["eng-v1-codex-linux.zip"]));
    expect(URL.createObjectURL).toHaveBeenCalledWith("zip");
    click.mockRestore();
    const input = { agent_type: "codex", platform: "linux", delivery: "served", project_id: null };
    expect(apiClient.post.mock.calls.slice(1)).toEqual([
      ["/policy-packs/eng/versions/1/mdm-pack", { ...input, confirmed_agent_types: [] }, { responseType: "blob" }],
      ["/policy-packs/eng/versions/1/mdm-pack", { ...input, confirmed_agent_types: ["codex"] }, { responseType: "blob" }],
    ]);
  });

  it("puts all of OpenCode's settings on the machine", async () => {
    apiClient.post.mockImplementationOnce(() => answer({ agents: [{ agent_type: "codex" }, { agent_type: "opencode" }] }));
    renderAt("/admin/agent-policies/eng?tab=versions");
    await action("version 1", "Files for managed machines");
    await screen.findByLabelText("Agent type");
    pick("Agent type", "OpenCode");
    pick("Platform", "Linux");
    expect(screen.getByRole("combobox", { name: /^Settings/ })).toHaveTextContent("All on the machine");
    expect(screen.getByRole("combobox", { name: /^Settings/ })).toHaveAttribute("aria-disabled", "true");
    apiClient.post.mockRejectedValueOnce({ response: { status: 400, data: blobOf({ errors: [{ detail: "No." }] }) } });
    fireEvent.click(screen.getByRole("button", { name: "Download" }));
    await screen.findByText("No.");
    expect(apiClient.post.mock.calls.at(-1)[1]).toMatchObject({ agent_type: "opencode", delivery: "machine" });
  });

  it("shows why there are no files for managed machines", async () => {
    await openPack();
    apiClient.post.mockRejectedValueOnce({ response: { status: 400, data: blobOf({ errors: [{ detail: "It puts nothing there." }] }) } });
    fireEvent.click(screen.getByRole("button", { name: "Download" }));
    expect(await screen.findByText("It puts nothing there.")).toBeInTheDocument();
  });

  it("offers no files for managed machines in the Community Edition", async () => {
    mockEnterprise = false;
    renderAt("/admin/agent-policies/eng?tab=versions");
    fireEvent.click(await screen.findByLabelText("Actions for version 1"));
    expect(await screen.findByRole("menuitem", { name: /Roll back/ })).toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: /managed machines/ })).not.toBeInTheDocument();
  });

  it("says when there is no such policy", async () => {
    renderAt("/admin/agent-policies/gone");
    expect(await screen.findByText("no /policy-packs/gone")).toBeInTheDocument();
  });
});

describe("useLoaded", () => {
  it("drops an answer that a newer request has overtaken", async () => {
    const answers = [];
    const load = () => new Promise((resolve) => answers.push(resolve));
    const { result } = renderHook(() => useLoaded(load));
    act(() => {
      result.current.reload();
    });
    await act(async () => answers[1]("new"));
    await act(async () => answers[0]("old"));
    expect(result.current.data).toBe("new");
  });
});
