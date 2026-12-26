import React from "react";
import { render, screen } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import testTheme from "../utils/testTheme";
import MCPServerDetail from "./MCPServerDetail";
import apiClient from "../utils/apiClient";
import { PermissionsProvider } from "../context/PermissionsContext";
import { clearIdentity } from "../utils/identityStore";

// znqr.46: the detail page says who governs access to the server.

jest.mock("../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn(), put: jest.fn(), delete: jest.fn() },
}));
jest.mock("../components/mcp-analytics/MCPServerUsage", () => () => null);

const admin = { id: "1", attributes: { is_admin: true, has_admin_access: true, permissions: [] } };

const server = (overrides) => ({
  id: 9,
  connection_id: 1,
  connection_name: "Prod",
  name: "Tickets",
  slug: "tickets",
  kind: "remote",
  listen_path: "/t/",
  tyk_api_id: "api-t",
  auth_mode: "oauth21",
  auth_details: {},
  primitives: [],
  gateway_tags: { enabled: false, tags: [] },
  privacy_score: 20,
  is_active: false,
  brokerable: false,
  lock_version: 1,
  definition: "{}",
  tool_catalogues: [],
  bundle: [],
  dashboard_state: "active",
  origin: "dashboard",
  workspace_id: 0,
  ...overrides,
});

const mockGets = (srv) => {
  apiClient.get.mockImplementation((path) => {
    if (path === "/mcp-servers/9") return Promise.resolve({ data: srv });
    if (path === "/tyk-connections/1/policies") return Promise.resolve({ data: [] });
    if (path === "/tyk-connections/1") return Promise.resolve({ data: { id: 1, name: "Prod", status: "active", effective_mode: "full", kind: "dashboard" } });
    if (path === "/tool-catalogues") return Promise.resolve({ data: { data: [] } });
    if (path === "/workspaces") return Promise.resolve({ data: { data: [] } });
    return Promise.reject(new Error("unexpected " + path));
  });
};

const reader = { id: "2", attributes: { is_admin: false, has_admin_access: true, rbac_enabled: true, permissions: ["mcp-servers:read"], workspaces: [] } };

const renderDetail = (identity = admin) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={["/admin/mcp-servers/9"]}>
        <PermissionsProvider identity={identity}>
          <Routes>
            <Route path="/admin/mcp-servers/:id" element={<MCPServerDetail />} />
          </Routes>
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

describe("MCPServerDetail governance", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    clearIdentity();
  });

  it.each([
    ["studio", { mode: "studio" }, "Access managed by AI Studio", /keys AI Studio issues/],
    ["idp", { mode: "idp", issuers: ["https://login.example.com"] }, "Access managed by your identity provider", /granted and revoked there, not in AI Studio\. If the server also accepts keys AI Studio issues, those are revoked in AI Studio\. Issuer: https:\/\/login\.example\.com\./],
    ["external", { mode: "external" }, "Access managed outside AI Studio", /At least one way in is controlled neither by AI Studio nor by your identity provider/],
  ])("shows the %s mode", async (mode, governance, label, help) => {
    mockGets(server({ governance }));
    renderDetail();
    expect(await screen.findByTestId(`governance-${mode}`)).toHaveTextContent(label);
    expect(screen.getByTestId("governance-help")).toHaveTextContent(help);
  });

  it("says it cannot tell for a mode this page does not know", async () => {
    mockGets(server({ governance: { mode: "something-new" } }));
    renderDetail();
    expect(await screen.findByTestId("governance-help")).toHaveTextContent("AI Studio cannot tell how access to this server is managed.");
  });

  it("shows no mode when the server reports none", async () => {
    mockGets(server({}));
    renderDetail();
    await screen.findByText("Server information");
    expect(screen.queryByTestId("governance-help")).not.toBeInTheDocument();
  });

  it("shows what a plan has no effect on", async () => {
    const warning = "The rate limit of the plan Silver has no effect on this server: its access policy Orders sets its own.";
    mockGets(server({ bundle_warnings: [warning] }));
    renderDetail();
    expect(await screen.findByTestId("bundle-warning")).toHaveTextContent(warning);
  });

  it("shows the bundle's warnings to an administrator who may only read", async () => {
    const warning = "The rate limit of the plan Silver has no effect on this server: its access policy Orders sets its own.";
    const bundle = [{ role: "access", policy: { name: "Orders", tyk_policy_id: "p1" }, invalid_reason: "the policy no longer exists" }];
    mockGets(server({ bundle, bundle_warnings: [warning, warning] }));
    renderDetail(reader);
    expect(await screen.findAllByTestId("bundle-warning")).toHaveLength(2);
    expect(screen.getByText("Orders: the policy no longer exists")).toBeInTheDocument();
    expect(screen.queryByTestId("save-bundle")).not.toBeInTheDocument();
  });

  it("shows no such warning without one", async () => {
    mockGets(server({}));
    renderDetail();
    await screen.findByText("Server information");
    expect(screen.queryByTestId("bundle-warning")).not.toBeInTheDocument();
  });
});
