import React from "react";
import { cleanup, render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import testTheme from "../utils/testTheme";
import RouteSnackbar from "../../components/common/RouteSnackbar";
import AgentIdentityDetail, { actionsFor } from "./AgentIdentityDetail";

// One agent (TAS-118): details, spend and last seen from the App's
// analytics, suspend / reactivate / revoke behind a confirmation, and the
// identity bindings editor (key only in the Community Edition).

jest.mock("../utils/apiClient", () => ({ __esModule: true, default: { get: jest.fn(), post: jest.fn() } }));
jest.mock("../services/agentIdentityService", () => ({
  ...jest.requireActual("../services/agentIdentityService"),
  getAgentApp: jest.fn(),
  setAgentStatus: jest.fn(),
  approveAgentKey: jest.fn(),
  updateAgent: jest.fn(),
  getBudgetUsage: jest.fn(),
  getLastSeen: jest.fn(),
  listBindings: jest.fn(),
  createBinding: jest.fn(),
  deleteBinding: jest.fn(),
}));
let mockEnterprise = false;
jest.mock("../context/EditionContext", () => ({ useIsEnterprise: () => mockEnterprise }));
let mockGranted = () => true;
let mockFullAdmin = false;
jest.mock("../context/PermissionsContext", () => ({ usePermissions: () => ({ can: (p) => mockGranted(p), isFullAdmin: mockFullAdmin, isAdmin: true }) }));
jest.mock("../components/workspaces/workspaceFields", () => ({
  useWorkspaceAccess: () => ({ canOn: (_ws, p) => mockGranted(p), canAnywhere: (p) => mockGranted(p) }),
}));

const apiClient = require("../utils/apiClient").default;
const svc = require("../services/agentIdentityService");

const agent = (attributes = {}) => ({
  id: "9",
  attributes: {
    name: "release-bot",
    kind: "agent",
    user_id: 2,
    credential_id: 31,
    agent_type: "coding",
    agent_status: "active",
    min_assurance: "jwt",
    workspace_id: 0,
    ...attributes,
  },
});

const renderDetail = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={["/admin/agent-identities/9"]}>
        <Routes>
          <Route path="/admin/agent-identities/:id" element={<AgentIdentityDetail />} />
          <Route path="/admin/agent-identities" element={<span>the agents list</span>} />
        </Routes>
        <RouteSnackbar />
      </MemoryRouter>
    </ThemeProvider>
  );

beforeEach(() => {
  jest.clearAllMocks();
  mockEnterprise = false;
  mockGranted = () => true;
  svc.getAgentApp.mockResolvedValue(agent());
  svc.getBudgetUsage.mockResolvedValue({ current_usage: 12.5, monthly_budget: 50, percentage: 25 });
  svc.getLastSeen.mockResolvedValue("2026-12-14T09:30:00Z");
  svc.listBindings.mockResolvedValue([{ id: 1, kind: "key", value: "31", approval_status: "approved" }]);
  apiClient.get.mockImplementation((url) => {
    if (url === "/users/2") return Promise.resolve({ data: { data: { attributes: { name: "Alice" } } } });
    if (url === "/projects/4") return Promise.resolve({ data: { data: { attributes: { name: "Payments" } } } });
    if (url === "/token-auth/issuers") return Promise.resolve({ data: { data: [{ id: 3, name: "Entra" }] } });
    // No client is bound to the App.
    if (url === "/apps/9/token-binding") return Promise.reject({ response: { status: 404 } });
    return Promise.reject(new Error(url));
  });
});

const dialog = () => screen.getByTestId("agent-status-dialog");

const cleanupAndRender = (setup) => {
  cleanup();
  setup();
  renderDetail();
};

