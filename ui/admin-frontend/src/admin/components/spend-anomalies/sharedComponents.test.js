import React from "react";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import AnomalyChart, { formatHour } from "./AnomalyChart";
import ContributorsList from "./ContributorsList";
import { SeverityChip, StatusChip } from "./SpendAnomalyChips";

let mockChartData;
jest.mock("../common/MemoizedChart", () => ({
  MemoizedLineChart: (props) => {
    mockChartData = props.data;
    return <div data-testid="chart" />;
  },
}));

const series = [
  { hour: "2026-03-10T12:00:00Z", actual: 2, expected: 2.1, band_upper: 3 },
  { hour: "2026-03-10T13:00:00Z", actual: 12.5, expected: 2, band_upper: 3.2 },
  { hour: "2026-03-10T14:00:00Z", actual: 1, expected: null, band_upper: null },
];

describe("AnomalyChart", () => {
  it("plots actual, expected and the band edge, with gaps where there is no baseline", () => {
    render(<AnomalyChart series={series} metric="cost" currency="USD" windowStart="2026-03-10T13:00:00Z" windowEnd="2026-03-10T14:00:00Z" granularity="hour" />);
    expect(screen.getByTestId("chart")).toBeInTheDocument();
    expect(mockChartData.labels).toEqual(["2026-03-10 12:00 UTC", "2026-03-10 13:00 UTC", "2026-03-10 14:00 UTC"]);
    expect(mockChartData.datasets.map((d) => d.data)).toEqual([
      [2, 12.5, 1],
      [2.1, 2, null],
      [3, 3.2, null],
    ]);
  });

  it("offers the same numbers as a table, marking the anomaly's window", async () => {
    render(<AnomalyChart series={series} metric="cost" currency="USD" windowStart="2026-03-10T13:00:00Z" windowEnd="2026-03-10T14:00:00Z" granularity="hour" />);
    await userEvent.click(screen.getByRole("button", { name: "Table" }));
    const table = screen.getByRole("table", { name: "Hourly actual and expected amounts" });
    const rows = within(table).getAllByRole("row");
    expect(rows).toHaveLength(4);
    expect(within(rows[2]).getByText("$12.50")).toBeInTheDocument();
    expect(within(rows[2]).getByText("Yes")).toBeInTheDocument();
    expect(within(rows[1]).queryByText("Yes")).not.toBeInTheDocument();
    expect(within(rows[3]).getAllByText("—")).toHaveLength(2);
    expect(screen.queryByTestId("chart")).not.toBeInTheDocument();
  });

  it("says so when there is no data", () => {
    render(<AnomalyChart series={[]} metric="cost" currency="USD" />);
    expect(screen.getByText("No hourly data for this window.")).toBeInTheDocument();
  });

  it("formats hours in UTC", () => {
    expect(formatHour("2026-03-10T00:00:00Z")).toBe("2026-03-10 00:00 UTC");
    expect(formatHour("nope")).toBe("—");
  });
});

