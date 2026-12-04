import React from "react";
import { render, screen, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import apiClient from "../../utils/apiClient";
import LLMDetails from "./LLMDetails";
import { PermissionsProvider } from "../../context/PermissionsContext";
import { clearIdentity } from "../../utils/identityStore";

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn() },
}));
jest.mock("../../utils/pubClient", () => ({
  __esModule: true,
  default: { get: jest.fn() },
}));
jest.mock("react-chartjs-2", () => ({ Line: () => <div data-testid="chart" /> }));
let mockEnterprise = true;
jest.mock("../../context/EditionContext", () => ({
  useEdition: () => ({ isEnterprise: mockEnterprise }),
}));
jest.mock("../metadata/GovernedMetadataSummary", () => ({
  __esModule: true,
  default: () => null,
}));
jest.mock("../common/UsedBySection", () => ({
  __esModule: true,
  default: () => null,
}));
jest.mock("../common/ExportProxyLogsModal", () => ({
  __esModule: true,
  default: () => null,
}));

const llm = (active) => ({
  data: {
    data: {
      id: "7",
      attributes: {
        name: "OpenAI Prod",
        vendor: "openai",
        active,
        privacy_score: 2,
        api_endpoint: "https://api.openai.com",
        credential_status: "ok",
      },
    },
  },
});

const identity = (permissions) => ({
  id: "9",
  attributes: { is_admin: false, has_admin_access: true, rbac_enabled: true, permissions },
});

const renderWith = (permissions) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={["/admin/llms/7"]}>
        <PermissionsProvider identity={identity(permissions)}>
          <Routes>
            <Route path="/admin/llms/:id" element={<LLMDetails />} />
          </Routes>
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

let tokenAuth;
let issuerOptions;

const mockGets = (active = true) => {
  apiClient.get.mockImplementation((url) => {
    if (url === "/llms/7/token-auth") return Promise.resolve({ data: { data: tokenAuth } });
    if (url === "/token-auth/issuer-options") {
      return issuerOptions === null ? Promise.reject({ response: { status: 403 } }) : Promise.resolve({ data: { data: issuerOptions } });
    }
    if (url === "/llms/7") return Promise.resolve(llm(active));
    if (url === "/analytics/proxy-logs-for-llm") {
      return Promise.resolve({ data: { data: [], meta: { total_count: 0, total_pages: 0 } } });
    }
    if (url === "/analytics/usage") return Promise.resolve({ data: { labels: [], datasets: [] } });
    if (url === "/analytics/budget-usage") return Promise.resolve({ data: [] });
    if (url === "/analytics/total-cost-per-vendor-and-model") return Promise.resolve({ data: [] });
    return Promise.resolve({ data: { data: [] } });
  });
};

// TAS-51 task 9: the read-only Token authentication summary on the LLM page.
describe("LLMDetails token authentication", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    clearIdentity();
    mockEnterprise = true;
    tokenAuth = {
      enabled: true,
      issuer_ids: [2, 3],
      allow_app_keys: true,
      issuers: [
        { id: 2, name: "Okta", slug: "okta", enabled: true },
        { id: 3, name: "Old", slug: "old", enabled: false },
      ],
    };
    issuerOptions = [
      { id: 1, name: "Entra", slug: "entra", enabled: true },
      { id: 2, name: "Okta", slug: "okta", enabled: true },
      { id: 3, name: "Old", slug: "old", enabled: false },
    ];
    mockGets(true);
  });

  it("shows the accepted issuers and the App key setting read-only", async () => {
    // A reader may not list issuers: the names come with the endpoint's GET.
    issuerOptions = null;
    renderWith(["llms:read"]);
    const summary = await screen.findByTestId("token-auth-summary");
    expect(await within(summary).findByText("Okta")).toBeInTheDocument();
    expect(within(summary).getByText("Old (disabled)")).toBeInTheDocument();
    expect(within(summary).queryByText("Entra")).not.toBeInTheDocument();
    expect(within(summary).getByText("App keys: accepted too")).toBeInTheDocument();
    expect(within(summary).queryByRole("checkbox")).not.toBeInTheDocument();
    expect(screen.queryByTestId("token-auth-no-issuers")).not.toBeInTheDocument();
    // Readers skip the issuer list call (it would answer 403).
    expect(apiClient.get).not.toHaveBeenCalledWith("/token-auth/issuer-options");
  });

  it("says every enabled issuer when none is chosen, and off when disabled", async () => {
    tokenAuth = { enabled: true, issuer_ids: [], allow_app_keys: false };
    const { unmount } = renderWith(["llms:read"]);
    expect(await screen.findByText("Every enabled issuer")).toBeInTheDocument();
    expect(screen.getByText("App keys: refused")).toBeInTheDocument();
    unmount();

    tokenAuth = { enabled: false, issuer_ids: [], allow_app_keys: false };
    renderWith(["llms:read"]);
    expect(await screen.findByText(/Off: this endpoint does not accept access tokens/)).toBeInTheDocument();
  });

  it("links a full administrator to Settings when no issuer exists", async () => {
    issuerOptions = [];
    renderWith(["*"]);
    const note = await screen.findByTestId("token-auth-no-issuers");
    expect(within(note).getByRole("link", { name: /Settings > Token authentication/ })).toHaveAttribute(
      "href",
      "/admin/token-authentication",
    );
  });

  it("tells other users that an administrator adds issuers", async () => {
    issuerOptions = [];
    renderWith(["llms:write"]);
    const note = await screen.findByTestId("token-auth-no-issuers");
    expect(within(note).queryByRole("link")).not.toBeInTheDocument();
    expect(note).toHaveTextContent("An administrator adds them");
  });

  it("is hidden in the Community Edition", async () => {
    mockEnterprise = false;
    renderWith(["llms:read"]);
    await screen.findByText("Model provider details");
    expect(screen.queryByTestId("token-auth-summary")).not.toBeInTheDocument();
    expect(apiClient.get).not.toHaveBeenCalledWith("/llms/7/token-auth");
  });
});
