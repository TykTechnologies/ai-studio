import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import apiClient from "../../utils/apiClient";
import pubClient from "../../utils/pubClient";
import { PermissionsProvider } from "../../context/PermissionsContext";
import { clearIdentity } from "../../utils/identityStore";
import ToolList from "../../pages/ToolList";
import ToolDetails from "./ToolDetails";
import ToolForm from "./ToolForm";

// TAS-49 design 4.6 / D3 for Tools: badge, read-only external_id, the edit
// warning, read-only mode, and no external_id/managed_by in the PATCH body.

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn(), put: jest.fn(), delete: jest.fn() },
}));
jest.mock("../../utils/pubClient", () => ({
  __esModule: true,
  default: { get: jest.fn() },
}));
jest.mock("react-chartjs-2", () => ({ Line: () => <div data-testid="chart" />, Bar: () => null }));
jest.mock("../../context/EditionContext", () => ({
  useEdition: () => ({ isEnterprise: false }),
  useIsEnterprise: () => false,
}));
jest.mock("../../hooks/useSystemFeatures", () => ({ __esModule: true, default: () => ({ features: {} }) }));
// ToolList's docs link reads the config too; keep its fetch out of the
// counts below, while the managed-object hook still reads the real flag.
jest.mock("../../hooks/useConfig", () => ({
  __esModule: true,
  default: () => ({
    getDocsLink: () => "",
    fetchConfig: () => require("../../utils/pubClient").default.get("/auth/config").then((r) => r.data),
  }),
}));
jest.mock("./ImportOpenAPIWizard", () => ({ __esModule: true, default: () => null }));
jest.mock("../../../components/common/Icon", () => (props) => <div data-testid="mock-icon">{props.name}</div>);
jest.mock("../common/relationship-picker", () =>
  require("../../../test-utils/component-mocks").relationshipPickerMock,
);
jest.mock("../metadata/GovernedMetadataSummary", () => ({ __esModule: true, default: () => null }));
jest.mock("../common/UsedBySection", () => ({ __esModule: true, default: () => null }));

const managedAttrs = {
  name: "Managed Weather",
  description: "Forecasts",
  tool_type: "REST",
  oas_spec: "",
  privacy_score: 40,
  active: true,
  operations: [],
  file_stores: [],
  filters: [],
  namespace: "",
  rest_access_enabled: false,
  mcp_access_enabled: true,
  app_grantable: true,
  external_id: "tools/weather",
  managed_by: "tyk-operator",
  resource_version: "1732960000000000",
};
const plainAttrs = {
  ...managedAttrs,
  name: "Console Weather",
  external_id: "",
  managed_by: "",
  resource_version: "1",
};

const identity = {
  id: "9",
  attributes: {
    is_admin: false,
    has_admin_access: true,
    rbac_enabled: true,
    permissions: ["tools:read", "tools:write", "tools:delete", "tools:publish"],
  },
};

const setReadOnly = (readOnly) => {
  pubClient.get.mockImplementation((url) =>
    url === "/auth/config"
      ? Promise.resolve({ data: { externallyManagedReadOnly: readOnly } })
      : Promise.reject(new Error(`unexpected ${url}`)),
  );
};

const mockGets = () => {
  apiClient.get.mockImplementation((url) => {
    if (url === "/tools") {
      return Promise.resolve({
        data: {
          data: [
            { id: "7", attributes: managedAttrs },
            { id: "8", attributes: plainAttrs },
          ],
        },
        headers: { "x-total-count": "2", "x-total-pages": "1" },
      });
    }
    if (url === "/tools/7") return Promise.resolve({ data: { data: { id: "7", governed_metadata: {}, attributes: managedAttrs } } });
    if (url === "/tools/8") return Promise.resolve({ data: { data: { id: "8", governed_metadata: {}, attributes: plainAttrs } } });
    if (url === "/filters") return Promise.resolve({ data: [] });
    if (/^\/tools\/\d+\/operations$/.test(url)) return Promise.resolve({ data: { data: { operations: [] } } });
    if (url.startsWith("/analytics/")) return Promise.resolve({ data: { labels: [], datasets: [] } });
    return Promise.resolve({ data: { data: [] } });
  });
};

const renderAt = (path) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[path]}>
        <PermissionsProvider identity={identity}>
          <Routes>
            <Route path="/admin/tools" element={<ToolList />} />
            <Route path="/admin/tools/:id" element={<ToolDetails />} />
            <Route path="/admin/tools/edit/:id" element={<ToolForm />} />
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
  mockGets();
  apiClient.patch.mockResolvedValue({ data: { data: { id: "7", attributes: managedAttrs } } });
  apiClient.post.mockResolvedValue({ data: {} });
  apiClient.put.mockResolvedValue({ data: {} });
  Element.prototype.scrollIntoView = jest.fn();
});

