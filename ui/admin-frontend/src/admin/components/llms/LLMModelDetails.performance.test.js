import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import apiClient from "../../utils/apiClient";
import LLMModelDetails from "./LLMModelDetails";
import {
  HELD_NOTE,
  UNCHECKED_NOTE,
  bestValues,
  hadResponseHolds,
  heldCheckIds,
  modelDetailsPath,
} from "../performance/ModelComparison";
import { PermissionsProvider } from "../../context/PermissionsContext";
import { clearIdentity } from "../../utils/identityStore";

// TAS-135 LP9: the model page's Performance panel (scoped to the model)
// and the "Same model, other providers" table.

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn() },
}));
jest.mock("react-chartjs-2", () => ({ Line: () => <div data-testid="chart" /> }));

const mockNavigate = jest.fn();
jest.mock("react-router-dom", () => ({
  ...jest.requireActual("react-router-dom"),
  useNavigate: () => mockNavigate,
}));

const MODEL = "gpt-4o";
const v = (value, n) => ({ value, n });
const windowOf = { percentile: 95, retention_days: 35, timings_recorded_from: null, min_output_tokens: 10 };
const stats = {
  requests: 600,
  streaming_requests: 600,
  attempts: 600,
  error_rate: 0.01,
  rate_limit_rate: 0,
  timeout_rate: 0,
  metrics: { ttft: v(840, 600), first_answer: v(900, 600), output_speed: v(80, 600), end_to_end: v(2345, 600) },
};
const row = (id, name, vendor, ptft, speed, e2e, errorRate, requests, attempts = requests) => ({
  llm: { id, name, vendor },
  requests,
  streaming_requests: requests,
  attempts,
  error_rate: errorRate,
  metrics: { provider_ttft: ptft, output_speed: speed, end_to_end: e2e },
});
// Two readable LLMs serve gpt-4o: 7 (this page) and 9.
const twoProviders = [
  row(7, "OpenAI Prod", "openai", v(700, 400), v(60, 400), v(3000, 400), 0.02, 400),
  row(9, "Azure EU", "azure", v(500, 300), v(90, 300), v(3500, 300), 0.01, 300),
];

let comparison;
const mockGets = () => {
  apiClient.get.mockImplementation((url) => {
    if (url === "/llms/7") {
      return Promise.resolve({ data: { data: { id: "7", attributes: { name: "OpenAI Prod", vendor: "openai", workspace_id: 2 } } } });
    }
    if (url === "/analytics/usage") return Promise.resolve({ data: { labels: [], datasets: [] } });
    if (url === "/analytics/apps-for-model") return Promise.resolve({ data: [] });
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
    if (url === "/llms/9/performance/breakdown") {
      // No response filters on Azure EU.
      return Promise.resolve({
        data: { data: { window: windowOf, segments: [{ segment: "response_filter_hold", gateway: true, average: 0 }] } },
      });
    }
    if (url === "/llms/7/performance/series") return Promise.resolve({ data: { data: { window: windowOf, granularity: "day", points: [] } } });
    if (url === "/performance/model-comparison") {
      return Promise.resolve({ data: { data: { window: windowOf, model: MODEL, llms: comparison } } });
    }
    return Promise.reject(new Error(`unexpected url ${url}`));
  });
};

const scoped = (permissions) => ({
  id: "9",
  attributes: { has_admin_access: true, rbac_enabled: true, permissions: [], workspaces: [{ id: 2, name: "W1", permissions }] },
});

const renderPage = (identity = scoped(["llms:read"])) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[`/admin/llms/7/models?model=${MODEL}`]}>
        <PermissionsProvider identity={identity}>
          <Routes>
            <Route path="/admin/llms/:id/models" element={<LLMModelDetails />} />
          </Routes>
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

const comparisonRows = async () => {
  const table = await screen.findByTestId("model-comparison-table");
  return within(table).getAllByTestId("model-comparison-row");
};

