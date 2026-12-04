import React from "react";
import { render, screen, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import apiClient from "../../utils/apiClient";
import pluginService from "../../services/pluginService";
import { PermissionsProvider } from "../../context/PermissionsContext";
import { clearIdentity } from "../../utils/identityStore";
import { tokenAuthResponse } from "../../../test-utils/tokenAuth";
import ToolDetails from "../tools/ToolDetails";
import DatasourceDetails from "../datasources/DatasourceDetails";
import ModelRouterDetails from "../model-routers/ModelRouterDetails";
import SemanticRouterDetails from "../semantic-routers/SemanticRouterDetails";
import PluginDetail from "../plugins/PluginDetail";

// TAS-51 task 11: the read-only Token authentication summary on the detail
// pages of tools, data sources, model routers, semantic routers and plugins
// with custom endpoints.

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn(), put: jest.fn() },
}));
jest.mock("../../utils/pubClient", () => ({ __esModule: true, default: { get: jest.fn(() => new Promise(() => {})) } }));
let mockEnterprise = true;
jest.mock("../../context/EditionContext", () => ({
  useIsEnterprise: () => mockEnterprise,
  useEdition: () => ({ isEnterprise: mockEnterprise }),
}));
jest.mock("../../hooks/useSystemFeatures", () => ({ __esModule: true, default: () => ({ features: {} }) }));
jest.mock("react-chartjs-2", () => ({ Line: () => null, Bar: () => null }));
jest.mock("../common/UsedBySection", () => ({ __esModule: true, default: () => null }));
jest.mock("../metadata/GovernedMetadataSummary", () => ({ __esModule: true, default: () => null }));
jest.mock("../plugins/PluginSchedules", () => ({ __esModule: true, default: () => null }));
jest.mock("../../services/pluginService", () => {
  const actual = jest.requireActual("../../services/pluginService");
  return { __esModule: true, ...actual, default: { ...actual.default, getPlugin: jest.fn() } };
});

const attrs = {
  name: "Thing", slug: "thing", description: "", active: true, workspace_id: 2, pools: [], routes: [], settings: {},
  tags: [], file_stores: [], filters: [], operations: [],
};
const record = (id) => ({ data: { data: { id, attributes: attrs } } });

const pages = [
  { resource: "tools", path: "/admin/tools/:id", element: <ToolDetails />, perm: "tools" },
  { resource: "datasources", path: "/admin/datasources/:id", element: <DatasourceDetails />, perm: "datasources" },
  { resource: "model-routers", path: "/admin/model-routers/:id", element: <ModelRouterDetails />, perm: "model-routers" },
  { resource: "semantic-routers", path: "/admin/semantic-routers/:id", element: <SemanticRouterDetails />, perm: "semantic-routers" },
  { resource: "plugins", path: "/admin/plugins/:id", element: <PluginDetail />, perm: "plugins" },
];

const identity = (permissions) => ({
  id: "9",
  attributes: { is_admin: false, has_admin_access: true, rbac_enabled: true, permissions },
});

const renderPage = ({ resource, path, element }, permissions) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[`/admin/${resource}/4`]}>
        <PermissionsProvider identity={identity(permissions)}>
          <Routes>
            <Route path={path} element={element} />
          </Routes>
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

describe.each(pages)("$resource detail page token authentication", (page) => {
  beforeEach(() => {
    jest.clearAllMocks();
    clearIdentity();
    mockEnterprise = true;
    const stored = { enabled: true, issuer_ids: [2], allow_app_keys: true };
    apiClient.get.mockImplementation((url) => {
      const ta = tokenAuthResponse(url, stored);
      if (ta) return ta;
      if (url === `/${page.resource}/4`) return Promise.resolve(record("4"));
      if (url === "/tools/4/operations") return Promise.resolve({ data: { data: { operations: [] } } });
      return Promise.resolve({ data: { data: [] }, headers: {} });
    });
    pluginService.getPlugin.mockResolvedValue({
      id: "4", name: "Webhooks", description: "", command: "file:///p", hookType: "custom_endpoint", hookTypes: [],
      isActive: true, namespace: "", config: {},
    });
  });

  it("shows the stored setting read-only, naming the accepted issuers", async () => {
    renderPage(page, [`${page.perm}:read`]);
    const summary = await screen.findByTestId("token-auth-summary");
    expect(await within(summary).findByText("Okta")).toBeInTheDocument();
    expect(within(summary).getByText("On: accepts access tokens.")).toBeInTheDocument();
    expect(within(summary).getByText("App keys: accepted too")).toBeInTheDocument();
    expect(within(summary).queryByRole("checkbox")).not.toBeInTheDocument();
    // Readers skip the issuer list call.
    expect(apiClient.get).not.toHaveBeenCalledWith("/token-auth/issuer-options");
  });

  it("is hidden in the Community Edition", async () => {
    mockEnterprise = false;
    renderPage(page, [`${page.perm}:read`]);
    await screen.findByTestId("auth-plugins-section");
    expect(screen.queryByTestId("token-auth-summary")).not.toBeInTheDocument();
    expect(apiClient.get).not.toHaveBeenCalledWith(`/${page.resource}/4/token-auth`);
  });
});
