import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import testTheme from "../utils/testTheme";
import MCPServerDetail from "./MCPServerDetail";
import apiClient from "../utils/apiClient";
import { PermissionsProvider } from "../context/PermissionsContext";
import { clearIdentity } from "../utils/identityStore";
import { resetWorkspaceNames } from "../components/workspaces/workspaceFields";

jest.mock("../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn(), put: jest.fn(), delete: jest.fn() },
}));
jest.mock("../components/mcp-analytics/MCPServerUsage", () => () => null);

const who = {
  id: "9",
  attributes: {
    is_admin: false,
    has_admin_access: true,
    rbac_enabled: true,
    permissions: ["mcp-servers:read"],
    workspaces: [{ id: 2, name: "W1", permissions: ["mcp-servers:read", "mcp-servers:execute"] }],
  },
};

const server = (ws) => ({
  id: 9, name: "Weather", tyk_api_id: "api-w", dashboard_state: "active", origin: "studio", workspace_id: ws, connection_id: 1, connection_name: "Prod",
  slug: "s", kind: "remote", listen_path: "/weather/", auth_mode: "auth_token", auth_details: {}, primitives: [], gateway_tags: { enabled: false, tags: [] },
  privacy_score: 20, is_active: false, brokerable: true, lock_version: 1, definition: "{}", definition_hash: "old", tool_catalogues: [], bundle: [],
});

const mockGets = (srv, answers) => {
  apiClient.get.mockImplementation((path) => {
    if (path === "/mcp-servers/9") return Promise.resolve({ data: srv });
    if (path === "/mcp-servers/9/prepare-aggregator") return Promise.resolve({ data: answers.length > 1 ? answers.shift() : answers[0] });
    if (path === "/tyk-connections/1/policies") return Promise.resolve({ data: [] });
    if (path === "/tyk-connections/1") return Promise.resolve({ data: { id: 1, name: "Prod", status: "active", effective_mode: "full", kind: "dashboard" } });
    if (path === "/tool-catalogues") return Promise.resolve({ data: { data: [] } });
    return Promise.reject(new Error("unexpected " + path));
  });
};

const renderPage = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={["/admin/mcp-servers/9"]}>
        <PermissionsProvider identity={who}>
          <Routes>
            <Route path="/admin/mcp-servers/:id" element={<MCPServerDetail />} />
          </Routes>
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

describe("MCPServerDetail aggregator preparation", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    clearIdentity();
    resetWorkspaceNames();
  });

  it("prepares the server after the administrator confirmed what it does", async () => {
    mockGets(server(2), [{ needed: true }, { needed: false }]);
    apiClient.post.mockResolvedValue({ data: { ...server(2), listen_path: "/weather/mcp", definition_hash: "new" } });
    renderPage();
    const button = await screen.findByTestId("prepare-aggregator");
    await waitFor(() => expect(button).toBeEnabled());
    fireEvent.click(button);
    const dialog = await screen.findByTestId("prepare-dialog");
    expect(dialog).toHaveTextContent("affects every App that uses the server");
    expect(dialog).toHaveTextContent("without /mcp (/weather/) answers 404");
    expect(dialog).toHaveTextContent("cannot be undone in AI Studio");
    expect(apiClient.post).not.toHaveBeenCalled();
    fireEvent.click(within(dialog).getByRole("button", { name: "Prepare" }));
    await waitFor(() => expect(apiClient.post).toHaveBeenCalledWith("/mcp-servers/9/prepare-aggregator"));
    await waitFor(() => expect(screen.queryByTestId("aggregator-preparation")).not.toBeInTheDocument());
  });

  it("shows why a change failed", async () => {
    mockGets(server(2), [{ needed: true }]);
    apiClient.post.mockRejectedValue({ response: { status: 409, data: { errors: [{ title: "Invalid State", detail: "a sync is running" }] } } });
    renderPage();
    const button = await screen.findByTestId("prepare-aggregator");
    await waitFor(() => expect(button).toBeEnabled());
    fireEvent.click(button);
    fireEvent.click(within(await screen.findByTestId("prepare-dialog")).getByRole("button", { name: "Prepare" }));
    expect(await screen.findByTestId("page-error")).toHaveTextContent("a sync is running");
  });

  it("offers no button for a server of another Workspace", async () => {
    mockGets(server(3), [{ needed: true }]);
    renderPage();
    expect(await screen.findByTestId("aggregator-preparation")).toHaveTextContent("An administrator has to prepare it");
    expect(screen.queryByTestId("prepare-aggregator")).not.toBeInTheDocument();
  });

  it("shows nothing when the edition has no preparation", async () => {
    mockGets(server(2), [{ needed: true }]);
    const rest = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((path) =>
      path.endsWith("/prepare-aggregator")
        ? Promise.reject({ response: { status: 403, data: { errors: [{ title: "Enterprise Feature", detail: "enterprise only" }] } } })
        : rest(path),
    );
    renderPage();
    expect(await screen.findByTestId("push-definition")).toBeInTheDocument();
    expect(apiClient.get).toHaveBeenCalledWith("/mcp-servers/9/prepare-aggregator");
    expect(screen.queryByTestId("aggregator-preparation")).not.toBeInTheDocument();
    expect(screen.queryByTestId("prepare-aggregator")).not.toBeInTheDocument();
    expect(screen.queryByTestId("page-error")).not.toBeInTheDocument();
  });

  it("says why aggregators cannot use a server", async () => {
    mockGets(server(2), [{ needed: false, reason: "the proxy was not made in AI Studio" }]);
    renderPage();
    expect(await screen.findByTestId("aggregator-preparation")).toHaveTextContent("the proxy was not made in AI Studio");
    expect(screen.queryByTestId("prepare-aggregator")).not.toBeInTheDocument();
  });
});
