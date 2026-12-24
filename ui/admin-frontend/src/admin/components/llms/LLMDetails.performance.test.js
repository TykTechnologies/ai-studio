import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import apiClient from "../../utils/apiClient";
import LLMDetails, { withModelPerformance } from "./LLMDetails";
import { PermissionsProvider } from "../../context/PermissionsContext";
import { clearIdentity } from "../../utils/identityStore";

// TAS-135 LP8: the Performance section and the "Models in use" performance
// columns of the provider page.

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn() },
}));
jest.mock("../../utils/pubClient", () => ({ __esModule: true, default: { get: jest.fn() } }));
jest.mock("react-chartjs-2", () => ({ Line: () => <div data-testid="chart" /> }));
jest.mock("../../context/EditionContext", () => ({ useEdition: () => ({ isEnterprise: true }) }));
jest.mock("../metadata/GovernedMetadataSummary", () => ({ __esModule: true, default: () => null }));
jest.mock("../common/UsedBySection", () => ({ __esModule: true, default: () => null }));
jest.mock("../common/ExportProxyLogsModal", () => ({ __esModule: true, default: () => null }));

const v = (value, n) => ({ value, n });
const costRow = (model, requestCount) => ({
  model,
  vendor: "openai",
  requestCount,
  appCount: 1,
  lastUsed: "2026-12-14T10:00:00Z",
  totalCost: 1,
  promptCost: 0.5,
  cacheWriteCost: 0,
  cacheReadCost: 0,
  responseCost: 0.5,
  promptTokens: 10,
  cacheWriteTokens: 0,
  cacheReadTokens: 0,
  responseTokens: 10,
});
const perfModel = (model, ttft, speed, e2e, errorRate) => ({
  llm_id: 7,
  model,
  requests: 300,
  streaming_requests: 300,
  error_rate: errorRate,
  metrics: { ttft: v(ttft, 300), output_speed: v(speed, 300), end_to_end: v(e2e, 300) },
});
const windowOf = { percentile: 95, retention_days: 35, timings_recorded_from: null };
const stats = {
  requests: 600,
  streaming_requests: 600,
  error_rate: 0.01,
  rate_limit_rate: 0,
  timeout_rate: 0,
  metrics: { ttft: v(840, 600), first_answer: v(900, 600), output_speed: v(80, 600), end_to_end: v(2345, 600) },
};

const mockGets = () => {
  apiClient.get.mockImplementation((url) => {
    if (url === "/llms/7") {
      return Promise.resolve({
        data: { data: { id: "7", attributes: { name: "OpenAI Prod", vendor: "openai", active: true, workspace_id: 2, credential_status: "ok" } } },
      });
    }
    if (url === "/analytics/proxy-logs-for-llm") return Promise.resolve({ data: { data: [], meta: { total_count: 0, total_pages: 0 } } });
    if (url === "/analytics/usage") return Promise.resolve({ data: { labels: [], datasets: [] } });
    if (url === "/analytics/budget-usage") return Promise.resolve({ data: [] });
    if (url === "/analytics/total-cost-per-vendor-and-model") {
      return Promise.resolve({ data: [costRow("gpt-4o", 30), costRow("gpt-4o-mini", 20), costRow("o3", 10)] });
    }
    if (url === "/llms/7/performance/models") {
      return Promise.resolve({
        data: {
          data: {
            window: windowOf,
            models: [perfModel("gpt-4o", 900, 60, 3000, 0.02), perfModel("gpt-4o-mini", 400, 120, 1500, 0.05), perfModel("o3", null, null, 8000, 0)],
          },
        },
      });
    }
    if (url === "/llms/7/performance") return Promise.resolve({ data: { data: { window: windowOf, current: stats, previous: null } } });
    if (url === "/llms/7/performance/breakdown") {
      return Promise.resolve({
        data: {
          data: {
            window: windowOf,
            average_end_to_end: 2000,
            end_to_end: v(2345, 600),
            gateway_overhead: v(120, 600),
            segments: [
              { segment: "auth_plugins", gateway: true, average: 100, at_percentile: v(120, 600), share: 0.05 },
              { segment: "provider", gateway: false, average: 1900, at_percentile: v(2200, 600), share: 0.95 },
            ],
          },
        },
      });
    }
    if (url === "/llms/7/performance/series") return Promise.resolve({ data: { data: { window: windowOf, granularity: "day", points: [] } } });
    return Promise.resolve({ data: { data: [] } });
  });
};

// Workspace-scoped callers: LLM read (or write) in Workspace 2 only.
const scoped = (permissions) => ({
  id: "9",
  attributes: { has_admin_access: true, rbac_enabled: true, permissions: [], workspaces: [{ id: 2, name: "W1", permissions }] },
});

const renderWith = (identity, url = "/admin/llms/7") =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[url]}>
        <PermissionsProvider identity={identity}>
          <Routes>
            <Route path="/admin/llms/:id" element={<LLMDetails />} />
          </Routes>
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

const modelOrder = () =>
  within(screen.getByTestId("models-in-use-table"))
    .getAllByRole("row")
    .slice(1)
    .map((r) => within(r).getAllByRole("cell")[0].textContent);

