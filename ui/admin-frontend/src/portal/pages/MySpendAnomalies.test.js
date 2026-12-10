import React from "react";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import testTheme from "../../admin/utils/testTheme";
import MySpendAnomalies from "./MySpendAnomalies";
import { mySpendAnomalyService } from "../../admin/services/spendAnomalyService";
import useSystemFeatures from "../../admin/hooks/useSystemFeatures";

jest.mock("../../admin/services/spendAnomalyService", () => ({
  mySpendAnomalyService: { list: jest.fn(), get: jest.fn(), acknowledge: jest.fn() },
}));
jest.mock("../../admin/hooks/useSystemFeatures", () => ({ __esModule: true, default: jest.fn() }));

const anomaly = (id, overrides = {}) => ({
  id: String(id),
  type: "spend-anomalies",
  attributes: {
    scope_type: "app",
    scope_id: 3,
    scope_name: "Support bot",
    currency: "USD",
    metric: "cost",
    type: "hourly",
    granularity: "hour",
    window_start: "2026-12-01T10:00:00Z",
    window_end: "2026-12-01T11:00:00Z",
    status: "open",
    severity: "high",
    confidence: "normal",
    expected: 1,
    band_upper: 2,
    actual: 5,
    projected: null,
    deviation_pct: 400,
    new_activity: false,
    excess: 3,
    driver: "volume",
    contributors: [],
    related_scopes: [],
    ...overrides,
  },
});

const renderList = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={["/portal/spend-anomalies"]}>
        <Routes>
          <Route path="/portal/spend-anomalies" element={<MySpendAnomalies />} />
          <Route path="/portal/spend-anomalies/:id" element={<div>detail page</div>} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>
  );

describe("MySpendAnomalies", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    useSystemFeatures.mockReturnValue({ features: { feature_spend_anomalies: true }, loading: false });
  });

  it("lists the owner's anomalies with amounts in currency units", async () => {
    mySpendAnomalyService.list.mockResolvedValue({
      data: [anomaly(7), anomaly(8, { scope_type: "team", scope_name: "Data team", deviation_pct: null, new_activity: true, status: "acknowledged" })],
      meta: { total_count: 2 },
    });
    renderList();
    const table = await screen.findByRole("table", { name: "Spend anomalies" });
    const rows = within(table).getAllByRole("row");
    expect(rows).toHaveLength(3);
    expect(within(rows[1]).getByText("App: Support bot")).toBeInTheDocument();
    expect(within(rows[1]).getByText("$5.00")).toBeInTheDocument();
    expect(within(rows[1]).getByText("+400%")).toBeInTheDocument();
    expect(within(rows[2]).getByText("Team: Data team")).toBeInTheDocument();
    expect(within(rows[2]).getByText("New activity")).toBeInTheDocument();
    expect(within(rows[2]).getByText("Acknowledged")).toBeInTheDocument();
    expect(mySpendAnomalyService.list).toHaveBeenCalledWith({ page: 1, page_size: 25 });
  });

  it("filters by status from the tabs", async () => {
    mySpendAnomalyService.list.mockResolvedValue({ data: [], meta: { total_count: 0 } });
    renderList();
    await screen.findByText("No spend anomalies");
    await userEvent.click(screen.getByRole("tab", { name: "Resolved" }));
    await waitFor(() =>
      expect(mySpendAnomalyService.list).toHaveBeenLastCalledWith({ page: 1, page_size: 25, status: "resolved" })
    );
  });

  it("keeps the current tab's list when an earlier tab's response arrives last", async () => {
    let resolveAll;
    mySpendAnomalyService.list
      .mockImplementationOnce(() => new Promise((resolve) => (resolveAll = resolve)))
      .mockResolvedValueOnce({
        data: [anomaly(9, { scope_name: "Resolved bot", status: "resolved" })],
        meta: { total_count: 1 },
      });
    renderList();
    await userEvent.click(screen.getByRole("tab", { name: "Resolved" }));
    expect(await screen.findByText("App: Resolved bot")).toBeInTheDocument();

    resolveAll({ data: [anomaly(7, { scope_name: "Stale bot" })], meta: { total_count: 1 } });
    await waitFor(() => expect(mySpendAnomalyService.list).toHaveBeenCalledTimes(2));
    await new Promise((r) => setTimeout(r, 0));
    expect(screen.getByText("App: Resolved bot")).toBeInTheDocument();
    expect(screen.queryByText("App: Stale bot")).not.toBeInTheDocument();
  });

  it("opens the detail from a row, by click or keyboard", async () => {
    mySpendAnomalyService.list.mockResolvedValue({ data: [anomaly(7)], meta: { total_count: 1 } });
    renderList();
    const row = await screen.findByRole("row", { name: /App: Support bot/ });
    row.focus();
    await userEvent.keyboard("{Enter}");
    expect(await screen.findByText("detail page")).toBeInTheDocument();
  });

  it("shows the empty state", async () => {
    mySpendAnomalyService.list.mockResolvedValue({ data: [], meta: { total_count: 0 } });
    renderList();
    expect(await screen.findByText("No spend anomalies")).toBeInTheDocument();
  });

  it("shows an error when the list fails", async () => {
    mySpendAnomalyService.list.mockRejectedValue({ response: { data: { errors: [{ detail: "boom" }] } } });
    renderList();
    expect(await screen.findByText("boom")).toBeInTheDocument();
  });

  it("says detection is off and calls nothing when the flag is off", async () => {
    useSystemFeatures.mockReturnValue({ features: { feature_spend_anomalies: false }, loading: false });
    renderList();
    expect(screen.getByText("Spend anomaly detection is not enabled.")).toBeInTheDocument();
    expect(mySpendAnomalyService.list).not.toHaveBeenCalled();
  });
});
