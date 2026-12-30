import React from "react";
import { fireEvent, render, screen, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import AppDetails from "./AppDetails";
import { PermissionsProvider } from "../../context/PermissionsContext";
import { clearIdentity } from "../../utils/identityStore";
import { resetWorkspaceNames } from "../workspaces/workspaceFields";

// Workspaces E4: the App page's actions are checked in the App's Workspace,
// and an App the caller cannot see (404) shows the not-found panel.

jest.mock("react-chartjs-2", () => ({ Line: () => null }));
jest.mock("../common/UsedBySection", () => () => null);
jest.mock("./AppGuardrails", () => () => null);
jest.mock("./AppTeamBudgetRow", () => () => null);
jest.mock("../../services/agentService", () => ({
  __esModule: true,
  default: { getAgents: jest.fn(), listAgents: jest.fn() },
}));
jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), patch: jest.fn(), post: jest.fn() },
  appToolAPI: { getAppTools: jest.fn() },
}));
jest.mock("../../context/EditionContext", () => ({
  useEdition: () => ({ isEnterprise: true }),
}));

const apiClient = require("../../utils/apiClient").default;
const { appToolAPI } = require("../../utils/apiClient");
const agentService = require("../../services/agentService").default;

const app = (workspaceId) => ({
  id: "7",
  attributes: {
    name: "Billing Copilot",
    user_id: 2,
    llm_ids: [],
    datasource_ids: [],
    tools: [],
    credential_id: 9,
    monthly_budget: 100,
    workspace_id: workspaceId,
  },
});

// Writes Apps and approves credentials in W1 (id 2) only; reads everywhere.
const scoped = {
  id: "9",
  attributes: {
    has_admin_access: true,
    rbac_enabled: true,
    permissions: ["apps:read", "credentials:read"],
    workspaces: [{ id: 2, name: "W1", permissions: ["apps:read", "apps:write", "credentials:write"] }],
  },
};

const renderDetails = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={["/admin/apps/7"]}>
        <PermissionsProvider identity={scoped}>
          <Routes>
            <Route path="/admin/apps/:id" element={<AppDetails />} />
          </Routes>
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

const mockApp = (result) => {
  apiClient.get.mockImplementation((url) => {
    if (url === "/apps/7") return result;
    if (url === "/credentials/9") return Promise.resolve({ data: { data: { id: "9", attributes: { key_id: "k", active: false } } } });
    if (url === "/users/2") return Promise.resolve({ data: { data: { id: "2", attributes: { name: "Dev" } } } });
    if (url.startsWith("/analytics/") && url !== "/analytics/proxy-logs-for-app") {
      return Promise.resolve({ data: { labels: [], datasets: [] } });
    }
    return Promise.resolve({ data: { data: [] }, headers: {} });
  });
};

