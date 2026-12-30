import React from "react";
import { render, screen } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route, useLocation } from "react-router-dom";
import AdminRoutes from "./AdminRoutes";
import { PermissionsProvider } from "../admin/context/PermissionsContext";
import apiClient from "../admin/utils/apiClient";
import testTheme from "../admin/utils/testTheme";
import { clearIdentity } from "../admin/utils/identityStore";

jest.mock("../admin/utils/pubClient", () => ({
  __esModule: true,
  default: { get: jest.fn() },
}));
jest.mock("../admin/utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(() => Promise.resolve({ data: { data: [] }, headers: {} })) },
}));
jest.mock("../admin/components/plugins/DynamicPluginRoute", () => ({
  usePluginRoutes: () => ({ routes: [], isLoading: false }),
}));
jest.mock("../admin/hooks/useSystemFeatures", () => ({
  __esModule: true,
  default: () => ({ features: { feature_groups: false, feature_model_router: true } }),
}));
// The pages the redirects land on are stubbed; everything else in routes.js
// loads for real so the test exercises the real descriptors.
jest.mock("../admin/components/llms/LLMForm", () => ({
  __esModule: true,
  default: () => <div>LLM form page</div>,
}));
jest.mock("../admin/components/tools/ToolForm", () => ({
  __esModule: true,
  default: () => <div>Tool form page</div>,
}));
// FilterForm pulls in a prismjs stylesheet from node_modules that Jest does not transform.
jest.mock("../admin/components/filters/FilterForm", () => ({
  __esModule: true,
  default: () => <div>Filter form page</div>,
}));
jest.mock("../admin/pages/TykConnectionForm", () => ({
  __esModule: true,
  default: () => <div>Tyk connection form page</div>,
}));
jest.mock("../admin/pages/MetadataCompliance", () => ({
  __esModule: true,
  default: () => <div>Metadata coverage page</div>,
}));

const fullAdmin = { id: "1", attributes: { is_admin: true, has_admin_access: true, rbac_enabled: false, permissions: ["*"] } };

const LocationProbe = () => {
  const location = useLocation();
  return <div data-testid="location">{location.pathname}</div>;
};

const renderAt = (path, identity = fullAdmin) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[path]}>
        <PermissionsProvider identity={identity}>
          <Routes>
            <Route
              path="/admin/*"
              element={
                <>
                  <LocationProbe />
                  <AdminRoutes uiOptions={{}} />
                </>
              }
            />
          </Routes>
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

describe("AdminRoutes", () => {
  beforeEach(() => clearIdentity());

  it("redirects the :resource/:id/edit shape to the real edit route", async () => {
    renderAt("/admin/llms/7/edit");
    expect(await screen.findByText("LLM form page")).toBeInTheDocument();
    expect(screen.getByTestId("location")).toHaveTextContent("/admin/llms/edit/7");
  });

  it("redirects tools/:id/edit as well", async () => {
    renderAt("/admin/tools/3/edit");
    expect(await screen.findByText("Tool form page")).toBeInTheDocument();
    expect(screen.getByTestId("location")).toHaveTextContent("/admin/tools/edit/3");
  });

  // tkg.13: a Tyk connection has no separate detail page; its id URL opens
  // the connection's page (the form) instead of Page not found.
  it("opens a Tyk connection at tyk-connections/:id and tyk-connections/:id/edit", async () => {
    for (const path of ["/admin/tyk-connections/1", "/admin/tyk-connections/1/edit"]) {
      const { unmount } = renderAt(path);
      expect(await screen.findByText("Tyk connection form page")).toBeInTheDocument();
      expect(screen.getByTestId("location")).toHaveTextContent("/admin/tyk-connections/edit/1");
      unmount();
    }
  });

  it("keeps tyk-connections/new on the new-connection form", async () => {
    renderAt("/admin/tyk-connections/new");
    expect(await screen.findByText("Tyk connection form page")).toBeInTheDocument();
    expect(screen.getByTestId("location")).toHaveTextContent("/admin/tyk-connections/new");
  });

  it("shows a Page not found page with a link back to the overview for unknown paths", async () => {
    renderAt("/admin/nope");
    expect(await screen.findByText("Page not found")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /back to overview/i })).toHaveAttribute("href", "/admin");
  });

  it("keeps the old metadata/compliance path working as a redirect to metadata/coverage", async () => {
    renderAt("/admin/metadata/compliance");
    expect(await screen.findByText("Metadata coverage page")).toBeInTheDocument();
    expect(screen.getByTestId("location")).toHaveTextContent("/admin/metadata/coverage");
  });

  it("serves metadata/coverage directly", async () => {
    renderAt("/admin/metadata/coverage");
    expect(await screen.findByText("Metadata coverage page")).toBeInTheDocument();
  });
});

describe("cost by repository", () => {
  const reader = (...permissions) => ({ id: "2", attributes: { is_admin: false, has_admin_access: true, rbac_enabled: true, permissions } });
  const asked = () => apiClient.get.mock.calls.map(([url]) => url).filter((url) => url.startsWith("/analytics/"));

  it("needs permission to read analytics", async () => {
    apiClient.get.mockClear();
    const { unmount } = renderAt("/admin/coding-sessions", reader("analytics:read"));
    expect(await screen.findByText("Cost by repository")).toBeInTheDocument();
    expect(asked()).toContain("/analytics/repository-usage");
    unmount();

    apiClient.get.mockClear();
    renderAt("/admin/coding-sessions", reader("proxy-logs:read"));
    expect(await screen.findByTestId("permission-denied-panel")).toBeInTheDocument();
    expect(screen.queryByText("Cost by repository")).not.toBeInTheDocument();
    expect(asked()).toEqual([]);
  });
});
