import React from "react";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import testTheme from "../utils/testTheme";
import Dashboard, { analyticsLinkParams } from "./Dashboard";
import apiClient from "../utils/apiClient";
import { listAll } from "../utils/listAll";

// A spend anomaly's analytics link (TAS-66) opens the page on the anomaly's
// days, with the token usage chart scoped to its App or LLM.

jest.mock("../utils/apiClient", () => ({ __esModule: true, default: { get: jest.fn() } }));
jest.mock("../utils/listAll", () => ({ listAll: jest.fn() }));
// A line chart shows as its first series' label.
jest.mock("../components/common/MemoizedChart", () => ({
  MemoizedLineChart: ({ data }) => <div data-testid={`chart-${data?.datasets?.[0]?.label || ""}`} />,
  MemoizedBarChart: () => null,
}));
jest.mock("../components/common/DateRangePicker", () => ({ startDate, endDate, onUpdate, updating }) => (
  <>
    <div data-testid="range">{`${startDate}..${endDate}`}</div>
    <button type="button" onClick={onUpdate} disabled={updating}>
      Update
    </button>
  </>
));
jest.mock("../components/wizards/ChatRoomWizard", () => () => null);
// The MCP traffic panel counts its mounts; it shows when mockMCP.enabled.
const mockMCP = { enabled: false, mounts: 0 };
jest.mock("../components/mcp-analytics/MCPTrafficPanel", () => {
  const { useEffect } = require("react");
  return function MCPTrafficPanel() {
    useEffect(() => {
      mockMCP.mounts += 1;
    }, []);
    return null;
  };
});
jest.mock("../components/mcp-analytics/useTykMCPEnabled", () => () => mockMCP.enabled);
jest.mock("../components/dashboard/TeamCostsTable", () => () => null);
jest.mock("../components/dashboard/DecisionUsagePanel", () => () => null);
jest.mock("../components/dashboard/ServiceTierUsagePanel", () => () => null);

const sp = (q) => new URLSearchParams(q);

describe("analyticsLinkParams", () => {
  it("reads the range and the App scope", () => {
    expect(analyticsLinkParams(sp("app_id=3&start_date=2026-12-01&end_date=2026-12-02"))).toEqual({
      startDate: "2026-12-01",
      endDate: "2026-12-02",
      appId: "3",
      llmId: "",
    });
    expect(analyticsLinkParams(sp("llm_id=9")).llmId).toBe("9");
  });

  it("ignores malformed or backwards values", () => {
    expect(analyticsLinkParams(sp("app_id=x&llm_id=0&start_date=2026-12-02&end_date=2026-12-01"))).toEqual({
      startDate: "",
      endDate: "",
      appId: "",
      llmId: "",
    });
    expect(analyticsLinkParams(sp("start_date=2026-12-01")).startDate).toBe("");
  });
});

describe("Dashboard deep link", () => {
  const renderAt = (url) =>
    render(
      <ThemeProvider theme={testTheme}>
        <MemoryRouter initialEntries={[url]}>
          <Routes>
            <Route path="/admin/dash" element={<Dashboard />} />
          </Routes>
        </MemoryRouter>
      </ThemeProvider>,
    );

  const usageCalls = () => apiClient.get.mock.calls.filter(([url]) => url === "/analytics/usage");

  beforeEach(() => {
    jest.clearAllMocks();
    apiClient.get.mockResolvedValue({ data: {} });
    listAll.mockResolvedValue({ data: { data: [] } });
  });

  it("opens on the linked days with the usage chart scoped to the App, until cleared", async () => {
    renderAt("/admin/dash?app_id=3&start_date=2026-12-01&end_date=2026-12-01");
    expect(await screen.findByTestId("range")).toHaveTextContent("2026-12-01..2026-12-01");
    await waitFor(() => expect(usageCalls().length).toBe(1));
    expect(usageCalls()[0][1].params).toEqual({ start_date: "2026-12-01", end_date: "2026-12-01", app_id: "3" });

    expect(await screen.findByText("App #3 only")).toBeInTheDocument();
    // The chip's delete icon clears the scope.
    await userEvent.click(screen.getByTestId("CancelIcon"));
    await waitFor(() => expect(usageCalls().length).toBe(2));
    expect(usageCalls()[1][1].params).toEqual({ start_date: "2026-12-01", end_date: "2026-12-01" });
    expect(screen.queryByText("App #3 only")).not.toBeInTheDocument();
  });
});

