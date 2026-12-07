import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import apiClient from "../../utils/apiClient";
import pubClient from "../../utils/pubClient";
import pluginService from "../../services/pluginService";
import { PermissionsProvider } from "../../context/PermissionsContext";
import { clearIdentity } from "../../utils/identityStore";
import LLMList from "../../pages/LLMList";
import LLMDetails from "./LLMDetails";
import LLMForm from "./LLMForm";

// TAS-49 design 4.6 / D3: a model provider applied by external_id shows
// "Externally managed (<managed_by>)", its external_id read-only, a warning
// in its edit form, and with EXTERNALLY_MANAGED_READ_ONLY no edit, delete
// or activate. The form never sends external_id or managed_by.

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn(), put: jest.fn(), delete: jest.fn() },
}));
jest.mock("../../utils/pubClient", () => ({
  __esModule: true,
  default: { get: jest.fn() },
}));
jest.mock("react-chartjs-2", () => ({ Line: () => <div data-testid="chart" /> }));
jest.mock("../../context/EditionContext", () => ({
  useEdition: () => ({ isEnterprise: false }),
}));
jest.mock("../../hooks/useSystemFeatures", () => ({ __esModule: true, default: () => ({ features: {} }) }));
jest.mock("../../services/pluginService", () => ({
  __esModule: true,
  default: { listPlugins: jest.fn(), getAvailableHookTypes: jest.fn(), getHookTypeLabel: jest.fn() },
}));
jest.mock("../metadata/GovernedMetadataSummary", () => ({ __esModule: true, default: () => null }));
jest.mock("../common/UsedBySection", () => ({ __esModule: true, default: () => null }));
jest.mock("../common/ExportProxyLogsModal", () => ({ __esModule: true, default: () => null }));

const managedAttrs = {
  name: "Managed OpenAI",
  short_description: "applied",
  vendor: "openai",
  api_endpoint: "https://api.openai.com/v1",
  api_key: "[redacted]",
  privacy_score: 50,
  active: true,
  credential_status: "ok",
  filters: [],
  plugins: [],
  allowed_models: [],
  default_model: "gpt-4o",
  namespace: "",
  external_id: "llms/prod-openai",
  managed_by: "tyk-operator",
  resource_version: "1732960000000000",
};
const plainAttrs = {
  ...managedAttrs,
  name: "Console OpenAI",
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
    permissions: ["llms:read", "llms:write", "llms:delete", "llms:publish"],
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
    if (url === "/llms") {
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
    if (url === "/llms/7") return Promise.resolve({ data: { data: { id: "7", attributes: managedAttrs } } });
    if (url === "/llms/8") return Promise.resolve({ data: { data: { id: "8", attributes: plainAttrs } } });
    if (url === "/filters") return Promise.resolve({ data: [] });
    if (url === "/analytics/usage") return Promise.resolve({ data: { labels: [], datasets: [] } });
    if (url === "/analytics/budget-usage") return Promise.resolve({ data: [] });
    if (url === "/analytics/total-cost-per-vendor-and-model") return Promise.resolve({ data: [] });
    if (url === "/analytics/proxy-logs-for-llm") {
      return Promise.resolve({ data: { data: [], meta: { total_count: 0, total_pages: 0 } } });
    }
    return Promise.resolve({ data: { data: [] } });
  });
};

const renderAt = (path) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[path]}>
        <PermissionsProvider identity={identity}>
          <Routes>
            <Route path="/admin/llms" element={<LLMList />} />
            <Route path="/admin/llms/:id" element={<LLMDetails />} />
            <Route path="/admin/llms/edit/:id" element={<LLMForm />} />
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
  pluginService.listPlugins.mockResolvedValue({ data: [] });
  pluginService.getAvailableHookTypes.mockReturnValue([]);
  pluginService.getHookTypeLabel.mockImplementation((t) => t);
  apiClient.patch.mockResolvedValue({ data: { data: { id: "7", attributes: managedAttrs } } });
  apiClient.put.mockResolvedValue({ data: {} });
  Element.prototype.scrollIntoView = jest.fn();
});

