import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import apiClient, { appToolAPI } from "../../utils/apiClient";
import pubClient from "../../utils/pubClient";
import agentService from "../../services/agentService";
import { PermissionsProvider } from "../../context/PermissionsContext";
import { clearIdentity } from "../../utils/identityStore";
import AppList from "../../pages/AppList";
import AppDetails from "./AppDetails";
import AppForm from "./AppForm";

// TAS-49 design 4.6 / D3 for Apps: badge, read-only external_id, the edit
// warning, read-only mode, and no external_id/managed_by in the PATCH body.

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn(), put: jest.fn(), delete: jest.fn() },
  appToolAPI: { listAvailableTools: jest.fn(), getAppTools: jest.fn() },
}));
jest.mock("../../utils/pubClient", () => ({
  __esModule: true,
  default: { get: jest.fn() },
}));
jest.mock("react-chartjs-2", () => ({ Line: () => null }));
jest.mock("../common/UsedBySection", () => () => null);
jest.mock("../../services/agentService", () => ({
  __esModule: true,
  default: { getAgents: jest.fn(), listAgents: jest.fn() },
}));
jest.mock("../../context/EditionContext", () => ({
  useEdition: () => ({ isEnterprise: false }),
  useIsEnterprise: () => false,
}));
jest.mock("../../hooks/useSystemFeatures", () => ({ __esModule: true, default: () => ({ features: {} }) }));
jest.mock("../../../components/common/Icon", () => (props) => <div data-testid="mock-icon">{props.name}</div>);
jest.mock("../common/relationship-picker", () =>
  require("../../../test-utils/component-mocks").relationshipPickerMock,
);

const managedAttrs = {
  name: "Managed Bot",
  description: "applied",
  user_id: 1,
  llm_ids: [],
  datasource_ids: [],
  tool_ids: [],
  plugin_resources: [],
  monthly_budget: null,
  budget_start_date: null,
  namespace: "",
  metadata: {},
  credential_id: null,
  credential_active: null,
  is_active: true,
  external_id: "apps/sales-bot",
  managed_by: "tyk-operator",
  resource_version: "1732960000000000",
};
const plainAttrs = { ...managedAttrs, name: "Console Bot", external_id: "", managed_by: "", resource_version: "1" };

const identity = {
  id: "1",
  attributes: {
    is_admin: false,
    has_admin_access: true,
    rbac_enabled: true,
    permissions: ["apps:read", "apps:write", "apps:delete", "apps:publish"],
  },
};

const setReadOnly = (readOnly) => {
  pubClient.get.mockImplementation((url) =>
    url === "/auth/config"
      ? Promise.resolve({ data: { externallyManagedReadOnly: readOnly } })
      : Promise.reject(new Error(`unexpected ${url}`)),
  );
};

const renderAt = (path) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[path]}>
        <PermissionsProvider identity={identity}>
          <Routes>
            <Route path="/admin/apps" element={<AppList />} />
            <Route path="/admin/apps/:id" element={<AppDetails />} />
            <Route path="/admin/apps/edit/:id" element={<AppForm />} />
          </Routes>
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

const openRowMenu = async (name) => {
  await screen.findByText(name);
  const row = screen.getByRole("row", { name: new RegExp(name) });
  fireEvent.click(within(row).getByRole("button", { name: `Actions for ${name}` }));
  return screen.findByRole("menu");
};

beforeEach(() => {
  jest.clearAllMocks();
  clearIdentity();
  localStorage.clear();
  apiClient.get.mockImplementation((url) => {
    if (url === "/apps") {
      return Promise.resolve({
        data: { data: [{ id: "5", attributes: managedAttrs }, { id: "6", attributes: plainAttrs }] },
        headers: { "x-total-count": "2", "x-total-pages": "1" },
      });
    }
    if (url === "/apps/5") return Promise.resolve({ data: { data: { id: "5", attributes: managedAttrs } } });
    if (url === "/apps/6") return Promise.resolve({ data: { data: { id: "6", attributes: plainAttrs } } });
    if (url === "/users/1") return Promise.resolve({ data: { data: { id: "1", attributes: { name: "Ada" } } } });
    if (url === "/users") return Promise.resolve({ data: { data: [{ id: "1", attributes: { name: "Ada" } }] } });
    if (url.startsWith("/analytics/") && url !== "/analytics/proxy-logs-for-app") {
      return Promise.resolve({ data: { labels: [], datasets: [] } });
    }
    return Promise.resolve({ data: { data: [] }, headers: {} });
  });
  appToolAPI.listAvailableTools.mockResolvedValue({ data: { data: [] } });
  appToolAPI.getAppTools.mockResolvedValue({ data: { data: [] } });
  agentService.getAgents.mockResolvedValue({ data: [] });
  agentService.listAgents.mockResolvedValue({ data: [] });
  apiClient.patch.mockResolvedValue({ data: { data: { id: "5" } } });
  Element.prototype.scrollIntoView = jest.fn();
});

