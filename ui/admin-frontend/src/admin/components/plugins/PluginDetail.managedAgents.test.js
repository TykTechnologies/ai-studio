import React from "react";
import { render, screen } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import PluginDetail from "./PluginDetail";
import { isAgentPlugin } from "../../constants/agentTypes";
import { P } from "../../rbac/permissions";

// The Managed Agents card of an agent plugin's page. The API names the
// plugin's type in words ("Agent Plugin"), not "agent".

jest.mock("../../utils/apiClient", () => ({ __esModule: true, default: { get: jest.fn() } }));
jest.mock("../../context/EditionContext", () => ({ useIsEnterprise: () => false }));
jest.mock("./PluginSchedules", () => () => null);
jest.mock("../common/AuthPluginsSection", () => () => null);
jest.mock("../token-auth/EndpointTokenAuthSection", () => ({ EndpointTokenAuthSummary: () => null }));
let mockGranted = () => true;
jest.mock("../../context/PermissionsContext", () => ({
  usePermissions: () => ({ can: (p) => mockGranted(p), canAnywhere: (p) => mockGranted(p) }),
}));

const apiClient = require("../../utils/apiClient").default;

const renderPlugin = (attributes, agentsReply) => {
  apiClient.get.mockImplementation((url) => {
    if (url === "/plugins/4") {
      return Promise.resolve({ data: { data: { id: "4", attributes: { name: "Helper", command: "./helper", is_active: true, ...attributes } } } });
    }
    if (url === "/agents" && agentsReply) return agentsReply();
    if (url === "/agents") {
      return Promise.resolve({
        data: {
          data: [
            { id: 1, name: "Desk helper", plugin_id: 4, app: { name: "Desk" }, is_active: true },
            { id: 2, name: "Other helper", plugin_id: 5, is_active: true },
          ],
        },
      });
    }
    return Promise.resolve({ data: { data: [] } });
  });
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={["/admin/plugins/4"]}>
        <Routes>
          <Route path="/admin/plugins/:id" element={<PluginDetail />} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>,
  );
};

describe("PluginDetail managed agents", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockGranted = () => true;
  });

  it("lists the managed agents that use the plugin", async () => {
    renderPlugin({ hook_type: "agent", plugin_type: "Agent Plugin" });
    expect(await screen.findByText("Desk helper")).toBeInTheDocument();
    expect(screen.getByText("Managed Agents")).toBeInTheDocument();
    expect(screen.queryByText("Other helper")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Create Another Managed Agent" })).toBeInTheDocument();
  });

  it("names the category the API gives, so that it fits the card", async () => {
    renderPlugin({ hook_type: "studio_ui", plugin_type: "Agent + UI" });
    expect(await screen.findByText("Desk helper")).toBeInTheDocument();
    expect(screen.getByText("Agent + UI")).toBeInTheDocument();
  });

  it("says so when the managed agents cannot be loaded", async () => {
    jest.spyOn(console, "error").mockImplementation(() => {});
    renderPlugin({ hook_type: "agent", plugin_type: "Agent Plugin" }, () =>
      Promise.reject({ response: { status: 500, data: { errors: [{ detail: "database is away" }] } } }),
    );
    expect(await screen.findByText(/Could not load the managed agents: database is away/)).toBeInTheDocument();
    expect(screen.queryByText("No managed agents using this plugin")).not.toBeInTheDocument();
    console.error.mockRestore();
  });

  it("shows no card on a plugin without the agent hook", async () => {
    renderPlugin({ hook_type: "post_auth", plugin_type: "Gateway Plugin" });
    expect(await screen.findByText("Associated Model Providers")).toBeInTheDocument();
    expect(screen.queryByText("Managed Agents")).not.toBeInTheDocument();
    expect(apiClient.get).not.toHaveBeenCalledWith("/agents", expect.anything());
  });

  it("shows no card without agents:read", async () => {
    mockGranted = (p) => p !== P.AGENTS_READ;
    renderPlugin({ hook_type: "agent", plugin_type: "Agent Plugin" });
    expect(await screen.findByText("Associated Model Providers")).toBeInTheDocument();
    expect(screen.queryByText("Managed Agents")).not.toBeInTheDocument();
  });

  it("offers no Create without agents:write", async () => {
    mockGranted = (p) => p !== P.AGENTS_WRITE;
    renderPlugin({ hook_type: "agent", plugin_type: "Agent Plugin" });
    expect(await screen.findByText("Desk helper")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Managed Agent/ })).not.toBeInTheDocument();
  });

  it.each([
    ["Agent Plugin", true],
    ["Agent + UI", true],
    ["Gateway + Agent", true],
    ["Full-Stack Plugin", true],
    ["Gateway + UI", false],
    ["UI Extension", false],
    ["gateway", false],
  ])("reads the type %s", (pluginType, want) => {
    expect(isAgentPlugin({ hookType: "studio_ui", pluginType })).toBe(want);
  });
});