describe("LLMModelDetails performance", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    clearIdentity();
    window.localStorage.clear();
    comparison = twoProviders;
    mockGets();
  });

  it("renders the Performance panel scoped to the model", async () => {
    renderPage();
    expect(await screen.findByTestId("performance-section")).toBeInTheDocument();
    expect(await screen.findByTestId("value-ttft")).toHaveTextContent("840 ms");
    expect(await screen.findByTestId("breakdown-verdict")).toHaveTextContent("Gateway overhead: 120 ms (5%) at p95");
    for (const url of ["/llms/7/performance", "/llms/7/performance/breakdown", "/llms/7/performance/series"]) {
      const call = apiClient.get.mock.calls.find(([u]) => u === url);
      expect(call[1].params).toMatchObject({ model: MODEL, percentile: 95 });
    }
    expect(screen.queryByTestId("segment-link-auth_plugins")).not.toBeInTheDocument();
  });

  it("a writer gets the breakdown's config links", async () => {
    renderPage(scoped(["llms:read", "llms:write"]));
    expect(await screen.findByTestId("segment-link-auth_plugins")).toHaveAttribute("href", "/admin/llms/edit/7");
  });

  it("lists both providers, highlights this one and marks the best value per column", async () => {
    renderPage();
    const rows = await comparisonRows();
    expect(rows).toHaveLength(2);
    expect(rows[0]).toHaveTextContent("OpenAI Prod");
    expect(rows[0]).toHaveAttribute("data-current", "true");
    expect(rows[0]).toHaveTextContent("This provider");
    expect(rows[1]).toHaveTextContent("Azure EU");
    expect(rows[1]).not.toHaveAttribute("data-current");

    const best = (r, key) => within(r).getByTestId(`comparison-${key}`).hasAttribute("data-best");
    // Provider TTFT and output speed: Azure; end-to-end: OpenAI; error rate: Azure.
    expect([best(rows[0], "provider_ttft"), best(rows[1], "provider_ttft")]).toEqual([false, true]);
    expect([best(rows[0], "output_speed"), best(rows[1], "output_speed")]).toEqual([false, true]);
    expect([best(rows[0], "end_to_end"), best(rows[1], "end_to_end")]).toEqual([true, false]);
    expect([best(rows[0], "error_rate"), best(rows[1], "error_rate")]).toEqual([false, true]);
    // The timing marks wait for Azure's response filter check (none ran).
    expect(await within(rows[1]).findByTestId("best-provider_ttft")).toHaveTextContent(/^Fastest$/);
    expect(within(rows[1]).getByTestId("best-provider_ttft")).not.toHaveAttribute("data-held");
    expect(within(rows[1]).getByTestId("best-error_rate")).toHaveTextContent(/^Lowest$/);

    expect(within(rows[1]).getByTestId("comparison-provider_ttft")).toHaveTextContent("500 ms");
    expect(within(rows[1]).getByTestId("comparison-output_speed")).toHaveTextContent("90 tokens/sec");
    expect(within(rows[1]).getByTestId("comparison-end_to_end")).toHaveTextContent("3.50 s");
    expect(within(rows[1]).getByTestId("comparison-error_rate")).toHaveTextContent("1.0%");
    expect(rows[1]).toHaveTextContent("300");
  });

  // Azure EU's breakdown, with response filter holds averaging holdAverage,
  // or failing when holdAverage is null.
  const azureHolds = (holdAverage) => {
    const base = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url, cfg) => {
      if (url !== "/llms/9/performance/breakdown") return base(url, cfg);
      if (holdAverage === null) return Promise.reject(new Error("unavailable"));
      return Promise.resolve({
        data: {
          data: {
            window: windowOf,
            segments: [
              { segment: "provider", gateway: false, average: 1, at_percentile: v(1, 300), share: 0.01 },
              { segment: "response_filter_hold", gateway: true, average: holdAverage, at_percentile: v(holdAverage, 300), share: 0.99 },
            ],
          },
        },
      });
    });
  };

  it("a best provider TTFT or output speed of a provider whose response filters held carries a note", async () => {
    azureHolds(1003);
    renderPage();
    const rows = await comparisonRows();
    for (const key of ["provider_ttft", "output_speed"]) {
      expect(await within(rows[1]).findByTestId(`best-${key}`)).toHaveAttribute("data-held");
      expect(within(rows[1]).getByTestId(`best-${key}`)).toHaveTextContent("Fastest*");
      expect(within(rows[1]).getByTestId(`best-${key}`)).toHaveAttribute("aria-label", HELD_NOTE);
    }
    // Error rate is not timing: no note.
    expect(within(rows[1]).getByTestId("best-error_rate")).toHaveTextContent(/^Lowest$/);
    expect(within(rows[1]).getByTestId("best-error_rate")).not.toHaveAttribute("data-held");
    // Only the provider with a best timing value is checked, over the page's
    // model and range; the hold does not depend on the percentile.
    const calls = apiClient.get.mock.calls.filter(([u]) => /^\/llms\/\d+\/performance\/breakdown$/.test(u));
    expect(calls.map(([u]) => u).filter((u) => u !== "/llms/7/performance/breakdown")).toEqual([
      "/llms/9/performance/breakdown",
    ]);
    const call = calls.find(([u]) => u === "/llms/9/performance/breakdown");
    expect(call[1].params).toEqual({ model: MODEL, start_date: expect.any(String), end_date: expect.any(String) });
    const page = apiClient.get.mock.calls.find(([u]) => u === "/performance/model-comparison");
    expect(call[1].params).toMatchObject({ start_date: page[1].params.start_date, end_date: page[1].params.end_date });
    expect(screen.getByText(/Response filters that hold a stream can make provider TTFT and output speed read faster/)).toBeInTheDocument();
    expect(screen.queryByText(/so one provider's filters and plugins don't skew/)).not.toBeInTheDocument();
  });

  it("a provider whose response filter check fails is marked as unchecked, never plain Fastest", async () => {
    azureHolds(null);
    renderPage();
    const rows = await comparisonRows();
    for (const key of ["provider_ttft", "output_speed"]) {
      const chip = await within(rows[1]).findByTestId(`best-${key}`);
      expect(chip).toHaveTextContent("Fastest*");
      expect(chip).toHaveAttribute("aria-label", UNCHECKED_NOTE);
    }
  });

  it("checks once per range: a percentile change does not check again", async () => {
    azureHolds(1003);
    renderPage();
    let rows = await comparisonRows();
    expect(await within(rows[1]).findByTestId("best-provider_ttft")).toHaveTextContent("Fastest*");
    fireEvent.click(screen.getByRole("button", { name: "p50" }));
    expect(await screen.findByText("Provider TTFT (p50)")).toBeInTheDocument();
    rows = await comparisonRows();
    expect(await within(rows[1]).findByTestId("best-provider_ttft")).toHaveTextContent("Fastest*");
    expect(apiClient.get.mock.calls.filter(([u]) => u === "/llms/9/performance/breakdown")).toHaveLength(1);
  });

  it("shows no timing mark while the response filter check is pending", async () => {
    const base = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url, cfg) =>
      url === "/llms/9/performance/breakdown" ? new Promise(() => {}) : base(url, cfg),
    );
    renderPage();
    const rows = await comparisonRows();
    await waitFor(() => expect(apiClient.get).toHaveBeenCalledWith("/llms/9/performance/breakdown", expect.anything()));
    // Marks that holds can't skew show at once; Azure's timing marks wait.
    expect(within(rows[0]).getByTestId("best-end_to_end")).toBeInTheDocument();
    expect(within(rows[1]).getByTestId("best-error_rate")).toBeInTheDocument();
    expect(within(rows[1]).getByTestId("comparison-provider_ttft")).toHaveAttribute("data-best", "true");
    expect(within(rows[1]).queryByTestId("best-provider_ttft")).not.toBeInTheDocument();
    expect(within(rows[1]).queryByTestId("best-output_speed")).not.toBeInTheDocument();
  });

  it("heldCheckIds names only the providers with a best provider TTFT or output speed", () => {
    const rows = [
      row(1, "a", "openai", v(500, 1), v(80, 1), v(1000, 1), 0.01, 1),
      row(2, "b", "openai", v(600, 1), v(90, 1), v(3000, 1), 0.02, 1),
      row(3, "c", "openai", v(700, 1), v(70, 1), v(900, 1), 0.0, 1),
    ];
    expect(heldCheckIds(rows, bestValues(rows))).toEqual(["1", "2"]);
    expect(heldCheckIds([rows[0]], bestValues([rows[0]]))).toEqual([]);
  });

  it("hadResponseHolds reads the response filter hold segment", () => {
    expect(hadResponseHolds({ segments: [{ segment: "response_filter_hold", average: 0.4 }] })).toBe(true);
    expect(hadResponseHolds({ segments: [{ segment: "response_filter_hold", average: 0 }] })).toBe(false);
    expect(hadResponseHolds({ segments: [{ segment: "request_filters", average: 300 }] })).toBe(false);
    expect(hadResponseHolds(null)).toBe(false);
  });

  it("rows link to that provider's model page", async () => {
    renderPage();
    const rows = await comparisonRows();
    fireEvent.click(within(rows[1]).getByRole("button", { name: "Azure EU" }));
    expect(mockNavigate).toHaveBeenCalledWith("/admin/llms/9/models?model=gpt-4o");
    expect(modelDetailsPath(3, "a/b c")).toBe("/admin/llms/3/models?model=a%2Fb%20c");
  });

  it("asks for the model at the page's percentile and follows the selector", async () => {
    renderPage();
    await comparisonRows();
    const call = apiClient.get.mock.calls.find(([u]) => u === "/performance/model-comparison");
    expect(call[1].params).toMatchObject({ model: MODEL, percentile: 95 });
    expect(screen.getByText("Provider TTFT (p95)")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "p50" }));
    await waitFor(() =>
      expect(apiClient.get).toHaveBeenCalledWith("/performance/model-comparison", {
        params: expect.objectContaining({ model: MODEL, percentile: 50 }),
      }),
    );
    expect(await screen.findByText("Provider TTFT (p50)")).toBeInTheDocument();
  });

  it("never shows another selection's providers, and ignores a late answer", async () => {
    renderPage();
    expect(await comparisonRows()).toHaveLength(2);
    const base = apiClient.get.getMockImplementation();
    const held = { 90: [], 50: [] };
    apiClient.get.mockImplementation((url, cfg) => {
      if (url !== "/performance/model-comparison") return base(url, cfg);
      const llms = cfg.params.percentile === 90 ? [row(11, "Late provider", "openai", v(1, 300), v(1, 300), v(1, 300), 0, 300)] : twoProviders;
      return new Promise((resolve) =>
        held[cfg.params.percentile].push(() => resolve({ data: { data: { window: windowOf, model: MODEL, llms } } })),
      );
    });
    fireEvent.click(screen.getByRole("button", { name: "p90" }));
    await waitFor(() => expect(held[90]).toHaveLength(1));
    expect(screen.queryByTestId("model-comparison-table")).not.toBeInTheDocument(); // not p95's rows
    fireEvent.click(screen.getByRole("button", { name: "p50" }));
    await waitFor(() => expect(held[50]).toHaveLength(1));
    held[50][0]();
    expect(await screen.findByText("Provider TTFT (p50)")).toBeInTheDocument();
    held[90][0]();
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(await comparisonRows()).toHaveLength(2);
    expect(screen.queryByText("Late provider")).not.toBeInTheDocument();
    expect(screen.getByText("Provider TTFT (p50)")).toBeInTheDocument();
  });

  it("a caller who can read only this LLM sees only its row, with nothing marked", async () => {
    // The API leaves out LLMs the caller can't read.
    comparison = [twoProviders[0]];
    renderPage();
    const rows = await comparisonRows();
    expect(rows).toHaveLength(1);
    expect(rows[0]).toHaveTextContent("OpenAI Prod");
    expect(screen.queryByText("Azure EU")).not.toBeInTheDocument();
    expect(within(rows[0]).queryByTestId(/^best-/)).not.toBeInTheDocument();
  });

  it("shows insufficient data per cell and never marks it", async () => {
    comparison = [
      row(7, "OpenAI Prod", "openai", v(null, 37), v(60, 400), v(3000, 400), 0.02, 400),
      row(9, "Azure EU", "azure", v(500, 300), v(null, 12), v(3500, 300), null, 0, 0),
    ];
    renderPage();
    const rows = await comparisonRows();
    const own = within(rows[0]).getByTestId("comparison-provider_ttft");
    expect(own).toHaveTextContent("Not enough data");
    expect(within(own).getByText("Not enough data")).toHaveAttribute("aria-label", "n = 37");
    expect(within(rows[1]).getByTestId("comparison-output_speed")).toHaveTextContent("Not enough data");
    expect(within(rows[1]).getByTestId("comparison-error_rate")).toHaveTextContent("–");
    // One value per column is not a comparison.
    expect(screen.queryByTestId(/^best-(provider_ttft|output_speed|error_rate)$/)).not.toBeInTheDocument();
    expect(within(rows[0]).getByTestId("best-end_to_end")).toBeInTheDocument();
  });

  it("shows the empty state when no provider served the model", async () => {
    comparison = [];
    renderPage();
    expect(await screen.findByTestId("model-comparison-empty")).toHaveTextContent("No requests in this period");
    expect(screen.queryByTestId("model-comparison-table")).not.toBeInTheDocument();
  });

  it("bestValues marks ties and ignores missing values", () => {
    const rows = [
      row(1, "a", "openai", v(500, 1), v(90, 1), v(null, 1), 0.01, 1),
      row(2, "b", "openai", v(500, 1), v(80, 1), v(2000, 1), 0.02, 1),
    ];
    expect(bestValues(rows)).toEqual({ provider_ttft: 500, output_speed: 90, error_rate: 0.01 });
  });
});