describe("Dashboard Model performance", () => {
  const renderDashboard = () =>
    render(
      <ThemeProvider theme={testTheme}>
        <MemoryRouter initialEntries={["/admin/dash"]}>
          <Routes>
            <Route path="/admin/dash" element={<Dashboard />} />
          </Routes>
        </MemoryRouter>
      </ThemeProvider>,
    );
  const perfCalls = () => apiClient.get.mock.calls.filter(([url]) => url === "/performance/llms");

  beforeEach(() => {
    jest.clearAllMocks();
    listAll.mockResolvedValue({ data: { data: [] } });
  });

  it("shows the section to users who can read model providers", async () => {
    apiClient.get.mockResolvedValue({ data: {} });
    renderDashboard();
    expect(await screen.findByTestId("dashboard-model-performance")).toBeInTheDocument();
    expect(screen.getByText("Model performance")).toBeInTheDocument();
  });

  it("shows the page and the section while the analytics calls are still out (yve1.80)", async () => {
    // The older analytics calls never answer here (budget-usage took 44 s
    // on 10M records); the Model performance section must not wait for them.
    apiClient.get.mockImplementation((url) =>
      url === "/performance/llms" ? Promise.resolve({ data: {} }) : new Promise(() => {}),
    );
    renderDashboard();
    expect(await screen.findByTestId("dashboard-model-performance")).toBeInTheDocument();
    await waitFor(() => expect(perfCalls().length).toBeGreaterThan(0));
    expect(screen.getByText("Analytics")).toBeInTheDocument();
    // The charts show a spinner, not "no data", until their call answers.
    expect(screen.getAllByTestId("analytics-loading").length).toBeGreaterThan(0);
    expect(screen.queryByText(/No user activity data/)).not.toBeInTheDocument();
  });

  it("leaves the whole section out without read on model providers (403)", async () => {
    apiClient.get.mockImplementation((url) =>
      url === "/performance/llms"
        ? Promise.reject(Object.assign(new Error("forbidden"), { response: { status: 403 } }))
        : Promise.resolve({ data: {} }),
    );
    renderDashboard();
    await waitFor(() => expect(perfCalls().length).toBeGreaterThan(0));
    await waitFor(() => expect(screen.queryByTestId("dashboard-model-performance")).not.toBeInTheDocument());
    expect(screen.queryByText("Model performance")).not.toBeInTheDocument();
  });
});

