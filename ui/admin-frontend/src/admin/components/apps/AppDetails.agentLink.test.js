import React from "react";
import { render, screen, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import AppDetails from "./AppDetails";

// The App detail page of an agent App links to its agent page (TAS-118).

jest.mock("react-chartjs-2", () => ({ Line: () => null }));
jest.mock("../common/UsedBySection", () => () => null);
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
  useEdition: () => ({ isEnterprise: false }),
}));
let mockGranted = () => true;
jest.mock("../../context/PermissionsContext", () => ({
  usePermissions: () => ({ can: (p) => mockGranted(p), canAny: () => true, canAll: () => true }),
}));

const apiClient = require("../../utils/apiClient").default;
const { appToolAPI } = require("../../utils/apiClient");
const agentService = require("../../services/agentService").default;

const app = {
  id: "7",
  attributes: { name: "Billing Copilot", user_id: 2, llm_ids: [], datasource_ids: [], tools: [] },
};

const renderDetails = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={["/admin/apps/7"]}>
        <Routes>
          <Route path="/admin/apps/:id" element={<AppDetails />} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>
  );

beforeEach(() => {
  jest.clearAllMocks();
  mockGranted = () => true;
  apiClient.get.mockImplementation((url) => {
    if (url === "/apps/7") return Promise.resolve({ data: { data: mockApp } });
    if (url === "/users/2") return Promise.resolve({ data: { data: { id: "2", attributes: { name: "Dev" } } } });
    if (url.startsWith("/analytics/") && url !== "/analytics/proxy-logs-for-app") {
      return Promise.resolve({ data: { labels: [], datasets: [] } });
    }
    return Promise.resolve({ data: { data: [] }, headers: {} });
  });
  appToolAPI.getAppTools.mockResolvedValue({ data: { data: [] } });
  agentService.getAgents.mockResolvedValue({ data: [] });
  agentService.listAgents.mockResolvedValue({ data: [] });
  jest.spyOn(console, "error").mockImplementation(() => {});
});

afterEach(() => {
  console.error.mockRestore();
});

let mockApp;

it("links an agent App to its agent page", async () => {
  mockApp = { ...app, attributes: { ...app.attributes, kind: "agent" } };
  renderDetails();
  const banner = await screen.findByTestId("agent-app-banner");
  expect(within(banner).getByRole("link")).toHaveAttribute("href", "/admin/agent-identities/7");
});

it("shows no agent link on an App that is not an agent", async () => {
  mockApp = { ...app, attributes: { ...app.attributes, kind: "app" } };
  renderDetails();
  await screen.findByText("App details");
  expect(screen.queryByTestId("agent-app-banner")).not.toBeInTheDocument();
});

// Switching the key on approves an agent, which takes apps:publish.
it.each([
  ["an agent, with apps:publish", "agent", true, true],
  ["an agent, without it", "agent", false, false],
  ["any other App, without it", "app", false, true],
])("offers to approve %s", async (_, kind, publish, offered) => {
  mockGranted = (p) => publish || p !== "apps:publish";
  mockApp = { ...app, attributes: { ...app.attributes, kind, credential_id: 5, ...(kind === "agent" && { agent_status: "active" }) } };
  const get = apiClient.get.getMockImplementation();
  apiClient.get.mockImplementation((url) =>
    url === "/credentials/5" ? Promise.resolve({ data: { data: { id: "5", attributes: { key_id: "k5", secret: "s", active: false } } } }) : get(url)
  );
  renderDetails();
  await screen.findByText("k5");
  expect(Boolean(screen.queryByRole("button", { name: "Approve this App" }))).toBe(offered);
});