describe("AppDetails Workspaces", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    clearIdentity();
    resetWorkspaceNames();
    appToolAPI.getAppTools.mockResolvedValue({ data: { data: [] } });
    agentService.getAgents.mockResolvedValue({ data: [] });
    agentService.listAgents.mockResolvedValue({ data: [] });
    jest.spyOn(console, "error").mockImplementation(() => {});
  });

  afterEach(() => {
    console.error.mockRestore();
  });

  it("offers Edit, Reset Budget and Approve for an App in the caller's Workspace", async () => {
    mockApp(Promise.resolve({ data: { data: app(2) } }));
    renderDetails();
    expect(await screen.findByRole("button", { name: "Edit app" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Reset Budget" })).toBeInTheDocument();
    expect(await screen.findByRole("button", { name: "Approve this App" })).toBeInTheDocument();
  });

  // midsommar-clean-1obw4: edges bring the App again by themselves.
  it("says a budget reset needs no push", async () => {
    mockApp(Promise.resolve({ data: { data: app(2) } }));
    apiClient.post.mockResolvedValue({ data: {} });
    renderDetails();
    fireEvent.click(await screen.findByRole("button", { name: "Reset Budget" }));
    fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Reset Budget" }));
    expect(await screen.findByText(/you don't need to push a configuration/)).toBeInTheDocument();
    expect(apiClient.post).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("button", { name: "Go to Edge Gateways" })).not.toBeInTheDocument();
  });

  // midsommar-clean-6bg5.10: analytics and proxy logs are global. Without
  // them the page makes no such call (no 403) and hides the sections; an
  // owner the caller may not see (404) is a placeholder, not an error.
  it("makes no analytics or proxy log call without the global permission and shows a hidden owner as a placeholder", async () => {
    mockApp(Promise.resolve({ data: { data: app(2) } }));
    const base = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url, config) =>
      url === "/users/2" ? Promise.reject({ response: { status: 404 } }) : base(url, config),
    );
    renderDetails();
    expect(await screen.findByTestId("app-owner-hidden")).toHaveTextContent("User #2");
    expect(screen.queryByText("Proxy Logs")).not.toBeInTheDocument();
    expect(screen.queryByText("Token Usage")).not.toBeInTheDocument();
    const asked = apiClient.get.mock.calls.map(([url]) => url);
    expect(asked.filter((url) => url.startsWith("/analytics/"))).toEqual([]);
  });

  it.each([
    ["suspended", "Agent suspended", /at least until the agent is reactivated/],
    ["revoked", "Agent revoked", /which is final/],
  ])("shows a %s agent as such, points to the agent and does not offer Approve", async (agentStatus, label, hint) => {
    const agent = app(2);
    Object.assign(agent.attributes, { kind: "agent", agent_status: agentStatus });
    mockApp(Promise.resolve({ data: { data: agent } }));
    renderDetails();
    expect(await screen.findByTestId("app-status")).toHaveTextContent(label);
    const notice = screen.getByTestId("agent-stopped");
    expect(notice).toHaveTextContent(hint);
    expect(within(notice).getByRole("link", { name: "Open the agent" })).toHaveAttribute("href", "/admin/agent-identities/7");
    expect(screen.queryByRole("button", { name: "Approve this App" })).not.toBeInTheDocument();
  });

  // A project's agent that waits for its approval is stored as suspended.
  it("shows an agent that waits for its approval as Awaiting approval, not as suspended", async () => {
    const agent = app(2);
    Object.assign(agent.attributes, {
      kind: "agent",
      agent_status: "suspended",
      managed_by_project: true,
      project_id: 3,
      metadata: { governance_flags: { oauth2_pending_approval: { value: "true" } } },
    });
    mockApp(Promise.resolve({ data: { data: agent } }));
    renderDetails();
    expect(await screen.findByTestId("app-status")).toHaveTextContent("Awaiting approval");
    expect(screen.queryByTestId("agent-stopped")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Approve this App" })).not.toBeInTheDocument();
  });

  // Outside a project the flag does not mean that the agent only waits.
  it.each([
    ["suspended", { agent_status: "suspended" }, "Agent suspended", /at least until the agent is reactivated/],
    ["suspended and switched off", { agent_status: "suspended", is_active: false }, "Disabled", /at least until the agent is reactivated/],
    ["revoked", { agent_status: "revoked" }, "Agent revoked", /which is final/],
    ["revoked in a project", { agent_status: "revoked", managed_by_project: true, project_id: 3 }, "Agent revoked", /which is final/],
  ])("shows an agent with a pending approval as %s", async (_, attributes, label, hint) => {
    const agent = app(2);
    Object.assign(agent.attributes, {
      kind: "agent",
      metadata: { governance_flags: { oauth2_pending_approval: { value: "true" } } },
      ...attributes,
    });
    mockApp(Promise.resolve({ data: { data: agent } }));
    renderDetails();
    expect(await screen.findByTestId("app-status")).toHaveTextContent(label);
    expect(screen.getByTestId("agent-stopped")).toHaveTextContent(hint);
    expect(screen.queryByRole("button", { name: "Approve this App" })).not.toBeInTheDocument();
  });

  it("points from a project's suspended agent to the project", async () => {
    const agent = app(2);
    Object.assign(agent.attributes, { kind: "agent", agent_status: "suspended", managed_by_project: true, project_id: 3 });
    mockApp(Promise.resolve({ data: { data: agent } }));
    renderDetails();
    const notice = await screen.findByTestId("agent-stopped");
    expect(notice).toHaveTextContent(/reactivated there/);
    expect(within(notice).getByRole("link", { name: "Open the project" })).toHaveAttribute("href", "/admin/projects/3");
    expect(within(notice).queryByRole("link", { name: "Open the agent" })).not.toBeInTheDocument();
  });

  it("an App of another Workspace shows no Edit, Reset Budget or Approve", async () => {
    mockApp(Promise.resolve({ data: { data: app(3) } }));
    renderDetails();
    await screen.findByText("App Information");
    await screen.findByText("Credential Information");
    expect(screen.queryByRole("button", { name: "Edit app" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Reset Budget" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Approve this App" })).not.toBeInTheDocument();
  });

  it("a 404 (an App in another Workspace looks missing) renders the not-found panel", async () => {
    mockApp(Promise.reject({ response: { status: 404, data: {} } }));
    renderDetails();
    expect(await screen.findByTestId("admin-not-found")).toBeInTheDocument();
  });
});
