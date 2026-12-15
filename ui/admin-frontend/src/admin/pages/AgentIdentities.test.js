import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../utils/testTheme";
import AgentIdentities from "./AgentIdentities";

// The Agents list (TAS-118): agent Apps paged, filtered and grouped by the
// server; the page only marks where each group starts.

jest.mock("../utils/apiClient", () => ({ __esModule: true, default: { get: jest.fn() } }));
jest.mock("../services/agentIdentityService", () => ({
  ...jest.requireActual("../services/agentIdentityService"),
  listAgentApps: jest.fn(),
}));
jest.mock("../services/projectsService", () => ({ listProjects: jest.fn() }));
let mockEnterprise = false;
jest.mock("../context/EditionContext", () => ({ useIsEnterprise: () => mockEnterprise }));
jest.mock("../components/workspaces/workspaceFields", () => ({
  useWorkspaceFilter: () => ({ workspaceId: "", setWorkspaceId: jest.fn(), params: {} }),
  WorkspaceFilter: () => null,
}));
const mockNavigate = jest.fn();
jest.mock("react-router-dom", () => ({ ...jest.requireActual("react-router-dom"), useNavigate: () => mockNavigate }));

const apiClient = require("../utils/apiClient").default;
const { listAgentApps } = require("../services/agentIdentityService");
const { listProjects } = require("../services/projectsService");

const agent = (id, attributes) => ({
  id: String(id),
  attributes: { name: `agent-${id}`, kind: "agent", user_id: 2, agent_status: "active", ...attributes },
});

const page = (data, totalCount = data.length, totalPages = 1) => Promise.resolve({ data, totalCount, totalPages });

const renderList = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <AgentIdentities />
      </MemoryRouter>
    </ThemeProvider>
  );

const lastParams = () => listAgentApps.mock.calls[listAgentApps.mock.calls.length - 1][0];

const choose = async (label, option) => {
  fireEvent.mouseDown(screen.getByLabelText(label));
  fireEvent.click(await screen.findByRole("option", { name: option }));
};

beforeEach(() => {
  jest.clearAllMocks();
  mockEnterprise = false;
  apiClient.get.mockResolvedValue({ data: { data: [{ id: 2, attributes: { name: "Alice" } }] } });
  listProjects.mockResolvedValue({ data: [{ id: 4, attributes: { name: "Payments" } }], meta: {} });
});

describe("AgentIdentities", () => {
  it("lists agent Apps grouped by agent type, sorted by the server", async () => {
    listAgentApps.mockReturnValue(
      page([
        agent(1, { agent_type: "coding" }),
        agent(2, { agent_type: "coding", agent_status: "suspended" }),
        agent(3, { agent_type: "support", min_assurance: "jwt" }),
      ])
    );
    renderList();

    expect(await screen.findByText("agent-1")).toBeInTheDocument();
    expect(lastParams()).toMatchObject({ sort: "agent_type", page: 1, page_size: 25 });
    expect(screen.getByTestId("group-1")).toHaveTextContent("coding");
    expect(screen.queryByTestId("group-2")).not.toBeInTheDocument();
    expect(screen.getByTestId("group-3")).toHaveTextContent("support");
    expect(within(screen.getByTestId("agent-row-2")).getByText("suspended")).toBeInTheDocument();
    expect(within(screen.getByTestId("agent-row-3")).getByText("jwt")).toBeInTheDocument();
    await waitFor(() => expect(within(screen.getByTestId("agent-row-1")).getByText("Alice")).toBeInTheDocument());
    // Projects are Enterprise: no project column or filter here.
    expect(screen.queryByLabelText("Project")).not.toBeInTheDocument();
    expect(listProjects).not.toHaveBeenCalled();

    fireEvent.click(screen.getByText("agent-3"));
    expect(mockNavigate).toHaveBeenCalledWith("/admin/agent-identities/3");
  });

  it("sends the filters and goes back to page 1", async () => {
    listAgentApps.mockReturnValue(page([agent(1, { agent_type: "coding" })]));
    renderList();
    await screen.findByText("agent-1");

    await choose("Status", "suspended");
    await waitFor(() => expect(lastParams()).toMatchObject({ agent_status: "suspended", page: 1 }));
    await choose("Min assurance", "attested");
    await waitFor(() => expect(lastParams()).toMatchObject({ agent_status: "suspended", min_assurance: "attested" }));
    await choose("Owner", "Alice");
    await waitFor(() => expect(lastParams()).toMatchObject({ user_id: "2" }));
    fireEvent.change(screen.getByRole("textbox", { name: "Agent type" }), { target: { value: "coding" } });
    await waitFor(() => expect(lastParams()).toMatchObject({ agent_type: "coding" }));

    await choose("Group by", "No grouping");
    await waitFor(() => expect(lastParams()).toMatchObject({ sort: "name" }));
    expect(screen.queryByTestId("group-1")).not.toBeInTheDocument();
  });

  it("groups by project in the Enterprise Edition and pages 200 agents", async () => {
    mockEnterprise = true;
    const rows = Array.from({ length: 25 }, (_, i) => agent(i + 1, { project_id: i < 20 ? 4 : null }));
    listAgentApps.mockReturnValue(page(rows, 200, 8));
    renderList();
    await screen.findByText("agent-1");

    await choose("Group by", "Project");
    await waitFor(() => expect(lastParams()).toMatchObject({ sort: "project_id", page: 1 }));
    await waitFor(() => expect(screen.getByTestId("group-1")).toHaveTextContent("Payments"));
    expect(screen.getByTestId("group-21")).toHaveTextContent("No project");
    expect(within(screen.getByTestId("agent-row-1")).getAllByText("Payments")).toHaveLength(2);

    fireEvent.click(screen.getByRole("button", { name: "Go to page 2" }));
    await waitFor(() => expect(lastParams()).toMatchObject({ sort: "project_id", page: 2, page_size: 25 }));
    fireEvent.click(screen.getByRole("button", { name: "Go to page 8" }));
    await waitFor(() => expect(lastParams()).toMatchObject({ page: 8 }));
  });

  it("shows the server's refusal", async () => {
    listAgentApps.mockRejectedValue({ response: { data: { errors: [{ detail: "agent_status must be active, suspended or revoked" }] } } });
    renderList();
    expect(await screen.findByRole("alert")).toHaveTextContent("agent_status must be active");
  });
});
