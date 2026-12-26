import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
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
let mockEnterprise = false;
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

const mockGets = (active = true) => {
  apiClient.get.mockImplementation((url) => {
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

describe("LLMDetails edit/activate affordances", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    clearIdentity();
    mockGets(true);
    apiClient.post.mockResolvedValue({ data: {} });
  });

  it("read-only: neither Edit LLM nor an activate/deactivate button", async () => {
    renderWith(["llms:read"]);
    await screen.findByText("Model provider details");
    expect(screen.queryByRole("button", { name: /Edit model provider/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Deactivate model provider/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Activate model provider/ })).not.toBeInTheDocument();
  });

  it("write-only: Edit LLM but no activate/deactivate", async () => {
    renderWith(["llms:write"]);
    await screen.findByText("Model provider details");
    // In the header and at the foot of the page.
    expect(screen.getAllByRole("button", { name: /Edit model provider/ })).toHaveLength(2);
    expect(screen.queryByRole("button", { name: /Deactivate model provider/ })).not.toBeInTheDocument();
  });

  it("publish-only: a Deactivate button that calls the deactivate endpoint and refreshes, no Edit", async () => {
    renderWith(["llms:publish"]);
    await screen.findByText("Model provider details");
    expect(screen.queryByRole("button", { name: /Edit model provider/ })).not.toBeInTheDocument();

    const fetchesBefore = apiClient.get.mock.calls.filter(([url]) => url === "/llms/7").length;
    expect(screen.getAllByRole("button", { name: "Deactivate model provider" })).toHaveLength(2);
    fireEvent.click(screen.getAllByRole("button", { name: "Deactivate model provider" })[1]);
    await waitFor(() => expect(apiClient.post).toHaveBeenCalledWith("/llms/7/deactivate"));
    await waitFor(() =>
      expect(apiClient.get.mock.calls.filter(([url]) => url === "/llms/7").length).toBeGreaterThan(fetchesBefore),
    );
  });

  it("publish-only: an inactive provider offers Activate", async () => {
    mockGets(false);
    renderWith(["llms:publish"]);
    await screen.findByText("Model provider details");
    fireEvent.click(screen.getAllByRole("button", { name: "Activate model provider" })[1]);
    await waitFor(() => expect(apiClient.post).toHaveBeenCalledWith("/llms/7/activate"));
  });

  it("the header repeats Deactivate and Edit, and they act like the ones at the foot", async () => {
    renderWith(["llms:write", "llms:publish"]);
    await screen.findByText("Model provider details");
    const header = screen.getByTestId("llm-details-header-actions");
    expect(within(header).getByRole("button", { name: /Back to model providers/ })).toBeInTheDocument();
    expect(within(header).getByRole("button", { name: /Edit model provider/ })).toBeInTheDocument();
    fireEvent.click(within(header).getByRole("button", { name: "Deactivate model provider" }));
    await waitFor(() => expect(apiClient.post).toHaveBeenCalledWith("/llms/7/deactivate"));
  });
});

describe("LLMDetails native API resource signing key", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    clearIdentity();
    apiClient.post.mockResolvedValue({ data: {} });
  });

  const mockVendor = (vendor) => {
    apiClient.get.mockImplementation((url) => {
      if (url === "/llms/7") {
        const res = llm(true);
        res.data.data.attributes.vendor = vendor;
        return Promise.resolve(res);
      }
      if (url === "/llms/7/resource-signing-key") {
        return Promise.resolve({ data: { data: { llm_id: 7, source: "secret", kid: "deadbeef" } } });
      }
      if (url === "/analytics/budget-usage") return Promise.resolve({ data: [] });
      if (url === "/analytics/total-cost-per-vendor-and-model") return Promise.resolve({ data: [] });
      if (url === "/analytics/usage") return Promise.resolve({ data: { labels: [], datasets: [] } });
      if (url === "/analytics/proxy-logs-for-llm") {
        return Promise.resolve({ data: { data: [], meta: { total_count: 0, total_pages: 0 } } });
      }
      return Promise.resolve({ data: { data: [] } });
    });
  };

  it.each(["anthropic", "openai"])("shows the signing key section for a %s LLM", async (vendor) => {
    mockVendor(vendor);
    renderWith(["llms:read"]);
    expect(await screen.findByText("deadbeef")).toBeInTheDocument();
    expect(screen.getByText("Native API resource IDs")).toBeInTheDocument();
  });

  it("shows the Anthropic workspace pin, or the default when unset", async () => {
    mockVendor("anthropic");
    const base = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url) => {
      if (url === "/llms/7") {
        return base(url).then((res) => {
          res.data.data.attributes.vendor_workspace_id = "wrkspc_01pinned";
          return res;
        });
      }
      return base(url);
    });
    renderWith(["llms:read"]);
    expect(await screen.findByText("wrkspc_01pinned")).toBeInTheDocument();
  });

  it("lists price multiplier overrides when set", async () => {
    mockVendor("anthropic");
    const base = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url) => {
      if (url === "/llms/7") {
        return base(url).then((res) => {
          res.data.data.attributes.price_multipliers = { batch: 0.4, priority: 1.2 };
          return res;
        });
      }
      return base(url);
    });
    renderWith(["llms:read"]);
    expect(await screen.findByText("batch ×0.4, priority ×1.2")).toBeInTheDocument();
  });

  it("lists a Bedrock provider's selectable models, or says there are none", async () => {
    mockVendor("bedrock");
    const base = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url) => {
      if (url === "/llms/7") {
        return base(url).then((res) => {
          res.data.data.attributes.selectable_models = [
            "us.anthropic.claude-haiku-4-5-20251001-v1:0",
            "global.anthropic.claude-sonnet-4-5-20250929-v1:0",
          ];
          return res;
        });
      }
      return base(url);
    });
    renderWith(["llms:read"]);
    expect(await screen.findByText("us.anthropic.claude-haiku-4-5-20251001-v1:0")).toBeInTheDocument();
    expect(screen.getByText("global.anthropic.claude-sonnet-4-5-20250929-v1:0")).toBeInTheDocument();
    expect(screen.getByText("Selectable Models:")).toBeInTheDocument();
  });

  it("says a Bedrock provider without selectable models uses the default model", async () => {
    mockVendor("bedrock");
    renderWith(["llms:read"]);
    expect(await screen.findByText("None: every request uses the default model")).toBeInTheDocument();
  });

  it("shows no workspace row for other vendors", async () => {
    mockVendor("openai");
    renderWith(["llms:read"]);
    await screen.findByText("Model provider details");
    expect(screen.queryByText("Workspace:")).not.toBeInTheDocument();
    expect(screen.queryByText("API key's default workspace")).not.toBeInTheDocument();
    expect(screen.queryByText("Price Multipliers:")).not.toBeInTheDocument();
    expect(screen.queryByText("Selectable Models:")).not.toBeInTheDocument();
  });

  it("does not fetch or show it for a vendor without native resource IDs", async () => {
    mockVendor("ollama");
    renderWith(["llms:read"]);
    await screen.findByText("Model provider details");
    expect(screen.queryByText("Native API resource IDs")).not.toBeInTheDocument();
    expect(apiClient.get).not.toHaveBeenCalledWith("/llms/7/resource-signing-key");
  });
});

