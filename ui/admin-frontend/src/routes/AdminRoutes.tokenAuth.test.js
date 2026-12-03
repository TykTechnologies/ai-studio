import React from "react";
import { render, screen } from "@testing-library/react";
import "@testing-library/jest-dom";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import AdminRoutes from "./AdminRoutes";
import { PermissionsProvider } from "../admin/context/PermissionsContext";
import { clearIdentity } from "../admin/utils/identityStore";
import { useIsEnterprise } from "../admin/context/EditionContext";

// The Token authentication page (TAS-51) exists only in the Enterprise
// Edition, and only full administrators may open it.

jest.mock("../admin/utils/pubClient", () => ({ __esModule: true, default: { get: jest.fn() } }));
jest.mock("../admin/utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(() => Promise.resolve({ data: { data: [] }, headers: {} })) },
}));
jest.mock("../admin/components/plugins/DynamicPluginRoute", () => ({
  usePluginRoutes: () => ({ routes: [], isLoading: false }),
}));
jest.mock("../admin/hooks/useSystemFeatures", () => ({ __esModule: true, default: () => ({ features: {} }) }));
jest.mock("../admin/context/EditionContext", () => ({ useIsEnterprise: jest.fn() }));
jest.mock("../admin/components/filters/FilterForm", () => ({ __esModule: true, default: () => null }));
jest.mock("../admin/pages/TokenAuthenticationSettings", () => ({
  __esModule: true,
  default: () => <div>Token authentication page</div>,
}));

const identity = (permissions, isAdmin) => ({
  id: "1",
  attributes: { is_admin: isAdmin, has_admin_access: true, rbac_enabled: !isAdmin, permissions },
});

const renderAt = (who) =>
  render(
    <MemoryRouter initialEntries={["/admin/token-authentication"]}>
      <PermissionsProvider identity={who}>
        <Routes>
          <Route path="/admin/*" element={<AdminRoutes uiOptions={{}} />} />
        </Routes>
      </PermissionsProvider>
    </MemoryRouter>,
  );

describe("Token authentication route", () => {
  beforeEach(() => clearIdentity());

  it("opens for a full administrator in the Enterprise Edition", async () => {
    useIsEnterprise.mockReturnValue(true);
    renderAt(identity(["*"], true));
    expect(await screen.findByText("Token authentication page")).toBeInTheDocument();
  });

  it("is not a page in the Community Edition", async () => {
    useIsEnterprise.mockReturnValue(false);
    renderAt(identity(["*"], true));
    expect(await screen.findByText("Page not found")).toBeInTheDocument();
    expect(screen.queryByText("Token authentication page")).not.toBeInTheDocument();
  });

  it("is refused to an administrator without full access", async () => {
    useIsEnterprise.mockReturnValue(true);
    renderAt(identity(["llms:read", "llms:write", "apps:read", "apps:write"], false));
    expect(await screen.findByText(/Full administrator access/)).toBeInTheDocument();
    expect(screen.queryByText("Token authentication page")).not.toBeInTheDocument();
  });
});