describe("App list", () => {
  it("badges the managed App only; warn mode keeps Edit and Delete", async () => {
    setReadOnly(false);
    renderAt("/admin/apps");
    await screen.findByText("Managed Bot");
    const managedRow = screen.getByRole("row", { name: /Managed Bot/ });
    expect(within(managedRow).getByTestId("managed-badge")).toHaveTextContent("Externally managed (tyk-operator)");
    expect(within(screen.getByRole("row", { name: /Console Bot/ })).queryByTestId("managed-badge")).not.toBeInTheDocument();
    await waitFor(() => expect(pubClient.get).toHaveBeenCalledWith("/auth/config"));
    const menu = await openRowMenu("Managed Bot");
    expect(within(menu).getByRole("menuitem", { name: "Edit app" })).not.toHaveAttribute("aria-disabled");
    expect(within(menu).getByRole("menuitem", { name: "Delete app" })).not.toHaveAttribute("aria-disabled");
  });

  it("read-only mode disables Edit, Delete and bulk actions for the managed App only", async () => {
    setReadOnly(true);
    renderAt("/admin/apps");
    await screen.findByText("Managed Bot");
    await waitFor(() => expect(pubClient.get).toHaveBeenCalledWith("/auth/config"));
    const menu = await openRowMenu("Managed Bot");
    await waitFor(() =>
      expect(within(menu).getByRole("menuitem", { name: "Edit app" })).toHaveAttribute("aria-disabled", "true"),
    );
    expect(within(menu).getByRole("menuitem", { name: "Delete app" })).toHaveAttribute("aria-disabled", "true");
    fireEvent.keyDown(menu, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("menu")).not.toBeInTheDocument());

    fireEvent.click(screen.getByRole("checkbox", { name: "Select Console Bot" }));
    let toolbar = await screen.findByRole("toolbar", { name: "Bulk actions" });
    expect(within(toolbar).getByRole("button", { name: "Delete" })).toBeEnabled();
    fireEvent.click(screen.getByRole("checkbox", { name: "Select Managed Bot" }));
    toolbar = await screen.findByRole("toolbar", { name: "Bulk actions" });
    expect(within(toolbar).getByRole("button", { name: "Delete" })).toBeDisabled();
  });
});

describe("App details", () => {
  it("shows the badge and external_id; warn mode keeps Edit app", async () => {
    setReadOnly(false);
    renderAt("/admin/apps/5");
    expect(await screen.findByTestId("managed-badge")).toHaveTextContent("Externally managed (tyk-operator)");
    expect(screen.getByTestId("external-id-field")).toHaveTextContent("apps/sales-bot");
    await waitFor(() => expect(pubClient.get).toHaveBeenCalledWith("/auth/config"));
    expect(screen.getByRole("button", { name: /Edit app/ })).toBeEnabled();
  });

  it("read-only mode disables Edit app", async () => {
    setReadOnly(true);
    renderAt("/admin/apps/5");
    await screen.findByTestId("managed-badge");
    await waitFor(() => expect(screen.getByRole("button", { name: /Edit app/ })).toBeDisabled());
  });

  it("an unmanaged App has no badge or external_id", async () => {
    setReadOnly(true);
    renderAt("/admin/apps/6");
    await screen.findByRole("button", { name: /Edit app/ });
    expect(screen.queryByTestId("managed-badge")).not.toBeInTheDocument();
    expect(screen.queryByTestId("external-id-field")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Edit app/ })).toBeEnabled();
  });
});

describe("App edit form", () => {
  it("warns, and the PATCH body carries neither external_id nor managed_by", async () => {
    setReadOnly(false);
    renderAt("/admin/apps/edit/5");
    await screen.findByDisplayValue("Managed Bot");
    expect(screen.getByTestId("managed-edit-banner")).toHaveTextContent(
      "Changes made here may be overwritten by the next reconcile from tyk-operator",
    );
    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    const [url, body] = apiClient.patch.mock.calls.find(([u]) => u === "/apps/5");
    expect(url).toBe("/apps/5");
    expect(body.data.attributes).not.toHaveProperty("external_id");
    expect(body.data.attributes).not.toHaveProperty("managed_by");
    expect(body.data.attributes).not.toHaveProperty("resource_version");
    expect(body.data.attributes.name).toBe("Managed Bot");
  });

  it("read-only mode shows the notice instead of the form", async () => {
    setReadOnly(true);
    renderAt("/admin/apps/edit/5");
    expect(await screen.findByTestId("managed-read-only")).toHaveTextContent("managed by tyk-operator");
    expect(screen.queryByRole("button", { name: "Update app" })).not.toBeInTheDocument();
  });

  it("an unmanaged App's form has no banner", async () => {
    setReadOnly(true);
    renderAt("/admin/apps/edit/6");
    await screen.findByDisplayValue("Console Bot");
    expect(screen.queryByTestId("managed-edit-banner")).not.toBeInTheDocument();
  });
});
