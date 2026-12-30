import React from "react";
import { render, screen, fireEvent, waitFor, within, cleanup } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import AppDetails from "./AppDetails";

// The App detail page's OAuth client panel (TAS-51): shown in the
// Enterprise Edition only; approving reloads the App, rejecting leaves for
// the Apps list. The panel itself is tested in token-auth/AppTokenClient.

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
let mockEnterprise = true;
jest.mock("../../context/EditionContext", () => ({
  useEdition: () => ({ isEnterprise: mockEnterprise }),
}));
let mockGranted = () => true;
jest.mock("../../context/PermissionsContext", () => ({
  usePermissions: () => ({ can: (p) => mockGranted(p), canAny: () => true, canAll: () => true }),
}));
const mockNavigate = jest.fn();
jest.mock("react-router-dom", () => ({
  ...jest.requireActual("react-router-dom"),
  useNavigate: () => mockNavigate,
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

const pending = {
  app_id: 7, issuer_id: 1, tenant_id: "", client_id: "c1", approval_status: "pending",
  provisioned_permissions: ["billing.read"], provisioned_template_ids: [], issuer: { id: 1, name: "Entra", slug: "entra", enabled: true },
};

beforeEach(() => {
  jest.clearAllMocks();
  mockEnterprise = true;
  mockGranted = () => true;
  apiClient.get.mockImplementation((url) => {
    if (url === "/apps/7") return Promise.resolve({ data: { data: app } });
    if (url === "/apps/7/token-binding") return Promise.resolve({ data: { data: pending } });
    if (url === "/users/2") return Promise.resolve({ data: { data: { id: "2", attributes: { name: "Dev" } } } });
    if (url.startsWith("/analytics/") && url !== "/analytics/proxy-logs-for-app") {
      return Promise.resolve({ data: { labels: [], datasets: [] } });
    }
    return Promise.resolve({ data: { data: [] }, headers: {} });
  });
  apiClient.post.mockResolvedValue({ data: { data: {} } });
  appToolAPI.getAppTools.mockResolvedValue({ data: { data: [] } });
  agentService.getAgents.mockResolvedValue({ data: [] });
  agentService.listAgents.mockResolvedValue({ data: [] });
  jest.spyOn(console, "error").mockImplementation(() => {});
});

afterEach(() => {
  console.error.mockRestore();
});

const appLoads = () => apiClient.get.mock.calls.filter((c) => c[0] === "/apps/7").length;

it("reloads the App once its client is approved", async () => {
  renderDetails();
  const banner = await screen.findByTestId("token-client-pending");
  const before = appLoads();
  fireEvent.click(within(banner).getByRole("button", { name: "Approve" }));
  await waitFor(() => expect(apiClient.post).toHaveBeenCalledWith("/apps/7/token-binding/approve"));
  await waitFor(() => expect(appLoads()).toBeGreaterThan(before));
  expect(await screen.findByText("App approved successfully")).toBeInTheDocument();
});

it("says that a project's agent was approved or rejected, and stays on its page", async () => {
  const get = apiClient.get.getMockImplementation();
  const agent = { ...app, attributes: { ...app.attributes, kind: "agent", managed_by_project: true, project_id: 4 } };
  apiClient.get.mockImplementation((url) => (url === "/apps/7" ? Promise.resolve({ data: { data: agent } }) : get(url)));
  renderDetails();
  fireEvent.click(within(await screen.findByTestId("token-client-pending")).getByRole("button", { name: "Approve" }));
  expect(await screen.findByText("Agent approved successfully")).toBeInTheDocument();
  cleanup();

  renderDetails();
  const banner = await screen.findByTestId("token-client-pending");
  const before = appLoads();
  fireEvent.click(within(banner).getByRole("button", { name: "Reject" }));
  fireEvent.click(await screen.findByRole("button", { name: "Reject and revoke" }));
  expect(await screen.findByText("Agent rejected")).toBeInTheDocument();
  await waitFor(() => expect(appLoads()).toBeGreaterThan(before));
  expect(mockNavigate).not.toHaveBeenCalled();
});

it("stays on the page of a rejected agent that uses Workload Authorization Grants, which is kept", async () => {
  const get = apiClient.get.getMockImplementation();
  const agent = { ...app, attributes: { ...app.attributes, kind: "agent" } };
  apiClient.get.mockImplementation((url) => {
    if (url === "/apps/7") return Promise.resolve({ data: { data: agent } });
    if (url === "/apps/7/token-binding") return get(url).then((r) => ({ data: { data: { ...r.data.data, origin: "wag" } } }));
    return get(url);
  });
  renderDetails();
  const banner = await screen.findByTestId("token-client-pending");
  const before = appLoads();
  fireEvent.click(within(banner).getByRole("button", { name: "Reject" }));
  fireEvent.click(await screen.findByRole("button", { name: "Reject and revoke" }));
  expect(await screen.findByText("Agent rejected")).toBeInTheDocument();
  await waitFor(() => expect(appLoads()).toBeGreaterThan(before));
  expect(mockNavigate).not.toHaveBeenCalled();
});

it("returns to the Apps list once the App is rejected", async () => {
  renderDetails();
  fireEvent.click(within(await screen.findByTestId("token-client-pending")).getByRole("button", { name: "Reject" }));
  fireEvent.click(await screen.findByRole("button", { name: "Reject and delete" }));
  await waitFor(() =>
    expect(mockNavigate).toHaveBeenCalledWith("/admin/apps", {
      state: { snackbar: { message: "App rejected and deleted", severity: "success" } },
    }),
  );
});

it("gates Approve on apps:publish and Reject on apps:delete", async () => {
  mockGranted = (p) => p !== "apps:publish";
  renderDetails();
  let banner = await screen.findByTestId("token-client-pending");
  expect(within(banner).queryByRole("button", { name: "Approve" })).not.toBeInTheDocument();
  expect(within(banner).getByRole("button", { name: "Reject" })).toBeInTheDocument();
  cleanup();

  mockGranted = (p) => p !== "apps:delete";
  renderDetails();
  banner = await screen.findByTestId("token-client-pending");
  expect(within(banner).getByRole("button", { name: "Approve" })).toBeInTheDocument();
  expect(within(banner).queryByRole("button", { name: "Reject" })).not.toBeInTheDocument();
});

it("has no OAuth client panel in the Community Edition", async () => {
  mockEnterprise = false;
  renderDetails();
  await screen.findByText("Billing Copilot");
  expect(screen.queryByTestId("token-client-panel")).not.toBeInTheDocument();
  expect(apiClient.get).not.toHaveBeenCalledWith("/apps/7/token-binding");
});

it("shows the App's budget in the Enterprise Edition only", async () => {
  const { unmount } = renderDetails();
  expect(await screen.findByText(/^Budget.*:$/)).toBeInTheDocument();
  unmount();
  mockEnterprise = false;
  renderDetails();
  await screen.findAllByText("Billing Copilot");
  await waitFor(() => expect(apiClient.get).toHaveBeenCalledWith("/analytics/budget-usage-for-app", expect.anything()));
  expect(screen.queryByText(/^Budget.*:$/)).not.toBeInTheDocument();
});

describe("the button that switches the App's key on", () => {
  const waiting = { governance_flags: { oauth2_pending_approval: "true" } };
  const load = (metadata, extra = {}, binding = pending) => {
    const get = apiClient.get.getMockImplementation();
    const attributes = { ...app.attributes, is_active: false, credential_id: 9, metadata, ...extra };
    apiClient.get.mockImplementation((url) => {
      if (url === "/apps/7") return Promise.resolve({ data: { data: { ...app, attributes } } });
      if (url === "/apps/7/token-binding") {
        return binding ? Promise.resolve({ data: { data: binding } }) : Promise.reject({ response: { status: 404 } });
      }
      if (url === "/credentials/9") {
        return Promise.resolve({ data: { data: { id: "9", attributes: { key_id: "k", secret: "s", active: false } } } });
      }
      return get(url);
    });
  };
  const button = () => screen.queryByRole("button", { name: "Approve this App" });

  it("is left out while the App waits in the token approvals: it would not approve it", async () => {
    load(waiting);
    renderDetails();
    await screen.findByTestId("token-client-pending");
    await screen.findByTestId("app-status");
    expect(button()).not.toBeInTheDocument();
  });

  it("is offered to an App that waits for its key only", async () => {
    load({});
    renderDetails();
    await screen.findByTestId("app-status");
    expect(button()).toBeInTheDocument();
  });

  it("comes back when the pending client of an App was removed: nothing else approves it", async () => {
    load(waiting, {}, null);
    renderDetails();
    expect(await screen.findByRole("button", { name: "Approve this App" })).toBeInTheDocument();
    expect(screen.queryByTestId("token-client-pending")).not.toBeInTheDocument();
  });

  it("stays when the OAuth client cannot be loaded, as the section then offers nothing", async () => {
    load(waiting);
    const get = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url) =>
      url === "/apps/7/token-binding" ? Promise.reject({ response: { status: 500 } }) : get(url)
    );
    renderDetails();
    expect(await screen.findByRole("button", { name: "Approve this App" })).toBeInTheDocument();
    expect(screen.queryByTestId("token-client-pending")).not.toBeInTheDocument();
  });

  it("gives way to the approval of an agent whose pending client was removed", async () => {
    load(waiting, { kind: "agent", awaiting_approval: true }, null);
    renderDetails();
    const banner = await screen.findByTestId("token-client-pending");
    expect(within(banner).getByRole("button", { name: "Approve" })).toBeInTheDocument();
    expect(button()).not.toBeInTheDocument();
  });

  it("stays where there is no OAuth client section", async () => {
    mockEnterprise = false;
    load(waiting);
    renderDetails();
    await screen.findByTestId("app-status");
    expect(button()).toBeInTheDocument();
  });
});