describe("Tool list", () => {
  it("badges managed rows only; warn mode keeps their actions", async () => {
    setReadOnly(false);
    renderAt("/admin/tools");
    await screen.findByText("Managed Weather");
    const managedRow = screen.getByRole("row", { name: /Managed Weather/ });
    expect(within(managedRow).getByTestId("managed-badge")).toHaveTextContent("Externally managed (tyk-operator)");
    const plainRow = screen.getByRole("row", { name: /Console Weather/ });
    expect(within(plainRow).queryByTestId("managed-badge")).not.toBeInTheDocument();

    await waitFor(() => expect(pubClient.get).toHaveBeenCalledWith("/auth/config"));
    const menu = await openRowMenu("Managed Weather");
    expect(within(menu).getByRole("menuitem", { name: "Edit tool" })).not.toHaveAttribute("aria-disabled");
    expect(within(menu).getByRole("menuitem", { name: "Delete tool" })).not.toHaveAttribute("aria-disabled");
  });

  it("read-only mode disables edit, delete, toggle and bulk actions on managed rows only", async () => {
    setReadOnly(true);
    renderAt("/admin/tools");
    await screen.findByText("Managed Weather");
    await waitFor(() => expect(pubClient.get).toHaveBeenCalledWith("/auth/config"));

    let menu = await openRowMenu("Managed Weather");
    await waitFor(() =>
      expect(within(menu).getByRole("menuitem", { name: "Edit tool" })).toHaveAttribute("aria-disabled", "true"),
    );
    expect(within(menu).getByRole("menuitem", { name: "Delete tool" })).toHaveAttribute("aria-disabled", "true");
    expect(within(menu).getByRole("menuitem", { name: "Deactivate tool" })).toHaveAttribute("aria-disabled", "true");
    fireEvent.keyDown(menu, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("menu")).not.toBeInTheDocument());

    menu = await openRowMenu("Console Weather");
    expect(within(menu).getByRole("menuitem", { name: "Edit tool" })).not.toHaveAttribute("aria-disabled");
    fireEvent.keyDown(menu, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("menu")).not.toBeInTheDocument());

    fireEvent.click(screen.getByRole("checkbox", { name: "Select Console Weather" }));
    let toolbar = await screen.findByRole("toolbar", { name: "Bulk actions" });
    expect(within(toolbar).getByRole("button", { name: "Delete" })).toBeEnabled();

    fireEvent.click(screen.getByRole("checkbox", { name: "Select Managed Weather" }));
    toolbar = await screen.findByRole("toolbar", { name: "Bulk actions" });
    expect(within(toolbar).getByRole("button", { name: "Delete" })).toBeDisabled();
    expect(within(toolbar).getByRole("button", { name: "Activate" })).toBeDisabled();
  });

  it("asks for the config only when a managed object is listed", async () => {
    apiClient.get.mockImplementation((url) =>
      url === "/tools"
        ? Promise.resolve({ data: { data: [{ id: "8", attributes: plainAttrs }] }, headers: {} })
        : Promise.resolve({ data: { data: [] } }),
    );
    setReadOnly(true);
    renderAt("/admin/tools");
    await screen.findByText("Console Weather");
    expect(screen.queryByTestId("managed-badge")).not.toBeInTheDocument();
    expect(pubClient.get).not.toHaveBeenCalled();
  });
});

describe("Tool details", () => {
  it("shows the badge and the external_id; warn mode keeps Edit", async () => {
    setReadOnly(false);
    renderAt("/admin/tools/7");
    expect(await screen.findByTestId("managed-badge")).toHaveTextContent("Externally managed (tyk-operator)");
    expect(screen.getByTestId("external-id-field")).toHaveTextContent("tools/weather");
    await waitFor(() => expect(pubClient.get).toHaveBeenCalledWith("/auth/config"));
    expect(screen.getByRole("button", { name: /Edit tool/ })).toBeEnabled();
  });

  it("read-only mode disables Edit tool", async () => {
    setReadOnly(true);
    renderAt("/admin/tools/7");
    await screen.findByTestId("managed-badge");
    await waitFor(() => expect(screen.getByRole("button", { name: /Edit tool/ })).toBeDisabled());
  });

  it("an unmanaged tool shows neither badge nor external_id, even in read-only mode", async () => {
    setReadOnly(true);
    renderAt("/admin/tools/8");
    await screen.findByText("Tool details");
    await screen.findByRole("button", { name: /Edit tool/ });
    expect(screen.queryByTestId("managed-badge")).not.toBeInTheDocument();
    expect(screen.queryByTestId("external-id-field")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Edit tool/ })).toBeEnabled();
    expect(pubClient.get).not.toHaveBeenCalled();
  });
});

describe("Tool edit form", () => {
  it("warns, and the PATCH body carries neither external_id nor managed_by", async () => {
    setReadOnly(false);
    renderAt("/admin/tools/edit/7");
    await screen.findByDisplayValue("Managed Weather");
    expect(screen.getByTestId("managed-edit-banner")).toHaveTextContent(
      "Changes made here may be overwritten by the next reconcile from tyk-operator",
    );

    fireEvent.click(screen.getByRole("button", { name: /Update tool/ }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    const [url, body] = apiClient.patch.mock.calls[0];
    expect(url).toBe("/tools/7");
    expect(body.data.attributes).not.toHaveProperty("external_id");
    expect(body.data.attributes).not.toHaveProperty("managed_by");
    expect(body.data.attributes).not.toHaveProperty("resource_version");
    expect(body.data.attributes.name).toBe("Managed Weather");
  });

  it("read-only mode shows the notice instead of the form", async () => {
    setReadOnly(true);
    renderAt("/admin/tools/edit/7");
    expect(await screen.findByTestId("managed-read-only")).toHaveTextContent(
      "managed by tyk-operator and is read-only in this console",
    );
    expect(screen.queryByRole("button", { name: /Update tool/ })).not.toBeInTheDocument();
    expect(screen.getByTestId("managed-read-only-back")).toHaveAttribute("href", "/admin/tools/7");
  });

  it("an unmanaged tool's form has no banner", async () => {
    setReadOnly(true);
    renderAt("/admin/tools/edit/8");
    await screen.findByDisplayValue("Console Weather");
    expect(screen.queryByTestId("managed-edit-banner")).not.toBeInTheDocument();
    expect(screen.queryByTestId("managed-read-only")).not.toBeInTheDocument();
  });
});