describe("LLMDetails proxy log bodies", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    clearIdentity();
  });

  it("says a body was not stored instead of showing an empty cell", async () => {
    apiClient.get.mockImplementation((url) => {
      if (url === "/llms/7") return Promise.resolve(llm(true));
      if (url === "/analytics/proxy-logs-for-llm") {
        return Promise.resolve({
          data: {
            data: [
              {
                id: "164",
                attributes: { time_stamp: "2026-11-27T03:37:24Z", vendor: "anthropic", response_code: 200, request_body: "", response_body: '{"ok":true}' },
              },
            ],
            meta: { total_count: 1, total_pages: 1 },
          },
        });
      }
      if (url === "/analytics/usage") return Promise.resolve({ data: { labels: [], datasets: [] } });
      if (url === "/analytics/budget-usage") return Promise.resolve({ data: [] });
      if (url === "/analytics/total-cost-per-vendor-and-model") return Promise.resolve({ data: [] });
      return Promise.resolve({ data: { data: [] } });
    });
    // Proxy logs are fetched only with proxy-logs:read (the API refuses others).
    renderWith(["llms:read", "proxy-logs:read"]);
    const notStored = await screen.findByTestId("body-not-stored");
    expect(notStored).toHaveTextContent("Not stored");
    expect(notStored.getAttribute("title")).toMatch(/ANALYTICS_STORE_REQUESTS/);
    expect(screen.getAllByTestId("body-not-stored")).toHaveLength(1);
  });
});

// The budget line reads the LLM's row of GET /analytics/budget-usage (keyed
// by entity_type and entity_id) and shows its spend over the API's period.
describe("LLMDetails budget", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    clearIdentity();
    apiClient.get.mockImplementation((url) => {
      if (url === "/llms/7") {
        const res = llm(true);
        Object.assign(res.data.data.attributes, { monthly_budget: 10, budget_period: "weekly" });
        return Promise.resolve(res);
      }
      if (url === "/analytics/proxy-logs-for-llm") {
        return Promise.resolve({ data: { data: [], meta: { total_count: 0, total_pages: 0 } } });
      }
      if (url === "/analytics/usage") return Promise.resolve({ data: { labels: [], datasets: [], cost: [99] } });
      if (url === "/analytics/budget-usage") {
        return Promise.resolve({
          data: [
            { entity_type: "App", entity_id: 7, spent: 1, usage: 10, period_start: "2026-11-01T00:00:00Z", period_end: "2026-12-01T00:00:00Z" },
            { entity_type: "LLM", entity_id: 7, spent: 2.5, usage: 25, period_start: "2026-11-30T00:00:00Z", period_end: "2026-12-07T00:00:00Z" },
          ],
        });
      }
      if (url === "/analytics/total-cost-per-vendor-and-model") return Promise.resolve({ data: [] });
      return Promise.resolve({ data: { data: [] } });
    });
  });

  afterEach(() => {
    mockEnterprise = false;
  });

  it("shows no budget in the Community Edition, which enforces none", async () => {
    renderWith(["llms:read"]);
    expect(await screen.findByText("Privacy Level:")).toBeInTheDocument();
    expect(screen.queryByText(/^Budget/)).not.toBeInTheDocument();
  });

  it("shows the LLM's weekly spend and period from the API", async () => {
    mockEnterprise = true;
    renderWith(["llms:read"]);
    expect(await screen.findByText("Budget (weekly):")).toBeInTheDocument();
    expect(await screen.findByText("$10.00 (25.0% used, $2.50) for Nov 30 - Dec 6")).toBeInTheDocument();
  });
});
