import React from "react";
import { render, screen, waitFor } from "@testing-library/react";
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
jest.mock("../components/common/MemoizedChart", () => ({ MemoizedLineChart: () => null, MemoizedBarChart: () => null }));
jest.mock("../components/common/DateRangePicker", () => ({ startDate, endDate }) => (
  <div data-testid="range">{`${startDate}..${endDate}`}</div>
));
jest.mock("../components/wizards/ChatRoomWizard", () => () => null);
jest.mock("../components/mcp-analytics/MCPTrafficPanel", () => () => null);
jest.mock("../components/mcp-analytics/useTykMCPEnabled", () => () => false);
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