describe("ContributorsList", () => {
  it("lists the top contributors with the driver", () => {
    render(
      <ContributorsList
        driver="mix"
        metric="cost"
        currency="EUR"
        contributors={[
          { dimension: "model", value: "gpt-premium", expected: 1, actual: 9.5 },
          { dimension: "project", value: "Apollo", id: "8", expected: 1, actual: 8 },
          { dimension: "agent_type", value: "Codex", id: "codex", expected: 1, actual: 7 },
        ]}
      />
    );
    expect(screen.getByText("Costlier models")).toBeInTheDocument();
    expect(screen.getByText("Model: gpt-premium")).toBeInTheDocument();
    expect(screen.getByText("Project: Apollo")).toBeInTheDocument();
    expect(screen.getByText("Agent type: Codex")).toBeInTheDocument();
    expect(screen.getByText("EUR 9.50 (expected EUR 1.00)")).toBeInTheDocument();
  });

  it("marks an on-behalf-of user who was not verified", () => {
    const user = { dimension: "on_behalf_of", expected: 1, actual: 2 };
    render(
      <ContributorsList
        metric="cost"
        currency="USD"
        contributors={[
          { ...user, value: "jane", verification: "declared" },
          { ...user, value: "joe", verification: "verified" },
          { ...user, value: "kim" },
          { ...user, dimension: "acting_agent", value: "bot" },
        ]}
      />
    );
    const items = screen.getAllByRole("listitem");
    expect(items[0]).toHaveTextContent(/^On behalf of: jane \(declared, not verified\)\$2\.00/);
    expect(items[1]).toHaveTextContent(/^On behalf of: joe ?\$2\.00/);
    expect(items[3]).toHaveTextContent(/^Acting agent: bot ?\$2\.00/);
    expect(items[2]).toHaveTextContent(/^On behalf of: kim \(verification not recorded\)\$2\.00/);
  });

  it("shows the mass-event state for an empty list", () => {
    render(<ContributorsList contributors={[]} metric="cost" currency="USD" />);
    expect(screen.getByText(/Contributors not computed \(mass event\)/)).toBeInTheDocument();
    expect(screen.queryByRole("list")).not.toBeInTheDocument();
  });
});

describe("chips", () => {
  it("label severity and status", () => {
    render(
      <>
        <SeverityChip severity="critical" />
        <StatusChip status="acknowledged" />
        <StatusChip status="something_new" />
      </>
    );
    expect(screen.getByText("Critical")).toBeInTheDocument();
    expect(screen.getByText("Acknowledged")).toBeInTheDocument();
    expect(screen.getByText("something_new")).toBeInTheDocument();
  });
});

describe("chip contrast (TAS-66 QA)", () => {
  const { ThemeProvider, createTheme, getContrastRatio } = jest.requireActual("@mui/material/styles");
  const themes = { light: createTheme({ palette: { mode: "light" } }), dark: createTheme({ palette: { mode: "dark" } }) };

  // The filled chips' text against their fill must meet WCAG AA for small text.
  it.each(["light", "dark"])("every filled chip reaches 4.5:1 in the %s theme", (mode) => {
    render(
      <ThemeProvider theme={themes[mode]}>
        <SeverityChip severity="high" />
        <StatusChip status="acknowledged" />
      </ThemeProvider>,
    );
    for (const text of ["High", "Acknowledged"]) {
      const chip = screen.getByText(text).closest(".MuiChip-root");
      const style = window.getComputedStyle(chip);
      expect(style.backgroundColor).not.toBe("");
      expect(getContrastRatio(style.color, style.backgroundColor)).toBeGreaterThanOrEqual(4.5);
    }
  });
});

describe("AnomalyChart colors", () => {
  it("takes the line colors from the theme, so dark mode keeps their contrast", () => {
    const { ThemeProvider, createTheme } = jest.requireActual("@mui/material/styles");
    const dark = createTheme({ palette: { mode: "dark" } });
    render(
      <ThemeProvider theme={dark}>
        <AnomalyChart series={series} metric="cost" currency="USD" windowStart="2026-03-10T13:00:00Z" windowEnd="2026-03-10T14:00:00Z" granularity="hour" />
      </ThemeProvider>,
    );
    expect(mockChartData.datasets.map((d) => d.borderColor)).toEqual([
      dark.palette.error.main,
      dark.palette.primary.main,
      dark.palette.text.secondary,
    ]);
  });
});

describe("AnomalyChart registration", () => {
  it("registers the Chart.js parts it uses", () => {
    const { Chart } = jest.requireActual("chart.js");
    expect(() => Chart.registry.getScale("linear")).not.toThrow();
    expect(() => Chart.registry.getScale("category")).not.toThrow();
    expect(() => Chart.registry.getElement("line")).not.toThrow();
    expect(() => Chart.registry.getElement("point")).not.toThrow();
  });
});
