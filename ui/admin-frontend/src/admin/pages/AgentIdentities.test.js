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
  getAppActivity: jest.fn(),
}));
let mockGranted = () => true;
jest.mock("../context/PermissionsContext", () => ({ usePermissions: () => ({ can: (p) => mockGranted(p) }) }));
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
const { listAgentApps, getAppActivity } = require("../services/agentIdentityService");
const { P } = require("../rbac/permissions");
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
  mockGranted = () => true;
  getAppActivity.mockResolvedValue({ byId: {}, lastSeenShown: true });
  apiClient.get.mockResolvedValue({ data: { data: [{ id: 2, attributes: { name: "Alice" } }] } });
  listProjects.mockResolvedValue({ data: [{ id: 4, attributes: { name: "Payments" } }], meta: {} });
});

describe("AgentIdentities", () => {
  it("lists agent Apps grouped by agent type, sorted by the server", async () => {
    listAgentApps.mockReturnValue(
      page([
        agent(1, { agent_type: "coding" }),
        agent(2, { agent_type: "coding", agent_status: "suspended" }),
        agent(3, { agent_type: "support" }),
      ])
    );
    renderList();

    expect(await screen.findByText("agent-1")).toBeInTheDocument();
    expect(lastParams()).toMatchObject({ sort: "agent_type", page: 1, page_size: 25 });
    expect(screen.getByTestId("group-1")).toHaveTextContent("coding");
    expect(screen.queryByTestId("group-2")).not.toBeInTheDocument();
    expect(screen.getByTestId("group-3")).toHaveTextContent("support");
    expect(within(screen.getByTestId("agent-row-2")).getByText("suspended")).toBeInTheDocument();
    await waitFor(() => expect(within(screen.getByTestId("agent-row-1")).getByText("Alice")).toBeInTheDocument());
    // Projects and assurance are Enterprise: no column, filter or text here.
    expect(screen.queryByLabelText("Project")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Min assurance")).not.toBeInTheDocument();
    expect(document.body).not.toHaveTextContent(/assurance|project/i);
    expect(listProjects).not.toHaveBeenCalled();

    fireEvent.click(screen.getByText("agent-3"));
    expect(mockNavigate).toHaveBeenCalledWith("/admin/agent-identities/3");
  });

  it("shows and filters agents that await approval as neither active nor suspended", async () => {
    listAgentApps.mockReturnValue(
      page([
        agent(1, { awaiting_approval: true }),
        agent(2, { awaiting_approval: true, agent_status: "suspended", managed_by_project: true }),
        agent(3),
      ])
    );
    renderList();
    await screen.findByText("agent-1");
    for (const [id, text] of [[1, "Awaiting approval"], [2, "Awaiting approval"], [3, "active"]]) {
      const row = within(screen.getByTestId(`agent-row-${id}`));
      expect(row.getByText(text)).toBeInTheDocument();
      expect(row.queryAllByText(/^(active|suspended|Awaiting approval)$/)).toHaveLength(1);
    }
    await choose("Status", "Awaiting approval");
    await waitFor(() => expect(lastParams()).toMatchObject({ agent_status: "awaiting_approval", page: 1 }));
  });

  it("names the client that awaits approval in full, hidden characters shown, and no approved one", async () => {
    const client = { approval_status: "pending", origin: "wag", issuer: { id: 1, name: "IdP", slug: "idp" }, tenant_id: "https://idp/", client_id: "agent\u202e-1" };
    listAgentApps.mockReturnValue(page([agent(1, { token_client: client }), agent(2, { token_client: { ...client, approval_status: "approved" } })]));
    renderList();
    const row = within(await screen.findByTestId("agent-row-1"));
    expect(row.getByTestId("token-client-identity")).toHaveTextContent("Agent (sub): agentbidi control RLO U+202E-1Issuer: IdP (idp)Tenant: https://idp/");
    expect(within(screen.getByTestId("agent-row-2")).queryByTestId("token-client-identity")).not.toBeInTheDocument();
  });

  it("shows no agent as active while its App is switched off", async () => {
    listAgentApps.mockReturnValue(
      page([
        agent(1, { is_active: false }),
        agent(2, { is_active: false, agent_status: "suspended" }),
        agent(3, { is_active: false, awaiting_approval: true }),
      ])
    );
    renderList();
    expect(await screen.findByText("App switched off")).toBeInTheDocument();
    expect(screen.getByText("suspended")).toBeInTheDocument();
    expect(screen.getByText("Awaiting approval")).toBeInTheDocument();
    expect(screen.queryByText("active")).not.toBeInTheDocument();
  });

  it("sends the filters and goes back to page 1", async () => {
    mockEnterprise = true;
    listAgentApps.mockReturnValue(page([agent(1, { agent_type: "coding", min_assurance: "jwt" })]));
    renderList();
    await screen.findByText("agent-1");
    expect(screen.getByRole("columnheader", { name: "Min assurance" })).toBeInTheDocument();
    expect(within(screen.getByTestId("agent-row-1")).getByText("jwt")).toBeInTheDocument();
    expect(screen.getByText(/a minimum identity assurance and the identities/)).toBeInTheDocument();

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
    // Spend and last seen: one call per page with that page's ids, never one per row.
    for (const [ids] of getAppActivity.mock.calls) expect(ids).toHaveLength(25);
    expect(getAppActivity.mock.calls.length).toBeLessThanOrEqual(listAgentApps.mock.calls.length);
    fireEvent.click(screen.getByRole("button", { name: "Go to page 8" }));
    await waitFor(() => expect(lastParams()).toMatchObject({ page: 8 }));
  });

  it("shows the server's refusal", async () => {
    listAgentApps.mockRejectedValue({ response: { data: { errors: [{ detail: "agent_status must be active, suspended or revoked" }] } } });
    renderList();
    expect(await screen.findByRole("alert")).toHaveTextContent("agent_status must be active");
  });

  it("shows allocation, spend and last seen from one call for the page", async () => {
    mockEnterprise = true;
    listAgentApps.mockReturnValue(page([agent(1, { monthly_budget: 50 }), agent(2, {}), agent(3, { monthly_budget: 10 })]));
    getAppActivity.mockResolvedValue({
      byId: {
        1: { app_id: 1, current_usage: 12.5, percentage: 25, last_seen: "2026-12-14T09:30:00Z" },
        2: { app_id: 2, current_usage: 0, percentage: null, last_seen: null },
      },
      lastSeenShown: true,
    });
    renderList();
    await screen.findByText("agent-1");

    await waitFor(() => expect(screen.getByTestId("agent-spend-1")).toHaveTextContent("$12.50 (25%)"));
    expect(getAppActivity).toHaveBeenCalledTimes(1);
    expect(getAppActivity).toHaveBeenCalledWith(["1", "2", "3"]);
    expect(screen.getByTestId("agent-allocation-1")).toHaveTextContent("$50.00");
    expect(screen.getByTestId("agent-allocation-2")).toHaveTextContent("No limit");
    expect(screen.getByTestId("agent-spend-2")).toHaveTextContent("$0.00");
    expect(screen.getByTestId("agent-spend-2")).not.toHaveTextContent("%");
    expect(screen.getByTestId("agent-last-seen-1")).toHaveTextContent(new Date("2026-12-14T09:30:00Z").toLocaleString());
    expect(screen.getByTestId("agent-last-seen-2")).toHaveTextContent("Not in the last 90 days");
    // An App the server left out (not visible to the caller) shows no figures.
    expect(screen.getByTestId("agent-spend-3")).toHaveTextContent("-");
    expect(screen.getByTestId("agent-last-seen-3")).toHaveTextContent("-");
  });

  // Spend and allocation are in the period's currency; a period that mixes
  // currencies lists each and shows no share (znqr.150).
  it("shows spend and allocation in the period's currency", async () => {
    mockEnterprise = true;
    listAgentApps.mockReturnValue(
      page([agent(1, { monthly_budget: 50 }), agent(2, { monthly_budget: 50 }), agent(3, { monthly_budget: 50 })])
    );
    getAppActivity.mockResolvedValue({
      byId: {
        1: { app_id: 1, current_usage: 12.5, percentage: 25, currency: "USD", last_seen: null },
        2: { app_id: 2, current_usage: 12.5, percentage: 25, currency: "EUR", last_seen: null },
        3: { app_id: 3, current_usage: 0, percentage: 0, mixed_currency_spend: { USD: 1, EUR: 2 }, last_seen: null },
      },
      lastSeenShown: true,
    });
    renderList();
    await screen.findByText("agent-1");

    await waitFor(() => expect(screen.getByTestId("agent-spend-1")).toHaveTextContent("$12.50 (25%)"));
    expect(screen.getByTestId("agent-allocation-1")).toHaveTextContent("$50.00");
    expect(screen.getByTestId("agent-spend-2")).toHaveTextContent("EUR 12.50 (25%)");
    expect(screen.getByTestId("agent-allocation-2")).toHaveTextContent("EUR 50.00");
    expect(screen.getByTestId("agent-spend-3")).toHaveTextContent("EUR 2.00, USD 1.00 (mixed currencies)");
    expect(screen.getByTestId("agent-spend-3")).not.toHaveTextContent("%");
    expect(screen.getByTestId("agent-spend-3")).not.toHaveTextContent("$");
  });

  it("shows no allocation or spend in the Community Edition, but last seen", async () => {
    listAgentApps.mockReturnValue(page([agent(1, { monthly_budget: 75 })]));
    getAppActivity.mockResolvedValue({
      byId: { 1: { app_id: 1, current_usage: 0, percentage: 0, last_seen: "2026-12-14T09:30:00Z" } },
      lastSeenShown: true,
    });
    renderList();
    await waitFor(() =>
      expect(screen.getByTestId("agent-last-seen-1")).toHaveTextContent(new Date("2026-12-14T09:30:00Z").toLocaleString())
    );
    expect(screen.getByRole("columnheader", { name: /Last seen/ })).toBeInTheDocument();
    expect(screen.getByLabelText("About last seen")).toBeInTheDocument();
    expect(screen.queryByText("Allocation")).not.toBeInTheDocument();
    expect(screen.queryByText("Spend this period")).not.toBeInTheDocument();
    expect(screen.queryByText(/\$/)).not.toBeInTheDocument();
  });

  it("hides last seen without proxy-logs read, and spend without analytics read", async () => {
    mockEnterprise = true;
    listAgentApps.mockReturnValue(page([agent(1, { monthly_budget: 50 })]));
    getAppActivity.mockResolvedValue({ byId: { 1: { app_id: 1, current_usage: 3, percentage: 6, last_seen: null } }, lastSeenShown: false });
    const { unmount } = renderList();
    await waitFor(() => expect(screen.getByTestId("agent-spend-1")).toHaveTextContent("$3.00 (6%)"));
    expect(screen.queryByText("Last seen")).not.toBeInTheDocument();
    unmount();

    mockGranted = (p) => p !== P.ANALYTICS_READ;
    getAppActivity.mockClear();
    renderList();
    await screen.findByText("agent-1");
    expect(screen.getByTestId("agent-allocation-1")).toHaveTextContent("$50.00");
    expect(screen.queryByText("Spend this period")).not.toBeInTheDocument();
    expect(screen.queryByText("Last seen")).not.toBeInTheDocument();
    expect(getAppActivity).not.toHaveBeenCalled();
  });

  it("offers Add agent to callers who may write Apps", async () => {
    listAgentApps.mockReturnValue(page([agent(1)]));
    const { unmount } = renderList();
    fireEvent.click(await screen.findByRole("button", { name: "Add agent" }));
    expect(mockNavigate).toHaveBeenCalledWith("/admin/agent-identities/new");
    unmount();

    mockGranted = (p) => p !== P.APPS_WRITE;
    renderList();
    await screen.findByText("agent-1");
    expect(screen.queryByRole("button", { name: "Add agent" })).not.toBeInTheDocument();
  });
});
