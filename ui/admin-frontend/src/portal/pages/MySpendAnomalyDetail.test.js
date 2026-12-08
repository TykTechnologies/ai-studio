import React from "react";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import testTheme from "../../admin/utils/testTheme";
import MySpendAnomalyDetail from "./MySpendAnomalyDetail";
import { mySpendAnomalyService } from "../../admin/services/spendAnomalyService";
import useSystemFeatures from "../../admin/hooks/useSystemFeatures";

jest.mock("../../admin/services/spendAnomalyService", () => ({
  mySpendAnomalyService: { list: jest.fn(), get: jest.fn(), acknowledge: jest.fn() },
}));
jest.mock("../../admin/hooks/useSystemFeatures", () => ({ __esModule: true, default: jest.fn() }));
// jsdom has no canvas: the table view carries the values.
jest.mock("../../admin/components/common/MemoizedChart", () => ({ MemoizedLineChart: () => <div data-testid="chart" /> }));

const attrs = (overrides = {}) => ({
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
  resolve_reason: "",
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
  contributors: [{ dimension: "model", value: "gpt-4o", expected: 1, actual: 4.5 }],
  related_scopes: [],
  action_reason: "",
  ...overrides,
});

const detail = (overrides) => ({
  id: "7",
  type: "spend-anomalies",
  attributes: attrs(overrides),
  series: [
    { hour: "2026-12-01T09:00:00Z", actual: 1, expected: 1, band_upper: 2 },
    { hour: "2026-12-01T10:00:00Z", actual: 5, expected: 1, band_upper: 2 },
    { hour: "2026-12-01T11:00:00Z", actual: 0.5, expected: null, band_upper: null },
  ],
});

const renderDetail = (id = "7") =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[`/portal/spend-anomalies/${id}`]}>
        <Routes>
          <Route path="/portal/spend-anomalies/:id" element={<MySpendAnomalyDetail />} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>
  );

describe("MySpendAnomalyDetail", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    useSystemFeatures.mockReturnValue({ features: { feature_spend_anomalies: true }, loading: false });
  });

  it("shows the anomaly, its contributors and the hourly chart with its table", async () => {
    mySpendAnomalyService.get.mockResolvedValue(detail());
    renderDetail();
    expect(await screen.findByRole("heading", { name: "App: Support bot" })).toBeInTheDocument();
    expect(mySpendAnomalyService.get).toHaveBeenCalledWith("7");
    expect(screen.getByText("More requests")).toBeInTheDocument();
    const contributors = screen.getByRole("list", { name: "Top contributors" });
    expect(within(contributors).getByText(/gpt-4o/)).toBeInTheDocument();
    expect(within(contributors).getByText(/\$4\.50/)).toBeInTheDocument();
    expect(screen.getByTestId("chart")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Table" }));
    const hours = screen.getByRole("table", { name: "Hourly actual and expected amounts" });
    const rows = within(hours).getAllByRole("row");
    expect(rows).toHaveLength(4);
    expect(rows[2]).toHaveClass("Mui-selected");
    expect(within(rows[3]).getAllByText("—")).toHaveLength(2);
  });

  it("explains an empty contributors list (mass event)", async () => {
    mySpendAnomalyService.get.mockResolvedValue(detail({ contributors: [] }));
    renderDetail();
    expect(await screen.findByText(/Contributors not computed \(mass event\)/)).toBeInTheDocument();
  });

  it("acknowledges with an optional note", async () => {
    mySpendAnomalyService.get.mockResolvedValue(detail());
    mySpendAnomalyService.acknowledge.mockResolvedValue({ id: "7", attributes: attrs({ status: "acknowledged", action_reason: "on it" }) });
    renderDetail();
    await userEvent.click(await screen.findByRole("button", { name: "Acknowledge" }));
    const dialog = screen.getByRole("dialog");
    await userEvent.type(within(dialog).getByLabelText("Note (optional)"), " on it ");
    await userEvent.click(within(dialog).getByRole("button", { name: "Acknowledge" }));
    expect(mySpendAnomalyService.acknowledge).toHaveBeenCalledWith("7", "on it");
    expect(await screen.findByText("Last note: on it")).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole("button", { name: "Acknowledge" })).not.toBeInTheDocument());
  });

  it("keeps the dialog open with the error when acknowledging fails", async () => {
    mySpendAnomalyService.get.mockResolvedValue(detail());
    mySpendAnomalyService.acknowledge.mockRejectedValue({ response: { status: 409, data: { errors: [{ detail: "not open" }] } } });
    renderDetail();
    await userEvent.click(await screen.findByRole("button", { name: "Acknowledge" }));
    await userEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Acknowledge" }));
    expect(await within(screen.getByRole("dialog")).findByText("not open")).toBeInTheDocument();
  });

  it("offers no acknowledge on an anomaly that is not open", async () => {
    mySpendAnomalyService.get.mockResolvedValue(detail({ status: "resolved", resolve_reason: "back_in_band" }));
    renderDetail();
    expect(await screen.findByText(/Back within the expected range/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Acknowledge" })).not.toBeInTheDocument();
  });

  it("shows not found for another scope's anomaly (AC7)", async () => {
    mySpendAnomalyService.get.mockRejectedValue({ response: { status: 404 } });
    renderDetail("9");
    expect(await screen.findByText(/Anomaly not found/)).toBeInTheDocument();
  });

  it("shows an error for other failures", async () => {
    mySpendAnomalyService.get.mockRejectedValue({ response: { status: 500 } });
    renderDetail();
    expect(await screen.findByText("Could not load the anomaly.")).toBeInTheDocument();
  });

  it("says detection is off when the flag is off", async () => {
    useSystemFeatures.mockReturnValue({ features: {}, loading: false });
    renderDetail();
    expect(screen.getByText("Spend anomaly detection is not enabled.")).toBeInTheDocument();
    expect(mySpendAnomalyService.get).not.toHaveBeenCalled();
  });
});