describe("LLMDetails performance", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    clearIdentity();
    window.localStorage.clear();
    mockGets();
  });

  it("a Workspace-scoped reader sees the section, without config links", async () => {
    renderWith(scoped(["llms:read"]));
    expect(await screen.findByTestId("performance-section")).toBeInTheDocument();
    expect(await screen.findByTestId("value-ttft")).toHaveTextContent("840 ms");
    expect(await screen.findByTestId("breakdown-verdict")).toHaveTextContent("Gateway overhead: 120 ms (5%) at p95");
    expect(screen.queryByTestId("segment-link-auth_plugins")).not.toBeInTheDocument();
  });

  it("opens on the Performance section at #performance (Dashboard and router links)", async () => {
    const scrolled = [];
    const original = Element.prototype.scrollIntoView;
    Element.prototype.scrollIntoView = function scrollIntoView() {
      scrolled.push(this.id);
    };
    try {
      renderWith(scoped(["llms:read"]), "/admin/llms/7#performance");
      expect(await screen.findByTestId("performance-section")).toBeInTheDocument();
      await waitFor(() => expect(scrolled).toEqual(["performance"]));
    } finally {
      Element.prototype.scrollIntoView = original;
    }
  });

  it("does not scroll without the anchor", async () => {
    const scrolled = [];
    const original = Element.prototype.scrollIntoView;
    Element.prototype.scrollIntoView = function scrollIntoView() {
      scrolled.push(this.id);
    };
    try {
      renderWith(scoped(["llms:read"]));
      expect(await screen.findByTestId("performance-section")).toBeInTheDocument();
      expect(scrolled).toEqual([]);
    } finally {
      Element.prototype.scrollIntoView = original;
    }
  });

  it("a Workspace-scoped writer gets the config links", async () => {
    renderWith(scoped(["llms:read", "llms:write"]));
    expect(await screen.findByTestId("segment-link-auth_plugins")).toHaveAttribute("href", "/admin/llms/edit/7");
  });

  it("adds performance columns to Models in use that sort, with missing values last", async () => {
    renderWith(scoped(["llms:read"]));
    await waitFor(() => expect(screen.getAllByTestId("model-ttft")).toHaveLength(3));
    const table = screen.getByTestId("models-in-use-table");
    expect(within(table).getByText("TTFT (p95)")).toBeInTheDocument();
    expect(within(table).getByText("Output speed (p95)")).toBeInTheDocument();
    expect(within(table).getByText("End-to-end (p95)")).toBeInTheDocument();
    expect(within(table).getByText("Error rate")).toBeInTheDocument();

    fireEvent.click(within(table).getByText("TTFT (p95)"));
    expect(modelOrder()).toEqual(["gpt-4o", "gpt-4o-mini", "o3"]); // desc, null last
    fireEvent.click(within(table).getByText("TTFT (p95)"));
    expect(modelOrder()).toEqual(["gpt-4o-mini", "gpt-4o", "o3"]); // asc, null still last

    fireEvent.click(within(table).getByText("Output speed (p95)"));
    expect(modelOrder()).toEqual(["gpt-4o-mini", "gpt-4o", "o3"]);
    fireEvent.click(within(table).getByText("End-to-end (p95)"));
    expect(modelOrder()).toEqual(["o3", "gpt-4o", "gpt-4o-mini"]);
    fireEvent.click(within(table).getByText("Error rate"));
    expect(modelOrder()).toEqual(["gpt-4o-mini", "gpt-4o", "o3"]);

    const o3 = within(table).getAllByRole("row").find((r) => r.textContent.startsWith("o3"));
    expect(within(o3).getByTestId("model-ttft")).toHaveTextContent("Not enough data");
    // n on hover: the tooltip's title.
    expect(within(within(o3).getByTestId("model-ttft")).getByText("Not enough data")).toHaveAttribute("aria-label", "n = 300");
    expect(within(o3).getByTestId("model-error-rate")).toHaveTextContent("0.0%");
  });

  it("the percentile selector also drives the Models in use columns", async () => {
    renderWith(scoped(["llms:read"]));
    await screen.findByTestId("performance-section");
    fireEvent.click(await screen.findByRole("button", { name: "p90" }));
    await waitFor(() =>
      expect(apiClient.get).toHaveBeenCalledWith("/llms/7/performance/models", {
        params: expect.objectContaining({ percentile: 90 }),
      }),
    );
    expect(within(screen.getByTestId("models-in-use-table")).getByText("TTFT (p90)")).toBeInTheDocument();
  });

  it("says when the Models in use performance columns could not be loaded", async () => {
    const base = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url, cfg) =>
      url === "/llms/7/performance/models" ? Promise.reject(new Error("boom")) : base(url, cfg),
    );
    renderWith(scoped(["llms:read"]));
    expect(await screen.findByTestId("models-performance-error")).toHaveTextContent("The performance columns could not be loaded.");
    expect(screen.getByTestId("models-in-use-table")).toBeInTheDocument();
  });

  it("withModelPerformance leaves models without performance data empty", () => {
    const rows = withModelPerformance([costRow("a", 1), costRow("b", 1)], [perfModel("a", 100, 50, 200, 0.1)]);
    expect(rows[0]).toMatchObject({ ttft: 100, outputSpeed: 50, endToEnd: 200, errorRate: 0.1 });
    expect(rows[1]).toMatchObject({ perf: null, ttft: null, errorRate: null });
  });
});