describe("LLM list", () => {
  it("badges managed rows only; warn mode keeps their actions", async () => {
    setReadOnly(false);
    renderAt("/admin/llms");
    await screen.findByText("Managed OpenAI");
    const managedRow = screen.getByRole("row", { name: /Managed OpenAI/ });
    expect(within(managedRow).getByTestId("managed-badge")).toHaveTextContent("Externally managed (tyk-operator)");
    const plainRow = screen.getByRole("row", { name: /Console OpenAI/ });
    expect(within(plainRow).queryByTestId("managed-badge")).not.toBeInTheDocument();

    await waitFor(() => expect(pubClient.get).toHaveBeenCalledWith("/auth/config"));
    const menu = await openRowMenu("Managed OpenAI");
    expect(within(menu).getByRole("menuitem", { name: "Edit model provider" })).not.toHaveAttribute("aria-disabled");
    expect(within(menu).getByRole("menuitem", { name: "Delete model provider" })).not.toHaveAttribute("aria-disabled");
  });

  it("read-only mode disables edit, delete, toggle and bulk actions on managed rows only", async () => {
    setReadOnly(true);
    renderAt("/admin/llms");
    await screen.findByText("Managed OpenAI");
    await waitFor(() => expect(pubClient.get).toHaveBeenCalledWith("/auth/config"));

    let menu = await openRowMenu("Managed OpenAI");
    await waitFor(() =>
      expect(within(menu).getByRole("menuitem", { name: "Edit model provider" })).toHaveAttribute("aria-disabled", "true"),
    );
    expect(within(menu).getByRole("menuitem", { name: "Delete model provider" })).toHaveAttribute("aria-disabled", "true");
    expect(within(menu).getByRole("menuitem", { name: "Deactivate model provider" })).toHaveAttribute("aria-disabled", "true");
    fireEvent.keyDown(menu, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("menu")).not.toBeInTheDocument());

    menu = await openRowMenu("Console OpenAI");
    expect(within(menu).getByRole("menuitem", { name: "Edit model provider" })).not.toHaveAttribute("aria-disabled");
    fireEvent.keyDown(menu, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("menu")).not.toBeInTheDocument());

    fireEvent.click(screen.getByRole("checkbox", { name: "Select Console OpenAI" }));
    let toolbar = await screen.findByRole("toolbar", { name: "Bulk actions" });
    expect(within(toolbar).getByRole("button", { name: "Delete" })).toBeEnabled();

    fireEvent.click(screen.getByRole("checkbox", { name: "Select Managed OpenAI" }));
    toolbar = await screen.findByRole("toolbar", { name: "Bulk actions" });
    expect(within(toolbar).getByRole("button", { name: "Delete" })).toBeDisabled();
    expect(within(toolbar).getByRole("button", { name: "Activate" })).toBeDisabled();
  });

  it("asks for the config only when a managed object is listed", async () => {
    apiClient.get.mockImplementation((url) =>
      url === "/llms"
        ? Promise.resolve({ data: { data: [{ id: "8", attributes: plainAttrs }] }, headers: {} })
        : Promise.resolve({ data: { data: [] } }),
    );
    setReadOnly(true);
    renderAt("/admin/llms");
    await screen.findByText("Console OpenAI");
    expect(screen.queryByTestId("managed-badge")).not.toBeInTheDocument();
    expect(pubClient.get).not.toHaveBeenCalled();
  });
});

describe("LLM details", () => {
  it("shows the badge and the external_id; warn mode keeps Edit", async () => {
    setReadOnly(false);
    renderAt("/admin/llms/7");
    expect(await screen.findByTestId("managed-badge")).toHaveTextContent("Externally managed (tyk-operator)");
    expect(screen.getByTestId("external-id-field")).toHaveTextContent("llms/prod-openai");
    await waitFor(() => expect(pubClient.get).toHaveBeenCalledWith("/auth/config"));
    screen.getAllByRole("button", { name: /Edit model provider/ }).forEach((b) => expect(b).toBeEnabled());
  });

  it("read-only mode disables Edit and Deactivate", async () => {
    setReadOnly(true);
    renderAt("/admin/llms/7");
    await screen.findByTestId("managed-badge");
    await waitFor(() =>
      screen.getAllByRole("button", { name: /Edit model provider/ }).forEach((b) => expect(b).toBeDisabled()),
    );
    expect(screen.getAllByRole("button", { name: /Edit model provider/ })).toHaveLength(2);
    const deactivate = screen.getAllByRole("button", { name: /Deactivate model provider/ });
    expect(deactivate).toHaveLength(2);
    deactivate.forEach((b) => expect(b).toBeDisabled());
  });

  it("an unmanaged provider shows neither badge nor external_id, even in read-only mode", async () => {
    setReadOnly(true);
    renderAt("/admin/llms/8");
    await screen.findByText("Model provider details");
    await screen.findAllByRole("button", { name: /Edit model provider/ });
    expect(screen.queryByTestId("managed-badge")).not.toBeInTheDocument();
    expect(screen.queryByTestId("external-id-field")).not.toBeInTheDocument();
    screen.getAllByRole("button", { name: /Edit model provider/ }).forEach((b) => expect(b).toBeEnabled());
    expect(pubClient.get).not.toHaveBeenCalled();
  });
});

describe("LLM edit form", () => {
  it("warns, and the PATCH body carries neither external_id nor managed_by", async () => {
    setReadOnly(false);
    renderAt("/admin/llms/edit/7");
    await screen.findByDisplayValue("Managed OpenAI");
    expect(screen.getByTestId("managed-edit-banner")).toHaveTextContent(
      "Changes made here may be overwritten by the next reconcile from tyk-operator",
    );

    fireEvent.click(screen.getByRole("button", { name: /Update model provider/ }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    const [url, body] = apiClient.patch.mock.calls[0];
    expect(url).toBe("/llms/7");
    expect(body.data.attributes).not.toHaveProperty("external_id");
    expect(body.data.attributes).not.toHaveProperty("managed_by");
    expect(body.data.attributes).not.toHaveProperty("resource_version");
    expect(body.data.attributes.name).toBe("Managed OpenAI");
  });

  it("read-only mode shows the notice instead of the form", async () => {
    setReadOnly(true);
    renderAt("/admin/llms/edit/7");
    expect(await screen.findByTestId("managed-read-only")).toHaveTextContent(
      "managed by tyk-operator and is read-only in this console",
    );
    expect(screen.queryByRole("button", { name: /Update model provider/ })).not.toBeInTheDocument();
    expect(screen.getByTestId("managed-read-only-back")).toHaveAttribute("href", "/admin/llms/7");
  });

  it("an unmanaged provider's form has no banner", async () => {
    setReadOnly(true);
    renderAt("/admin/llms/edit/8");
    await screen.findByDisplayValue("Console OpenAI");
    expect(screen.queryByTestId("managed-edit-banner")).not.toBeInTheDocument();
    expect(screen.queryByTestId("managed-read-only")).not.toBeInTheDocument();
  });
});