describe("Dashboard analytics loading (yve1.80)", () => {
  const renderAt = (url) =>
    render(
      <ThemeProvider theme={testTheme}>
        <MemoryRouter initialEntries={[url]}>
          <Routes>
            <Route path="/admin/dash" element={<Dashboard />} />
          </Routes>
        </MemoryRouter>
      </ThemeProvider>,
    );

  // Analytics calls wait until the test answers them; the rest answer {}.
  let pending;
  const answer = (url, run, data) => {
    const call = pending.filter((c) => c.url === url)[run];
    act(() => call.resolve({ data }));
  };
  const users = { labels: ["2026-12-01"], data: [4] };

  beforeEach(() => {
    jest.clearAllMocks();
    pending = [];
    listAll.mockResolvedValue({ data: { data: [] } });
    apiClient.get.mockImplementation((url, config) => {
      if (!url.startsWith("/analytics/")) return Promise.resolve({ data: {} });
      return new Promise((resolve, reject) => pending.push({ url, signal: config.signal, resolve, reject }));
    });
  });

  it("shows each chart when its own call answers", async () => {
    renderAt("/admin/dash");
    await waitFor(() => expect(pending.length).toBe(7));
    answer("/analytics/unique-users-per-day", 0, users);
    expect(await screen.findByTestId("chart-Unique Users")).toBeInTheDocument();
    // budget-usage is still out: its table shows a spinner, not "no data".
    expect(screen.getAllByTestId("analytics-loading")).toHaveLength(6);
    expect(screen.queryByText("No budget usage data available.")).not.toBeInTheDocument();
    answer("/analytics/budget-usage", 0, []);
    expect(await screen.findByText("No budget usage data available.")).toBeInTheDocument();
  });

  it("sends the panels' requests before the analytics calls", async () => {
    renderAt("/admin/dash");
    await waitFor(() => expect(pending.length).toBe(7));
    const urls = apiClient.get.mock.calls.map(([url]) => url);
    const perf = urls.indexOf("/performance/llms");
    expect(perf).toBeGreaterThanOrEqual(0);
    expect(perf).toBeLessThan(urls.findIndex((u) => u.startsWith("/analytics/")));
  });

  it("does not remount the panels as the analytics calls answer", async () => {
    // A panel inside a chart frame (MCP traffic) used to remount, and
    // refetch, on every Dashboard render: once per analytics answer.
    mockMCP.enabled = true;
    mockMCP.mounts = 0;
    try {
      renderAt("/admin/dash");
      await waitFor(() => expect(pending.length).toBe(7));
      expect(mockMCP.mounts).toBe(1);
      for (const c of [...pending]) {
        act(() => c.resolve({ data: {} }));
      }
      expect(await screen.findByTestId("chart-Unique Users")).toBeInTheDocument();
      expect(mockMCP.mounts).toBe(1);
    } finally {
      mockMCP.enabled = false;
    }
  });

  it("keeps Update disabled until every analytics call of the load has answered", async () => {
    renderAt("/admin/dash");
    await waitFor(() => expect(pending.length).toBe(7));
    const update = screen.getByRole("button", { name: "Update" });
    for (const c of pending.slice(0, 6)) {
      act(() => c.resolve({ data: {} }));
    }
    await act(() => new Promise((r) => setTimeout(r, 0)));
    expect(update).toBeDisabled();
    act(() => pending[6].resolve({ data: {} }));
    await waitFor(() => expect(update).toBeEnabled());
    await userEvent.click(update);
    await waitFor(() => expect(pending.length).toBe(14));
    expect(update).toBeDisabled();
  });

  it("empties only the chart whose call failed", async () => {
    renderAt("/admin/dash");
    await waitFor(() => expect(pending.length).toBe(7));
    act(() => pending.find((c) => c.url === "/analytics/unique-users-per-day").reject(new Error("boom")));
    answer("/analytics/chat-records-per-day", 0, { labels: ["d"], data: [1] });
    expect(await screen.findByText(/No user activity data/)).toBeInTheDocument();
    expect(await screen.findByTestId("chart-Chat Interactions")).toBeInTheDocument();
    expect(screen.getAllByTestId("analytics-loading")).toHaveLength(5);
  });

  it("drops the last load's charts and shows spinners when Update starts a new one", async () => {
    renderAt("/admin/dash");
    await waitFor(() => expect(pending.length).toBe(7));
    for (const c of [...pending]) {
      act(() => c.resolve({ data: c.url === "/analytics/unique-users-per-day" ? users : {} }));
    }
    expect(await screen.findByTestId("chart-Unique Users")).toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole("button", { name: "Update" })).toBeEnabled());
    await userEvent.click(screen.getByRole("button", { name: "Update" }));
    // At once, before the lists are back: no old chart, spinners, Update off.
    expect(screen.queryByTestId("chart-Unique Users")).not.toBeInTheDocument();
    expect(screen.getAllByTestId("analytics-loading")).toHaveLength(7);
    expect(screen.getByRole("button", { name: "Update" })).toBeDisabled();
    await waitFor(() => expect(pending.length).toBe(14));
    answer("/analytics/unique-users-per-day", 1, users);
    expect(await screen.findByTestId("chart-Unique Users")).toBeInTheDocument();
  });

  it("aborts the last load as a new one starts, before its lists are back", async () => {
    // Update is disabled mid-load; clearing the link scope starts the new load.
    renderAt("/admin/dash?app_id=3");
    await waitFor(() => expect(pending.length).toBe(7));
    // The next load's lists wait.
    let listsBack;
    const lists = new Promise((resolve) => {
      listsBack = resolve;
    });
    listAll.mockImplementation(() => lists);
    await userEvent.click(await screen.findByTestId("CancelIcon"));
    expect(pending.every((c) => c.signal.aborted)).toBe(true);
    const listSignal = listAll.mock.calls[listAll.mock.calls.length - 1][3].signal;
    expect(listSignal.aborted).toBe(false);

    // The old run's calls answer while the lists are out: nothing changes.
    for (const c of [...pending]) {
      act(() => c.resolve({ data: c.url === "/analytics/unique-users-per-day" ? users : {} }));
    }
    await act(() => new Promise((r) => setTimeout(r, 0)));
    expect(screen.queryByTestId("chart-Unique Users")).not.toBeInTheDocument();
    expect(screen.getAllByTestId("analytics-loading")).toHaveLength(7);
    expect(screen.getByRole("button", { name: "Update" })).toBeDisabled();

    act(() => listsBack({ data: { data: [] } }));
    await waitFor(() => expect(pending.length).toBe(14));
    answer("/analytics/unique-users-per-day", 1, users);
    expect(await screen.findByTestId("chart-Unique Users")).toBeInTheDocument();
  });

  it("aborts a run that a new one replaces and ignores its late answers", async () => {
    renderAt("/admin/dash?app_id=3");
    await waitFor(() => expect(pending.length).toBe(7));
    // Clearing the scope starts a second run.
    await userEvent.click(await screen.findByTestId("CancelIcon"));
    await waitFor(() => expect(pending.length).toBe(14));
    expect(pending.slice(0, 7).every((c) => c.signal.aborted)).toBe(true);
    expect(pending.slice(7).some((c) => c.signal.aborted)).toBe(false);

    answer("/analytics/unique-users-per-day", 0, users);
    // An aborted call that rejects (as axios does) changes nothing either.
    act(() => pending.find((c) => c.url === "/analytics/chat-records-per-day").reject(new Error("canceled")));
    await act(() => new Promise((r) => setTimeout(r, 0)));
    expect(screen.queryByTestId("chart-Unique Users")).not.toBeInTheDocument();
    expect(screen.queryByText(/No chat interaction data/)).not.toBeInTheDocument();
    expect(screen.getAllByTestId("analytics-loading")).toHaveLength(7);

    answer("/analytics/unique-users-per-day", 1, users);
    expect(await screen.findByTestId("chart-Unique Users")).toBeInTheDocument();

    // The old run's call failing after the new run's answer leaves it.
    answer("/analytics/most-used-llm-models", 1, { labels: ["m"], data: [1] });
    answer("/analytics/tool-usage-statistics", 1, {});
    answer("/analytics/cost-analysis", 1, { USD: { labels: ["d"], data: [1] } });
    await act(() => new Promise((r) => setTimeout(r, 0)));
    act(() => pending.filter((c) => c.url === "/analytics/cost-analysis")[0].reject(new Error("canceled")));
    await act(() => new Promise((r) => setTimeout(r, 0)));
    expect(screen.queryByText(/No cost analysis data/)).not.toBeInTheDocument();
  });
});