describe("AgentIdentityDetail", () => {
  it("offers the actions the status allows; revoked is final", () => {
    expect(actionsFor("active")).toEqual(["suspend", "revoke"]);
    expect(actionsFor("suspended")).toEqual(["reactivate", "revoke"]);
    expect(actionsFor("revoked")).toEqual([]);
    expect(actionsFor("active", true)).toEqual([]);
    expect(actionsFor("suspended", true)).toEqual([]);
  });

  // An agent that awaits approval is stored as active (a user's) or suspended
  // (a project's), and is neither: it is approved or rejected.
  describe("awaiting approval", () => {
    const inApprovals = { governance_flags: { oauth2_pending_approval: { value: "awaiting approval" } } };
    const waiting = (attributes) => agent({ awaiting_approval: true, ...attributes });
    const statusActions = () => screen.queryByRole("button", { name: /Suspend|Reactivate|Revoke|Block resume/ });

    it("approves an agent with a generated key by switching the key on", async () => {
      svc.getAgentApp.mockResolvedValueOnce(waiting()).mockResolvedValue(agent());
      svc.approveAgentKey.mockResolvedValue({});
      renderDetail();
      expect(await screen.findByText("Awaiting approval")).toBeInTheDocument();
      expect(screen.queryByText("active")).not.toBeInTheDocument();
      expect(statusActions()).not.toBeInTheDocument();
      fireEvent.click(screen.getByRole("button", { name: "Approve" }));
      expect(await screen.findByText("active")).toBeInTheDocument();
      expect(svc.approveAgentKey).toHaveBeenCalledWith("9");
      expect(screen.queryByTestId("agent-key-pending")).not.toBeInTheDocument();
      expect(screen.getByText(/^Agent approved\./)).toBeInTheDocument();
    });

    it("rejects an agent with a generated key by revoking it, once confirmed", async () => {
      svc.getAgentApp.mockResolvedValue(waiting());
      svc.setAgentStatus.mockResolvedValue({ app: agent({ agent_status: "revoked" }), warnings: [] });
      renderDetail();
      fireEvent.click(await screen.findByRole("button", { name: "Reject" }));
      expect(svc.setAgentStatus).not.toHaveBeenCalled();
      expect(dialog()).toHaveTextContent(/revokes the agent permanently/);
      expect(dialog()).toHaveTextContent(/choose Approve, which switches the key on again/);
      fireEvent.click(within(dialog()).getByRole("button", { name: "Reject" }));
      expect(await screen.findByText("revoked")).toBeInTheDocument();
      expect(svc.setAgentStatus).toHaveBeenCalledWith("9", "revoke");
    });

    it.each([
      ["a user's agent", {}, "active", "Reject and delete", "the agents list", "Agent rejected and deleted", null],
      ["a project's agent", { managed_by_project: true, owner_type: "project", project_id: 4 }, "suspended", "Reject and revoke", "revoked", "Agent rejected.", null],
      ["an agent that uses Workload Authorization Grants", {}, "active", "Reject and revoke", "revoked", "Agent rejected.", { origin: "wag", client_id: "agent-1", tenant_id: "t1", approval_status: "pending", auto_provisioned: true }],
    ])("approves and rejects %s in the token approvals", async (_, attributes, status, rejectLabel, afterReject, notice, client) => {
      mockEnterprise = true;
      const pending = waiting({ ...attributes, agent_status: status, metadata: inApprovals });
      if (client) {
        const get = apiClient.get.getMockImplementation();
        apiClient.get.mockImplementation((url) => (url === "/apps/9/token-binding" ? Promise.resolve({ data: { data: client } }) : get(url)));
      }
      apiClient.post.mockResolvedValue({});
      svc.getAgentApp.mockResolvedValueOnce(pending).mockResolvedValue(agent(attributes));
      renderDetail();
      fireEvent.click(await screen.findByRole("button", { name: "Approve" }));
      expect(await screen.findByText("active")).toBeInTheDocument();
      expect(apiClient.post).toHaveBeenCalledWith("/apps/9/token-binding/approve");
      expect(screen.getByText(/^Agent approved\./)).toBeInTheDocument();

      cleanupAndRender(() => svc.getAgentApp.mockResolvedValueOnce(pending).mockResolvedValue(agent({ ...attributes, agent_status: "revoked" })));
      expect(await screen.findByText("Awaiting approval")).toBeInTheDocument();
      expect(screen.queryByText(status)).not.toBeInTheDocument();
      expect(statusActions()).not.toBeInTheDocument();
      fireEvent.click(await screen.findByRole("button", { name: "Reject" }));
      expect(await screen.findByText("Reject this agent?")).toBeInTheDocument();
      fireEvent.click(await screen.findByRole("button", { name: rejectLabel }));
      await waitFor(() => expect(apiClient.post).toHaveBeenCalledWith("/apps/9/token-binding/reject"));
      expect(await screen.findByText(afterReject)).toBeInTheDocument();
      expect(await screen.findByText(notice)).toBeInTheDocument();
      expect(svc.approveAgentKey).not.toHaveBeenCalled();
    });

    it("shows why an approval was refused", async () => {
      svc.getAgentApp.mockResolvedValue(waiting());
      svc.approveAgentKey.mockRejectedValue({ response: { data: { errors: [{ detail: "a project is required" }] } } });
      renderDetail();
      fireEvent.click(await screen.findByRole("button", { name: "Approve" }));
      expect(await screen.findByText("a project is required")).toBeInTheDocument();
    });

    it.each([
      ["write", "apps:publish", ["Edit agent"]],
      ["publish", "apps:write", ["Reject"]],
    ])("does not offer to approve a generated key with the %s permission only", async (_, missing, offered) => {
      svc.getAgentApp.mockResolvedValue(waiting());
      mockGranted = (p) => p !== missing;
      renderDetail();
      expect(await screen.findByTestId("agent-key-pending")).toBeInTheDocument();
      offered.forEach((name) => expect(screen.getByRole("button", { name })).toBeInTheDocument());
      expect(screen.queryByRole("button", { name: "Approve" })).not.toBeInTheDocument();
    });

    it("offers what the caller may do", async () => {
      svc.getAgentApp.mockResolvedValue(waiting());
      mockGranted = (p) => !["apps:publish", "apps:write"].includes(p);
      renderDetail();
      expect(await screen.findByTestId("agent-key-pending")).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: /Approve|Reject/ })).not.toBeInTheDocument();
    });

    it("says that an agent suspended before its approval still awaits it once reactivated", async () => {
      svc.getAgentApp.mockResolvedValue(agent({ agent_status: "suspended" }));
      svc.setAgentStatus.mockResolvedValue({ app: waiting(), warnings: [] });
      renderDetail();
      fireEvent.click(await screen.findByRole("button", { name: "Reactivate" }));
      fireEvent.click(within(dialog()).getByRole("button", { name: "Reactivate" }));
      expect(await screen.findByText("The suspension is lifted. The agent still awaits approval.")).toBeInTheDocument();
      expect(screen.getByText("Awaiting approval")).toBeInTheDocument();
      expect(screen.queryByText("active")).not.toBeInTheDocument();
      expect(svc.getAgentApp).toHaveBeenCalledTimes(1);
    });

    it("decides a project's agent in the token approvals even without the flag", async () => {
      mockEnterprise = true;
      svc.getAgentApp.mockResolvedValue(waiting({ managed_by_project: true, owner_type: "project", project_id: 4, agent_status: "suspended" }));
      renderDetail();
      expect(await screen.findByTestId("token-client-pending")).toBeInTheDocument();
      expect(screen.queryByTestId("agent-key-pending")).not.toBeInTheDocument();
    });

    it("no longer names a pending SPIFFE ID once it is removed", async () => {
      mockEnterprise = true;
      const id = "spiffe://example.org/gone";
      svc.getAgentApp.mockResolvedValue(waiting({ metadata: inApprovals }));
      svc.listBindings.mockResolvedValue([{ id: 8, kind: "spiffe", value: id, approval_status: "pending" }]);
      svc.deleteBinding.mockImplementation(async () => svc.listBindings.mockResolvedValue([]));
      renderDetail();
      await waitFor(() => expect(screen.getByTestId("token-client-pending")).toHaveTextContent(id));
      fireEvent.click(await screen.findByRole("button", { name: `Remove ${id}` }));
      fireEvent.click(await screen.findByRole("button", { name: "Remove" }));
      await waitFor(() => expect(screen.getByTestId("token-client-pending")).toHaveTextContent(/no longer pending/));
      expect(screen.getByTestId("token-client-pending")).not.toHaveTextContent(id);
      // Reachable again once the dialog has closed.
      expect(await screen.findByRole("button", { name: "Approve" })).toBeEnabled();
    });

    it("asks for no approval once the removal of the SPIFFE ID leaves nothing to approve", async () => {
      mockEnterprise = true;
      const id = "spiffe://example.org/gone";
      svc.getAgentApp.mockResolvedValue(waiting({ is_active: false, metadata: inApprovals }));
      svc.listBindings.mockResolvedValue([{ id: 8, kind: "spiffe", value: id, approval_status: "pending" }]);
      svc.deleteBinding.mockImplementation(async () => {
        svc.listBindings.mockResolvedValue([]);
        svc.getAgentApp.mockResolvedValue(agent({ is_active: false, metadata: inApprovals }));
      });
      renderDetail();
      expect(await screen.findByTestId("token-client-pending")).toBeInTheDocument();
      fireEvent.click(await screen.findByRole("button", { name: `Remove ${id}` }));
      fireEvent.click(await screen.findByRole("button", { name: "Remove" }));
      // Its App is still off, so it is not shown as active.
      expect(await screen.findByText("App switched off")).toBeInTheDocument();
      expect(screen.queryByText("active")).not.toBeInTheDocument();
      expect(screen.queryByTestId("token-client-pending")).not.toBeInTheDocument();
    });

    it("offers no decision when the client that awaits it cannot be loaded", async () => {
      mockEnterprise = true;
      svc.getAgentApp.mockResolvedValue(waiting({ metadata: inApprovals }));
      apiClient.get.mockImplementation((url) =>
        Promise.reject(url === "/apps/9/token-binding" ? { response: { status: 500, data: { errors: [{ detail: "database is down" }] } } } : new Error(url))
      );
      renderDetail();
      expect(await screen.findByTestId("token-client-load-error")).toHaveTextContent("database is down");
      expect(screen.queryByRole("button", { name: /Approve|Reject/ })).not.toBeInTheDocument();
    });

    it("still awaits approval after an edit", async () => {
      svc.getAgentApp.mockResolvedValue(waiting());
      svc.updateAgent.mockResolvedValue(waiting({ agent_type: "support" }));
      renderDetail();
      fireEvent.click(await screen.findByRole("button", { name: "Edit agent" }));
      fireEvent.change(screen.getByTestId("agent-type"), { target: { value: "support" } });
      fireEvent.click(within(screen.getByTestId("agent-edit-dialog")).getByRole("button", { name: "Save" }));
      expect(await screen.findByText("support")).toBeInTheDocument();
      expect(screen.getByText("Awaiting approval")).toBeInTheDocument();
      expect(screen.getByTestId("agent-key-pending")).toBeInTheDocument();
    });
  });

  // Spend and allocation are in the period's currency; a period that mixes
  // currencies lists each and shows no share (znqr.150).
  it.each([
    ["USD", { current_usage: 12.5, monthly_budget: 50, percentage: 25, currency: "USD" }, "$12.50 of $50.00 (25%)"],
    ["EUR", { current_usage: 12.5, monthly_budget: 50, percentage: 25, currency: "EUR" }, "EUR 12.50 of EUR 50.00 (25%)"],
    [
      "mixed currencies",
      { current_usage: 0, monthly_budget: 50, percentage: 0, mixed_currency_spend: { USD: 1, EUR: 2 } },
      "EUR 2.00, USD 1.00 (mixed currencies) of $50.00",
    ],
  ])("shows spend in the period's currency: %s", async (_, usage, text) => {
    mockEnterprise = true;
    svc.getBudgetUsage.mockResolvedValue(usage);
    renderDetail();
    await waitFor(() => expect(screen.getByTestId("agent-spend")).toHaveTextContent(text));
    // A share only when the period is in one currency.
    expect(screen.getByTestId("agent-spend").textContent.includes("%")).toBe(!usage.mixed_currency_spend);
  });

  it("shows the agent and when it was last seen, and no spend in the Community Edition", async () => {
    renderDetail();
    expect(await screen.findByText("release-bot")).toBeInTheDocument();
    expect(await screen.findByText("Alice")).toBeInTheDocument();
    expect(screen.getByText("coding")).toBeInTheDocument();
    expect(screen.getByText("jwt")).toBeInTheDocument();
    await waitFor(() => expect(screen.getByTestId("agent-last-seen")).toHaveTextContent(new Date("2026-12-14T09:30:00Z").toLocaleString()));
    expect(screen.queryByText("Spend this period")).not.toBeInTheDocument();
    expect(svc.getBudgetUsage).not.toHaveBeenCalled();
    expect(svc.getLastSeen).toHaveBeenCalledWith("9");
    expect(screen.getByRole("link", { name: "App details and recent requests" })).toHaveAttribute("href", "/admin/apps/9");
    // Traces and projects are Enterprise.
    expect(screen.queryByRole("link", { name: "Traces" })).not.toBeInTheDocument();
    expect(screen.queryByText("Project")).not.toBeInTheDocument();
  });

  it("shows the effective permissions panel only to callers who may read users", async () => {
    renderDetail();
    expect(await screen.findByTestId("agent-effective-permissions")).toBeInTheDocument();
    cleanupAndRender(() => {
      mockGranted = (p) => p !== "users:read";
    });
    await screen.findByText("release-bot");
    expect(screen.queryByTestId("agent-effective-permissions")).not.toBeInTheDocument();
  });

  it("says when the agent has not been seen, and hides analytics without permission", async () => {
    svc.getLastSeen.mockResolvedValue(null);
    renderDetail();
    await waitFor(() => expect(screen.getByTestId("agent-last-seen")).toHaveTextContent("Not in the last 90 days"));

    mockGranted = (p) => !["analytics:read", "proxy-logs:read"].includes(p);
    svc.getBudgetUsage.mockClear();
    svc.getLastSeen.mockClear();
    renderDetail();
    await screen.findAllByText("release-bot");
    expect(svc.getBudgetUsage).not.toHaveBeenCalled();
    expect(svc.getLastSeen).not.toHaveBeenCalled();

    // Last seen comes from the analytics activity: proxy-log read alone
    // does not show it.
    svc.getLastSeen.mockClear();
    cleanupAndRender(() => {
      mockGranted = (p) => p !== "analytics:read";
    });
    await screen.findByText("release-bot");
    expect(svc.getLastSeen).not.toHaveBeenCalled();
    expect(screen.queryByTestId("agent-last-seen")).not.toBeInTheDocument();
  });

  it("blocks the owner's resume of an agent the owner suspended", async () => {
    const held = { governance_flags: { agent_suspended_by_admin: { value: "true" } } };
    svc.getAgentApp.mockResolvedValue(agent({ agent_status: "suspended" }));
    svc.setAgentStatus.mockResolvedValue({ app: agent({ agent_status: "suspended", metadata: held }), warnings: [] });
    renderDetail();
    fireEvent.click(await screen.findByRole("button", { name: "Block resume" }));
    fireEvent.click(within(dialog()).getByRole("button", { name: "Block resume" }));
    await waitFor(() => expect(svc.setAgentStatus).toHaveBeenCalledWith("9", "suspend"));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Block resume" })).not.toBeInTheDocument());
    expect(await screen.findByRole("button", { name: "Reactivate" })).toBeInTheDocument();
  });

  it("does not offer it on a project's agent", async () => {
    svc.getAgentApp.mockResolvedValue(agent({ agent_status: "suspended", managed_by_project: true }));
    renderDetail();
    expect(await screen.findByText("suspended")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Block resume" })).not.toBeInTheDocument();
  });

  it("suspends after confirmation and shows the new status", async () => {
    svc.setAgentStatus.mockResolvedValue({ app: agent({ agent_status: "suspended" }), warnings: [] });
    renderDetail();
    fireEvent.click(await screen.findByRole("button", { name: "Suspend" }));
    expect(svc.setAgentStatus).not.toHaveBeenCalled();
    expect(within(dialog()).getByText(/Calls made as this agent are refused/)).toBeInTheDocument();
    fireEvent.click(within(dialog()).getByRole("button", { name: "Suspend" }));

    await waitFor(() => expect(svc.setAgentStatus).toHaveBeenCalledWith("9", "suspend"));
    expect(await screen.findByText("suspended")).toBeInTheDocument();
    expect(await screen.findByText(/Agent suspended\. Connected Microgateways refuse its calls within seconds, without a push/)).toBeInTheDocument();
    expect(await screen.findByRole("button", { name: "Reactivate" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Suspend" })).not.toBeInTheDocument();
  });

  it("says when a Tyk key of the agent may still be on", async () => {
    const warning = "The App's Tyk key on Prod may still be on. AI Studio tries again with every sync: 403";
    svc.setAgentStatus.mockResolvedValue({ app: agent({ agent_status: "suspended" }), warnings: [warning] });
    renderDetail();
    fireEvent.click(await screen.findByRole("button", { name: "Suspend" }));
    fireEvent.click(within(dialog()).getByRole("button", { name: "Suspend" }));
    expect(await screen.findByTestId("agent-key-warning")).toHaveTextContent(warning);
  });

  // znqr.46: suspending or revoking in Studio does not reach MCP servers an
  // IdP or something outside Studio governs; both dialogs say so, with the
  // same text, and claim nothing.
  const mixedServers = [
    { id: 1, name: "Key MCP", governance: { mode: "studio" } },
    { id: 2, name: "IdP MCP", governance: { mode: "idp", issuers: ["https://login.example.com/tenant", "urn:corp"] } },
    { id: 3, name: "Open MCP", governance: { mode: "external" } },
    // .280: an API key Studio does not mint reads external, so it is listed.
    { id: 4, name: "Platform key MCP", auth_mode: "auth_token", brokerable: false, governance: { mode: "external" } },
    // Fail toward the warning: no mode (an older server) or one this page
    // does not know is listed, without saying who manages it.
    { id: 5, name: "Old MCP" },
    { id: 6, name: "Future MCP", governance: { mode: "something-new" } },
  ];
  const IDP_GUIDANCE =
    "Where access is managed by your identity provider, revoke the agent there. Tokens already issued or exchanged stay valid at the gateway until they expire.";
  const OTHER_GUIDANCE =
    "Where it is managed outside AI Studio, or AI Studio cannot tell, only the server's own authentication settings can limit access.";

  it.each([
    ["Suspend", "Suspending"],
    ["Revoke", "Revoking"],
  ])("the %s confirmation names the MCP servers it does not reach", async (button, verb) => {
    svc.getAgentApp.mockResolvedValue(agent({ mcp_servers: mixedServers }));
    renderDetail();
    fireEvent.click(await screen.findByRole("button", { name: button }));
    const notice = within(dialog()).getByTestId("agent-mcp-governance-notice");
    expect(notice).toHaveTextContent(`${verb} may not stop every way this agent can reach these MCP servers.`);
    expect(within(notice).queryByTestId("agent-mcp-governance-1")).not.toBeInTheDocument();
    expect(within(notice).getByTestId("agent-mcp-governance-2")).toHaveTextContent(
      "IdP MCP: Access managed by your identity provider (https://login.example.com/tenant, urn:corp)."
    );
    expect(within(notice).getByRole("link", { name: "https://login.example.com/tenant" })).toHaveAttribute("href", "https://login.example.com/tenant");
    expect(within(notice).queryByRole("link", { name: "urn:corp" })).not.toBeInTheDocument();
    expect(within(notice).getByTestId("agent-mcp-governance-3")).toHaveTextContent("Open MCP: Access managed outside AI Studio.");
    expect(within(notice).getByTestId("agent-mcp-governance-4")).toHaveTextContent("Platform key MCP: Access managed outside AI Studio.");
    expect(within(notice).getByTestId("agent-mcp-governance-5")).toHaveTextContent("Old MCP: AI Studio cannot tell how access to this server is managed.");
    expect(within(notice).getByTestId("agent-mcp-governance-6")).toHaveTextContent("Future MCP: AI Studio cannot tell how access to this server is managed.");
    expect(notice).toHaveTextContent(IDP_GUIDANCE);
    expect(notice).toHaveTextContent(OTHER_GUIDANCE);
    expect(notice).toHaveTextContent("The agent record stays in AI Studio for inventory and attribution.");
    // No enforcement claim for those servers.
    expect(notice.textContent).not.toMatch(/refused|blocked|cut off|switched off|(suspending|revoking) stops/i);
  });

  it("says the action does not stop access when every listed server's manager is known", async () => {
    svc.getAgentApp.mockResolvedValue(agent({ mcp_servers: mixedServers.slice(0, 4) }));
    renderDetail();
    fireEvent.click(await screen.findByRole("button", { name: "Suspend" }));
    expect(within(dialog()).getByTestId("agent-mcp-governance-notice")).toHaveTextContent(
      "Suspending does not stop every way this agent can reach these MCP servers. AI Studio controls only the keys it issues:"
    );
  });

  it.each([
    ["identity provider", mixedServers.slice(1, 2), IDP_GUIDANCE, OTHER_GUIDANCE],
    ["external", mixedServers.slice(2, 4), OTHER_GUIDANCE, IDP_GUIDANCE],
    ["unknown", mixedServers.slice(4), OTHER_GUIDANCE, IDP_GUIDANCE],
  ])("gives only the guidance that fits %s servers", async (_, servers, shown, hidden) => {
    svc.getAgentApp.mockResolvedValue(agent({ mcp_servers: servers }));
    renderDetail();
    fireEvent.click(await screen.findByRole("button", { name: "Revoke" }));
    const notice = within(dialog()).getByTestId("agent-mcp-governance-notice");
    expect(notice).toHaveTextContent(shown);
    expect(notice).not.toHaveTextContent(hidden);
  });

  it("adds no MCP note when every server is governed by AI Studio, nor on Reactivate", async () => {
    svc.getAgentApp.mockResolvedValue(agent({ mcp_servers: [{ id: 1, name: "Key MCP", governance: { mode: "studio" } }] }));
    renderDetail();
    for (const button of ["Suspend", "Revoke"]) {
      fireEvent.click(await screen.findByRole("button", { name: button }));
      expect(within(dialog()).queryByTestId("agent-mcp-governance-notice")).not.toBeInTheDocument();
      fireEvent.click(within(dialog()).getByRole("button", { name: "Cancel" }));
    }

    cleanupAndRender(() => svc.getAgentApp.mockResolvedValue(agent({ agent_status: "suspended", mcp_servers: mixedServers })));
    fireEvent.click(await screen.findByRole("button", { name: "Reactivate" }));
    expect(within(dialog()).queryByTestId("agent-mcp-governance-notice")).not.toBeInTheDocument();
  });

  it("cancelling the confirmation changes nothing", async () => {
    renderDetail();
    fireEvent.click(await screen.findByRole("button", { name: "Revoke" }));
    fireEvent.click(within(dialog()).getByRole("button", { name: "Cancel" }));
    expect(svc.setAgentStatus).not.toHaveBeenCalled();
  });

  it("shows the server's refusal of a status change", async () => {
    svc.getAgentApp.mockResolvedValue(agent({ agent_status: "suspended" }));
    svc.setAgentStatus.mockRejectedValue({ response: { status: 409, data: { errors: [{ detail: "this agent is revoked" }] } } });
    renderDetail();
    fireEvent.click(await screen.findByRole("button", { name: "Reactivate" }));
    fireEvent.click(within(dialog()).getByRole("button", { name: "Reactivate" }));
    expect(await screen.findByText("this agent is revoked")).toBeInTheDocument();
  });

  it("offers no status actions on a revoked agent or without apps:publish", async () => {
    svc.getAgentApp.mockResolvedValue(agent({ agent_status: "revoked" }));
    renderDetail();
    expect(await screen.findByText("revoked")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Suspend|Reactivate|Revoke/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Add binding" })).not.toBeInTheDocument();
  });

  it("hides the status actions without apps:publish", async () => {
    mockGranted = (p) => p !== "apps:publish";
    renderDetail();
    await screen.findByText("release-bot");
    expect(screen.queryByRole("button", { name: "Suspend" })).not.toBeInTheDocument();
  });

  it("links to the agent page from an App that is not an agent", async () => {
    svc.getAgentApp.mockResolvedValue(agent({ kind: "app" }));
    renderDetail();
    expect(await screen.findByRole("link", { name: "Open the App" })).toHaveAttribute("href", "/admin/apps/9");
  });

  it("shows project and traces in the Enterprise Edition", async () => {
    mockEnterprise = true;
    svc.getAgentApp.mockResolvedValue(agent({ project_id: 4, owner_type: "project" }));
    renderDetail();
    expect(await screen.findByText("Payments (owns this agent)")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Traces" })).toHaveAttribute("href", "/admin/agent-sessions?app=9");
  });

  describe("editing which users the agent may name", () => {
    afterEach(() => {
      mockFullAdmin = false;
    });
    const openEdit = async () => {
      fireEvent.click(await screen.findByRole("button", { name: "Edit agent" }));
      return screen.getByTestId("agent-edit-dialog");
    };

    it("lets a full administrator allow it, saying that an empty pattern is anyone", async () => {
      mockFullAdmin = true;
      svc.updateAgent.mockResolvedValue(agent({ may_assert_subject: true, assert_subject_pattern: "*@acme.com" }));
      renderDetail();
      expect(await screen.findByText("Not allowed")).toBeInTheDocument();
      const dlg = await openEdit();
      expect(screen.getByTestId("agent-assert-pattern")).toBeDisabled();
      fireEvent.click(screen.getByTestId("agent-may-assert"));
      expect(within(dlg).getByText(/Empty: the agent may name anyone\./)).toBeInTheDocument();
      fireEvent.change(screen.getByTestId("agent-assert-pattern"), { target: { value: " *@acme.com " } });
      fireEvent.click(within(dlg).getByRole("button", { name: "Save" }));
      await waitFor(() =>
        expect(svc.updateAgent).toHaveBeenCalledWith("9", { may_assert_subject: true, assert_subject_pattern: "*@acme.com" })
      );
      expect(await screen.findByText("*@acme.com")).toBeInTheDocument();
    });

    it("shows what is wrong with the pattern at the field until it is changed", async () => {
      mockFullAdmin = true;
      const detail = 'invalid pattern: "bob@*": use an exact value or *@domain';
      svc.updateAgent.mockRejectedValue({
        response: { status: 400, data: { errors: [{ title: "Bad Request", detail, source: { pointer: "/data/attributes/assert_subject_pattern" } }] } },
      });
      renderDetail();
      const dlg = await openEdit();
      fireEvent.click(screen.getByTestId("agent-may-assert"));
      const field = screen.getByLabelText("Users it may name");
      fireEvent.change(field, { target: { value: "bob@*" } });
      fireEvent.click(within(dlg).getByRole("button", { name: "Save" }));
      await waitFor(() => expect(field).toBeInvalid());
      expect(field).toHaveAccessibleDescription(detail);
      expect(within(dlg).queryByRole("alert")).not.toBeInTheDocument();
      fireEvent.change(field, { target: { value: "bob" } });
      expect(field).toBeValid();
      expect(within(dlg).queryByText(detail)).not.toBeInTheDocument();
    });

    it("does not offer it to anyone else, who sees the setting", async () => {
      svc.getAgentApp.mockResolvedValue(agent({ may_assert_subject: true }));
      renderDetail();
      expect(await screen.findByText("Anyone")).toBeInTheDocument();
      await openEdit();
      expect(screen.queryByTestId("agent-may-assert")).not.toBeInTheDocument();
    });

    it("offers only it on a project's member agent", async () => {
      mockFullAdmin = true;
      svc.getAgentApp.mockResolvedValue(agent({ project_id: 4, owner_type: "project", managed_by_project: true }));
      renderDetail();
      await openEdit();
      expect(screen.getByTestId("agent-may-assert")).toBeInTheDocument();
      expect(screen.queryByTestId("agent-type")).not.toBeInTheDocument();
    });
  });

  describe("editing the type and minimum assurance", () => {
    const openEdit = async () => {
      fireEvent.click(await screen.findByRole("button", { name: "Edit agent" }));
      return screen.getByTestId("agent-edit-dialog");
    };
    const pickAssurance = async (name) => {
      fireEvent.mouseDown(screen.getByTestId("agent-assurance"));
      fireEvent.click(await screen.findByRole("option", { name }));
    };

    it("sends only what changed and shows the saved agent", async () => {
      mockEnterprise = true;
      svc.updateAgent.mockResolvedValue(agent({ agent_type: "support" }));
      renderDetail();
      const dlg = await openEdit();
      const save = within(dlg).getByRole("button", { name: "Save" });
      expect(save).toBeDisabled();
      fireEvent.change(screen.getByTestId("agent-type"), { target: { value: " support " } });
      fireEvent.click(save);
      await waitFor(() => expect(svc.updateAgent).toHaveBeenCalledWith("9", { agent_type: "support" }));
      expect(await screen.findByText("support")).toBeInTheDocument();
      expect(await screen.findByText("Agent updated")).toBeInTheDocument();
      await waitFor(() => expect(screen.queryByTestId("agent-edit-dialog")).not.toBeInTheDocument());
    });

    it("changes the minimum assurance and keeps the Microgateways that refuse it on screen", async () => {
      mockEnterprise = true;
      const detail = "These Microgateways would receive this resource but do not enforce identity requirements: edge-old.";
      svc.updateAgent.mockRejectedValue({ response: { status: 409, data: { errors: [{ detail }], edges: [{ edge_id: "edge-old" }] } } });
      renderDetail();
      const dlg = await openEdit();
      await pickAssurance("Attested");
      fireEvent.click(within(dlg).getByRole("button", { name: "Save" }));
      await waitFor(() => expect(svc.updateAgent).toHaveBeenCalledWith("9", { min_assurance: "attested" }));
      expect(await within(dlg).findByText(detail)).toBeInTheDocument();
      expect(within(dlg).getByRole("button", { name: "Save" })).toBeEnabled();
    });

    it("shows no minimum assurance in the Community Edition", async () => {
      svc.getAgentApp.mockResolvedValue(agent({ min_assurance: undefined }));
      renderDetail();
      await openEdit();
      expect(screen.getByTestId("agent-type")).toBeInTheDocument();
      expect(screen.queryByTestId("agent-assurance")).not.toBeInTheDocument();
      expect(document.body).not.toHaveTextContent(/assurance/i);
    });

    it("can only clear a stored minimum assurance in the Community Edition, and shows a 402", async () => {
      svc.updateAgent.mockRejectedValue({
        response: { status: 402, data: { errors: [{ detail: "Identity requirements need the Enterprise Edition" }] } },
      });
      renderDetail();
      expect(await screen.findByText("Minimum assurance required")).toBeInTheDocument();
      const dlg = await openEdit();
      expect(screen.getByText("Minimum assurance is an Enterprise feature. You can only clear it.")).toBeInTheDocument();
      fireEvent.mouseDown(screen.getByTestId("agent-assurance"));
      expect(screen.getAllByRole("option").map((o) => o.textContent)).toEqual(["None", "JWT"]);
      fireEvent.click(screen.getByRole("option", { name: "None" }));
      fireEvent.click(within(dlg).getByRole("button", { name: "Save" }));
      await waitFor(() => expect(svc.updateAgent).toHaveBeenCalledWith("9", { min_assurance: "" }));
      expect(await within(dlg).findByText("Identity requirements need the Enterprise Edition")).toBeInTheDocument();
    });

    it("is not offered without apps:write or on a revoked agent", async () => {
      mockGranted = (p) => p !== "apps:write";
      renderDetail();
      await screen.findByText("release-bot");
      expect(screen.queryByRole("button", { name: "Edit agent" })).not.toBeInTheDocument();
      cleanupAndRender(() => {
        mockGranted = () => true;
        svc.getAgentApp.mockResolvedValue(agent({ agent_status: "revoked" }));
      });
      await screen.findByText("release-bot");
      expect(screen.queryByRole("button", { name: "Edit agent" })).not.toBeInTheDocument();
    });

    it("is not offered for a project's member agent, which changes through its project", async () => {
      svc.getAgentApp.mockResolvedValue(agent({ project_id: 4, owner_type: "project", managed_by_project: true, budget_code: "PAY-1" }));
      renderDetail();
      expect(await screen.findByTestId("managed-by-project-link")).toHaveAttribute("href", "/admin/projects/4");
      expect(screen.queryByRole("button", { name: "Edit agent" })).not.toBeInTheDocument();
    });
  });

  describe("bindings", () => {
    it("binds the App's key only in the Community Edition", async () => {
      svc.listBindings.mockResolvedValue([]);
      svc.createBinding.mockResolvedValue({ id: 2, kind: "key", value: "31" });
      renderDetail();
      expect(await screen.findByText("No identities are bound to this agent.")).toBeInTheDocument();

      fireEvent.mouseDown(screen.getByLabelText("Kind"));
      expect(screen.getAllByRole("option").map((o) => o.textContent)).toEqual(["API key"]);
      fireEvent.click(screen.getByRole("option", { name: "API key" }));
      expect(screen.getByLabelText("Credential ID")).toHaveValue("31");
      fireEvent.click(screen.getByRole("button", { name: "Add binding" }));
      await waitFor(() => expect(svc.createBinding).toHaveBeenCalledWith("9", { kind: "key", value: "31" }));
      expect(svc.listBindings).toHaveBeenCalledTimes(2);
    });

    it("binds a token subject with its issuer in the Enterprise Edition", async () => {
      mockEnterprise = true;
      svc.createBinding.mockResolvedValue({});
      renderDetail();
      await screen.findByTestId("binding-1");
      fireEvent.mouseDown(screen.getByLabelText("Kind"));
      expect(screen.getAllByRole("option").map((o) => o.textContent)).toEqual([
        "API key", "OAuth client", "Token subject", "Entra agent ID", "Client metadata URL", "SPIFFE ID",
      ]);
      fireEvent.click(screen.getByRole("option", { name: "Token subject" }));
      expect(screen.getByRole("button", { name: "Add binding" })).toBeDisabled();
      fireEvent.mouseDown(screen.getByLabelText("Issuer"));
      fireEvent.click(await screen.findByRole("option", { name: "Entra" }));
      fireEvent.change(screen.getByLabelText("Subject (sub)"), { target: { value: " user-42 " } });
      const tenant = screen.getByRole("textbox", { name: /Tenant ID/ });
      expect(tenant).toBeRequired();
      fireEvent.change(tenant, { target: { value: " " } });
      expect(screen.getByRole("button", { name: "Add binding" })).toBeDisabled();
      fireEvent.change(tenant, { target: { value: "t1" } });
      fireEvent.click(screen.getByRole("button", { name: "Add binding" }));
      await waitFor(() =>
        expect(svc.createBinding).toHaveBeenCalledWith("9", { kind: "token_subject", value: "user-42", issuer_id: 3, tenant_id: "t1" })
      );
    });

    it("removes a binding after confirmation; the token client stays on the App page", async () => {
      svc.listBindings.mockResolvedValue([
        { id: 1, kind: "key", value: "31", approval_status: "approved" },
        { id: 5, kind: "token_client", value: "client-a", approval_status: "approved" },
      ]);
      svc.deleteBinding.mockResolvedValue({});
      renderDetail();
      await screen.findByTestId("binding-5");
      expect(within(screen.getByTestId("binding-5")).queryByRole("button")).not.toBeInTheDocument();
      expect(within(screen.getByTestId("binding-5")).getByText("On the App page")).toBeInTheDocument();

      fireEvent.click(screen.getByRole("button", { name: "Remove 31" }));
      expect(svc.deleteBinding).not.toHaveBeenCalled();
      fireEvent.click(screen.getByRole("button", { name: "Remove" }));
      await waitFor(() => expect(svc.deleteBinding).toHaveBeenCalledWith("9", 1));
    });

    it.each(["active", "suspended", "revoked"])("shows the assurance levels of each identity of an %s agent", async (agent_status) => {
      mockEnterprise = true;
      svc.getAgentApp.mockResolvedValue(agent({ agent_status }));
      svc.listBindings.mockResolvedValue([
        { kind: "key", own_key: true, assurance_levels: ["key"] },
        { id: 5, kind: "token_client", value: "client-a", approval_status: "approved", assurance_levels: ["jwt", "delegated"] },
        { id: 6, kind: "spiffe", value: "spiffe://x/y", approval_status: "pending", assurance_levels: ["attested"] },
        { id: 7, kind: "new_kind", value: "z", approval_status: "approved", assurance_levels: [] },
      ]);
      renderDetail();
      const own = await screen.findByTestId("binding-own-key");
      expect(own).toHaveTextContent("The agent's own key");
      expect(own).toHaveTextContent("key (shared secret)");
      expect(within(own).queryByRole("button")).not.toBeInTheDocument();
      expect(screen.getByTestId("binding-5")).toHaveTextContent("jwt (agent alone), delegated (acting for a user)");
      expect(screen.getByTestId("binding-6")).toHaveTextContent("attested (workload identity)");
      expect(within(screen.getByTestId("binding-7")).getByText("—")).toBeInTheDocument();
      expect(screen.getByText("Minimum assurance required")).toBeInTheDocument();
      fireEvent.mouseOver(screen.getByLabelText("About assurance levels"));
      expect(await screen.findByRole("tooltip")).toHaveTextContent("jwt: a token from a trusted issuer that identifies the client, but no person.");
    });

    it("shows no assurance of the identities in the Community Edition", async () => {
      svc.getAgentApp.mockResolvedValue(agent({ min_assurance: undefined }));
      svc.listBindings.mockResolvedValue([{ kind: "key", own_key: true, assurance_levels: ["key"] }]);
      renderDetail();
      const own = await screen.findByTestId("binding-own-key");
      expect(within(own).getAllByRole("cell")).toHaveLength(4);
      expect(screen.queryByLabelText("About assurance levels")).not.toBeInTheDocument();
      expect(document.body).not.toHaveTextContent(/assurance|shared secret/i);
    });

    it.each([
      ["its own key", { kind: "key", own_key: true }, "binding-own-key"],
      ["a stored key binding", { id: 1, kind: "key", value: "31", approval_status: "approved" }, "binding-1"],
    ])("says when the key is switched off: %s", async (_, key, testId) => {
      svc.listBindings.mockResolvedValue([{ ...key, assurance_levels: ["key"], switched_off: true }]);
      renderDetail();
      expect(await screen.findByTestId(testId)).toHaveTextContent("Switched off");
      cleanupAndRender(() => svc.listBindings.mockResolvedValue([{ ...key, assurance_levels: ["key"] }]));
      expect(await screen.findByTestId(testId)).not.toHaveTextContent("Switched off");
    });

    it("says that a binding without a tenant ID has to be added again", async () => {
      svc.listBindings.mockResolvedValue([
        { id: 1, kind: "key", value: "31", approval_status: "approved" },
        { id: 6, kind: "entra_agent", value: "agent-a", approval_status: "approved" },
        { id: 7, kind: "entra_agent", value: "agent-b", tenant_id: "t1", approval_status: "approved" },
      ]);
      renderDetail();
      expect(await screen.findByTestId("binding-6")).toHaveTextContent("agent-a (no tenant ID: remove it and add it again)");
      expect(screen.getByTestId("binding-1")).not.toHaveTextContent("tenant");
      expect(screen.getByTestId("binding-7")).toHaveTextContent("agent-b (tenant t1)");
    });

    it("shows characters of an identity that cannot be seen", async () => {
      svc.listBindings.mockResolvedValue([
        { id: 6, kind: "token_client", value: "agent\u202e-1", tenant_id: "t\u200b1", approval_status: "pending" },
      ]);
      renderDetail();
      const row = await screen.findByTestId("binding-6");
      expect(row).toHaveTextContent("agentbidi control RLO U+202E-1 (tenant tzero-width ZWSP U+200B1)");
      expect(row.textContent).not.toMatch(/[\u202e\u200b]/);
    });

    it("reads the identities again after a status change, which switches the key", async () => {
      const own = { kind: "key", own_key: true, assurance_levels: ["key"] };
      svc.listBindings.mockResolvedValueOnce([own]).mockResolvedValue([{ ...own, switched_off: true }]);
      svc.setAgentStatus.mockResolvedValue({ app: agent({ agent_status: "suspended" }), warnings: [] });
      renderDetail();
      expect(await screen.findByTestId("binding-own-key")).not.toHaveTextContent("Switched off");
      fireEvent.click(screen.getByRole("button", { name: "Suspend" }));
      fireEvent.click(within(await screen.findByTestId("agent-status-dialog")).getByRole("button", { name: "Suspend" }));
      await waitFor(() => expect(screen.getByTestId("binding-own-key")).toHaveTextContent("Switched off"));
    });

    it("shows the server's refusal of a binding", async () => {
      mockEnterprise = true;
      svc.createBinding.mockRejectedValue({ response: { status: 409, data: { errors: [{ detail: "this identity is already bound" }] } } });
      renderDetail();
      await screen.findByTestId("binding-1");
      fireEvent.mouseDown(screen.getByLabelText("Kind"));
      fireEvent.click(screen.getByRole("option", { name: "SPIFFE ID" }));
      fireEvent.change(screen.getByRole("textbox", { name: "SPIFFE ID" }), { target: { value: "spiffe://x/y" } });
      fireEvent.click(screen.getByRole("button", { name: "Add binding" }));
      expect(await screen.findByText("this identity is already bound")).toBeInTheDocument();
    });

    it("is read-only without apps:write", async () => {
      mockGranted = (p) => p !== "apps:write";
      renderDetail();
      await screen.findByTestId("binding-1");
      expect(screen.queryByRole("button", { name: "Add binding" })).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Remove 31" })).not.toBeInTheDocument();
    });
  });
});
