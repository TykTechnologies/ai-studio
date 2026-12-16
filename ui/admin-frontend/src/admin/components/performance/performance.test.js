import React, { useState } from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import apiClient from "../../utils/apiClient";
import {
  METRICS,
  clampDateRange,
  dateDaysAgo,
  formatLatency,
  formatRate,
  formatSpeed,
  previousChange,
  tooltipFor,
} from "./performanceFormat";
import { MetricValue, PreviousChange } from "./PerformanceParts";
import PerformanceCards from "./PerformanceCards";
import PerformanceBreakdown, { verdictText } from "./PerformanceBreakdown";
import PerformanceTrend, { buildTrendData } from "./PerformanceTrend";
import PerformanceSection from "./PerformanceSection";
import usePercentile, { PERCENTILE_KEY, percentileKey } from "./usePercentile";
import { clearIdentity, setIdentity } from "../../utils/identityStore";

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn() },
}));
jest.mock("react-chartjs-2", () => ({
  Line: ({ data }) => <div data-testid="chart">{data.datasets.map((d) => d.label).join(",")}</div>,
}));

const wrap = (ui) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>{ui}</MemoryRouter>
    </ThemeProvider>,
  );

const v = (value, n) => ({ value, n });
const stats = (over = {}) => ({
  requests: 1200,
  streaming_requests: 900,
  attempts: 1250,
  provider_errors: 25,
  rate_limited: 10,
  timeouts: 5,
  error_rate: 0.02,
  rate_limit_rate: 0.008,
  timeout_rate: 0.004,
  metrics: {
    ttft: v(840, 900),
    first_answer: v(1200, 900),
    provider_ttft: v(700, 900),
    output_speed: v(85.4, 800),
    end_to_end: v(2345, 1200),
    gateway_overhead: v(120, 1200),
  },
  ...over,
});
const windowOf = (pct = 95, over = {}) => ({
  from: "2026-12-01T00:00:00Z",
  to: "2026-12-15T00:00:00Z",
  percentile: pct,
  retention_days: 35,
  timings_recorded_from: "2026-12-10T00:00:00Z",
  min_samples: 200,
  ...over,
});

describe("formatters", () => {
  it("formats latency, speed and rates", () => {
    expect(formatLatency(840)).toBe("840 ms");
    expect(formatLatency(2345)).toBe("2.35 s");
    expect(formatLatency(999.4)).toBe("999 ms");
    expect(formatLatency(999.6)).toBe("1.00 s");
    expect(formatLatency(null)).toBe("–");
    expect(formatSpeed(85.4)).toBe("85 tokens/sec");
    expect(formatRate(0.0234)).toBe("2.3%");
    expect(formatRate(0)).toBe("0.0%");
  });

  it("colors the previous-period change by direction and hides it without data", () => {
    expect(previousChange(1180, 1000, "lower")).toEqual({ text: "▲ 18%", arrow: "▲", tone: "worse" });
    expect(previousChange(820, 1000, "lower").tone).toBe("better");
    expect(previousChange(120, 100, "higher").tone).toBe("better");
    expect(previousChange(120, 100, null).tone).toBe("neutral");
    expect(previousChange(100, null, "lower")).toBeNull();
    expect(previousChange(100, 0, "lower")).toBeNull();
    expect(previousChange(null, 100, "lower")).toBeNull();
  });

  it("takes the output-speed cutoff from the window", () => {
    expect(tooltipFor("output_speed", { min_output_tokens: 25 })).toContain("fewer than 25 output tokens");
    expect(tooltipFor("output_speed", null)).toContain("fewer than 10 output tokens");
    expect(tooltipFor("ttft", { min_output_tokens: 25 })).toBe(METRICS.ttft.tooltip);
  });

  it("clamps a range to retention", () => {
    const now = new Date("2026-12-15T12:00:00Z");
    expect(dateDaysAgo(35, now)).toBe("2026-11-10");
    expect(clampDateRange("2026-01-01", "2027-01-01", 35, now)).toEqual({
      start: "2026-11-10",
      end: "2026-12-15",
      min: "2026-11-10",
      max: "2026-12-15",
    });
  });
});

describe("labels and tooltips follow the DESIGN Definitions", () => {
  it.each([
    ["ttft", "Time to first token (TTFT)", "Gateway receives the request → gateway sends the first content chunk to the caller (reasoning counts)."],
    ["first_answer", "Time to first answer token", "As TTFT, but for the first non-reasoning text or tool-call chunk. Equals TTFT for models that don't stream reasoning."],
    ["provider_ttft", "Provider TTFT", "Gateway sends the upstream request → first content chunk arrives from the provider."],
    ["output_speed", "Output speed (tokens/sec)", "Output tokens after the first ÷ time from first to last token. Requests with fewer than 10 output tokens are left out."],
    ["end_to_end", "End-to-end latency", "Gateway receives the request → response complete."],
  ])("%s", (key, label, tooltip) => {
    expect(METRICS[key].label).toBe(label);
    expect(METRICS[key].tooltip).toBe(tooltip);
  });

  it("error rate and gateway overhead", () => {
    expect(METRICS.error_rate.label).toBe("Error rate");
    expect(METRICS.error_rate.tooltip).toContain(
      "Share of attempts served by this LLM that ended with a provider error (status ≥ 400 or upstream timeout). 429 rate and timeout rate are shown separately. Gateway refusals (auth, budget, gateway rate limit, filter block) are not provider errors.",
    );
    expect(METRICS.gateway_overhead.label).toBe("Gateway overhead");
    expect(METRICS.gateway_overhead.tooltip).toMatch(/^End-to-end minus provider time, split into auth & plugins/);
    ["ttft", "first_answer", "provider_ttft", "output_speed"].forEach((k) => expect(METRICS[k].streamingOnly).toBe(true));
    ["end_to_end", "gateway_overhead", "error_rate"].forEach((k) => expect(METRICS[k].streamingOnly).toBe(false));
  });
});

describe("MetricValue and PreviousChange", () => {
  it("shows the sample-size placeholder instead of a value", () => {
    wrap(<MetricValue metric={v(null, 37)} kind="latency" testId="m" />);
    expect(screen.getByTestId("m")).toHaveTextContent("Not enough data (n = 37)");
  });

  it("shows the value", () => {
    wrap(<MetricValue metric={v(2345, 300)} kind="latency" testId="m" />);
    expect(screen.getByTestId("m")).toHaveTextContent("2.35 s");
  });

  it("colors worse red and better green, and is hidden without a previous value", () => {
    const { rerender } = wrap(<PreviousChange current={1180} previous={1000} better="lower" testId="c" />);
    expect(screen.getByTestId("c")).toHaveTextContent("▲ 18%");
    expect(screen.getByTestId("c")).toHaveAttribute("data-tone", "worse");
    expect(screen.getByTestId("c")).toHaveStyle({ color: testTheme.palette.error.main });
    rerender(
      <ThemeProvider theme={testTheme}>
        <PreviousChange current={820} previous={1000} better="lower" testId="c" />
      </ThemeProvider>,
    );
    expect(screen.getByTestId("c")).toHaveTextContent("▼ 18%");
    expect(screen.getByTestId("c")).toHaveStyle({ color: testTheme.palette.success.main });
    rerender(
      <ThemeProvider theme={testTheme}>
        <PreviousChange current={820} previous={null} better="lower" testId="c" />
      </ThemeProvider>,
    );
    expect(screen.queryByTestId("c")).not.toBeInTheDocument();
  });
});

describe("PerformanceCards", () => {
  it("renders the headline cards with captions, sub-rates and changes", () => {
    wrap(<PerformanceCards summary={{ window: windowOf(), current: stats(), previous: stats({ requests: 1000 }) }} />);
    expect(screen.getByTestId("card-requests")).toHaveTextContent("1,200");
    expect(screen.getByTestId("change-requests")).toHaveAttribute("data-tone", "neutral");
    expect(screen.getByTestId("card-error_rate")).toHaveTextContent("2.0%");
    expect(screen.getByTestId("error-subrates")).toHaveTextContent("429: 0.8% · Timeouts: 0.4%");
    expect(screen.getByTestId("value-ttft")).toHaveTextContent("840 ms");
    expect(screen.getByTestId("value-end_to_end")).toHaveTextContent("2.35 s");
    expect(screen.getByTestId("value-output_speed")).toHaveTextContent("85 tokens/sec");
    expect(screen.getByTestId("card-ttft")).toHaveTextContent("Time to first token (TTFT) (p95)");
    expect(within(screen.getByTestId("card-ttft")).getByText("Streaming requests only")).toBeInTheDocument();
    expect(within(screen.getByTestId("card-end_to_end")).queryByText("Streaming requests only")).not.toBeInTheDocument();
    // Same values as the previous period: 0%, neutral.
    expect(screen.getByTestId("change-ttft")).toHaveTextContent("0%");
  });

  it("hides changes without a previous period", () => {
    wrap(<PerformanceCards summary={{ window: windowOf(), current: stats(), previous: null }} />);
    expect(screen.queryByTestId("change-ttft")).not.toBeInTheDocument();
    expect(screen.queryByTestId("change-requests")).not.toBeInTheDocument();
  });

  it("shows the placeholder below the sample-size rule", () => {
    const cur = stats();
    cur.metrics.ttft = v(null, 150);
    wrap(<PerformanceCards summary={{ window: windowOf(), current: cur, previous: null }} />);
    expect(screen.getByTestId("value-ttft")).toHaveTextContent("Not enough data (n = 150)");
  });

  it("shows an outage: attempts that all failed, no requests", () => {
    wrap(
      <PerformanceCards
        summary={{
          window: windowOf(),
          current: stats({ requests: 0, streaming_requests: 0, attempts: 50, provider_errors: 50, error_rate: 1, rate_limit_rate: 0, timeout_rate: 0 }),
        }}
      />,
    );
    expect(screen.queryByTestId("performance-empty")).not.toBeInTheDocument();
    expect(screen.getByTestId("card-error_rate")).toHaveTextContent("100.0%");
    expect(screen.getByTestId("card-requests")).toHaveTextContent("0");
    expect(screen.getByTestId("value-ttft")).toHaveTextContent("No requests in this period");
    expect(screen.getByTestId("value-end_to_end")).toHaveTextContent("No requests in this period");
  });

  it("has empty states for no requests and no streaming requests", () => {
    const { unmount } = wrap(<PerformanceCards summary={{ window: windowOf(), current: stats({ requests: 0, attempts: 0 }) }} />);
    expect(screen.getByText("No requests in this period")).toBeInTheDocument();
    expect(screen.queryByTestId("performance-cards")).not.toBeInTheDocument();
    unmount();
    wrap(<PerformanceCards summary={{ window: windowOf(), current: stats({ streaming_requests: 0 }) }} />);
    expect(screen.getByTestId("value-ttft")).toHaveTextContent("No streaming requests in this period");
    expect(screen.getByTestId("value-end_to_end")).toHaveTextContent("2.35 s");
  });
});

const breakdown = {
  average_end_to_end: 2000,
  end_to_end: v(2000, 1200),
  gateway_overhead: v(120, 1200),
  gateway_overhead_average: 100,
  segments: [
    { segment: "auth_plugins", gateway: true, average: 40, at_percentile: v(60, 1200), share: 0.02 },
    { segment: "request_filters", gateway: true, average: 50, at_percentile: v(90, 1200), share: 0.025 },
    { segment: "provider", gateway: false, average: 1900, at_percentile: v(2500, 1200), share: 0.95 },
    { segment: "other_gateway", gateway: true, average: 10, at_percentile: v(null, 0), share: 0.005 },
  ],
};

describe("PerformanceBreakdown", () => {
  it("stacks segment averages, colors gateway segments apart and links them to the config", () => {
    wrap(<PerformanceBreakdown breakdown={breakdown} percentile={95} configPath="/admin/llms/edit/7" />);
    expect(screen.getByTestId("breakdown-verdict")).toHaveTextContent("Gateway overhead: 120 ms (6%) at p95");
    expect(screen.getByTestId("breakdown-caption")).toHaveTextContent("Bar segments are averages");
    expect(screen.getByTestId("breakdown-caption")).toHaveTextContent("Average end-to-end: 2.00 s.");
    expect(screen.getByTestId("bar-provider")).toHaveStyle({ width: "95%" });
    expect(screen.getByTestId("bar-auth_plugins")).toHaveStyle({ width: "2%" });
    expect(screen.getByTestId("bar-provider")).toHaveAttribute("data-gateway", "false");
    expect(screen.getByTestId("bar-auth_plugins")).toHaveAttribute("data-gateway", "true");
    const provider = getComputedStyle(screen.getByTestId("bar-provider")).backgroundColor;
    const gateway = getComputedStyle(screen.getByTestId("bar-auth_plugins")).backgroundColor;
    expect(provider).not.toBe(gateway);
    expect(screen.getByTestId("segment-link-auth_plugins")).toHaveAttribute("href", "/admin/llms/edit/7");
    expect(screen.getByTestId("segment-link-request_filters")).toHaveAttribute("href", "/admin/llms/edit/7");
    expect(screen.queryByTestId("segment-link-provider")).not.toBeInTheDocument();
    expect(screen.queryByTestId("segment-link-other_gateway")).not.toBeInTheDocument();
    const row = screen.getByTestId("breakdown-row-request_filters");
    expect(row).toHaveTextContent("Request filters & guardrails");
    expect(row).toHaveTextContent("50 ms");
    expect(row).toHaveTextContent("90 ms");
    expect(row).toHaveTextContent("2.5%");
    expect(screen.getByTestId("breakdown-row-other_gateway")).toHaveTextContent("Not enough data (n = 0)");
  });

  it("has no links without config access, and an average verdict below the sample-size rule", () => {
    wrap(
      <PerformanceBreakdown
        breakdown={{ ...breakdown, gateway_overhead: v(null, 50), end_to_end: v(null, 50) }}
        percentile={99}
      />,
    );
    expect(screen.queryByTestId("segment-link-auth_plugins")).not.toBeInTheDocument();
    expect(screen.getByTestId("breakdown-verdict")).toHaveTextContent("Gateway overhead: 100 ms (5%) on average");
    expect(verdictText({}, 95)).toBeNull();
  });

  it("shows an empty state without requests, and says so when requests have no phase timings", () => {
    const { unmount } = wrap(<PerformanceBreakdown breakdown={{ segments: [], average_end_to_end: null }} percentile={95} />);
    expect(screen.getByTestId("breakdown-empty")).toHaveTextContent("No requests in this period");
    unmount();
    wrap(<PerformanceBreakdown breakdown={{ segments: [], average_end_to_end: null }} percentile={95} requests={12} />);
    expect(screen.getByTestId("breakdown-empty")).toHaveTextContent("No gateway phase timings in this period");
  });

  it("keeps a segment's color whichever others are present, and shows unknown segments", () => {
    const color = (id) => getComputedStyle(screen.getByTestId(id)).backgroundColor;
    const { unmount } = wrap(<PerformanceBreakdown breakdown={breakdown} percentile={95} />);
    const filters = color("bar-request_filters");
    unmount();
    const withoutAuth = { ...breakdown, segments: breakdown.segments.filter((s) => s.segment !== "auth_plugins") };
    wrap(<PerformanceBreakdown breakdown={withoutAuth} percentile={95} />);
    expect(color("bar-request_filters")).toBe(filters);
  });

  it("shows a segment it does not know under its API name, in the bar and the table", () => {
    const extra = {
      ...breakdown,
      segments: [...breakdown.segments, { segment: "cache_lookup", gateway: true, average: 20, at_percentile: v(30, 1200), share: 0.01 }],
    };
    wrap(<PerformanceBreakdown breakdown={extra} percentile={95} />);
    expect(screen.getByTestId("bar-cache_lookup")).toHaveStyle({ width: "1%" });
    expect(screen.getByTestId("breakdown-row-cache_lookup")).toHaveTextContent("cache_lookup");
    expect(screen.getByTestId("breakdown-row-cache_lookup")).toHaveTextContent("1.0%");
  });
});

describe("PerformanceTrend", () => {
  const series = {
    granularity: "hour",
    points: [
      { time: "2026-12-15T10:00:00Z", p50: 500, value: 900, n: 300 },
      { time: "2026-12-15T11:00:00Z", p50: 520, value: null, n: 80 },
    ],
  };

  it("plots p50 and the selected percentile, with gaps below the sample-size rule", () => {
    const d = buildTrendData(series, "ttft", 99, { main: "#00f", p50: "#999" });
    expect(d.datasets.map((x) => x.label)).toEqual(["p50", "p99"]);
    expect(d.datasets[1].data[1].y).toBeNull();
    const rate = buildTrendData({ points: [{ time: "t", value: 0.05, n: 10 }] }, "error_rate", 95, { main: "#00f", p50: "#999" });
    expect(rate.datasets).toHaveLength(1);
    expect(rate.datasets[0].data[0].y).toBe(5);
  });

  it("toggles the metric and shows empty states instead of empty charts", () => {
    const onMetric = jest.fn();
    const { rerender } = wrap(
      <PerformanceTrend series={series} metric="ttft" onMetricChange={onMetric} percentile={95} requests={10} streamingRequests={5} />,
    );
    expect(screen.getByTestId("chart")).toHaveTextContent("p50,p95");
    fireEvent.click(screen.getByRole("button", { name: "End-to-end" }));
    expect(onMetric).toHaveBeenCalledWith("end_to_end");
    rerender(
      <ThemeProvider theme={testTheme}>
        <MemoryRouter>
          <PerformanceTrend series={series} metric="ttft" onMetricChange={onMetric} percentile={95} requests={10} streamingRequests={0} />
        </MemoryRouter>
      </ThemeProvider>,
    );
    expect(screen.getByTestId("trend-empty")).toHaveTextContent("No streaming requests in this period");
    expect(screen.queryByTestId("chart")).not.toBeInTheDocument();
  });

  it("draws no chart while loading, after a failure, or without points", () => {
    const props = { metric: "ttft", onMetricChange: jest.fn(), percentile: 95, requests: 10, streamingRequests: 5 };
    const cases = [
      [{ series: null, loading: true }, "trend-loading"],
      [{ series: null, failed: true }, "trend-failed"],
      [{ series: null }, "trend-failed"],
      [{ series: { granularity: "day", points: [] } }, "trend-insufficient"],
    ];
    for (const [extra, testId] of cases) {
      const { unmount } = wrap(<PerformanceTrend {...props} {...extra} />);
      expect(screen.getByTestId(testId)).toBeInTheDocument();
      expect(screen.queryByTestId("chart")).not.toBeInTheDocument();
      unmount();
    }
  });
});

describe("PerformanceSection", () => {
  const today = dateDaysAgo(0);
  const respond = (url, { params }) => {
    const w = windowOf(params.percentile, { timings_recorded_from: `${dateDaysAgo(3)}T00:00:00Z` });
    if (url.endsWith("/breakdown")) return Promise.resolve({ data: { data: { ...breakdown, window: w } } });
    if (url.endsWith("/series")) {
      return Promise.resolve({
        data: { data: { window: w, granularity: "day", points: [{ time: `${dateDaysAgo(1)}T00:00:00Z`, p50: 400, value: 800, n: 900 }] } },
      });
    }
    const cur = stats();
    cur.metrics.ttft = v(params.percentile === 99 ? null : 840, 900);
    return Promise.resolve({ data: { data: { window: w, current: cur, previous: null } } });
  };

  const Harness = ({ start = dateDaysAgo(7) }) => {
    const [percentile, setPercentile] = usePercentile();
    const [s, setS] = useState(start);
    const [e, setE] = useState(today);
    return (
      <>
        <span data-testid="range">{`${s}..${e}`}</span>
        <PerformanceSection
          llmId="7"
          startDate={s}
          endDate={e}
          onStartDateChange={setS}
          onEndDateChange={setE}
          percentile={percentile}
          onPercentileChange={setPercentile}
          configPath="/admin/llms/edit/7"
        />
      </>
    );
  };

  beforeEach(() => {
    jest.clearAllMocks();
    window.localStorage.clear();
    apiClient.get.mockImplementation(respond);
  });

  it("defaults to p95, and the selector changes every value and is remembered", async () => {
    const { unmount } = wrap(<Harness />);
    expect(await screen.findByTestId("value-ttft")).toHaveTextContent("840 ms");
    expect(screen.getByRole("button", { name: "p95" })).toHaveAttribute("aria-pressed", "true");
    for (const suffix of ["", "/breakdown", "/series"]) {
      expect(apiClient.get).toHaveBeenCalledWith(`/llms/7/performance${suffix}`, {
        params: expect.objectContaining({ percentile: 95 }),
      });
    }

    apiClient.get.mockClear();
    fireEvent.click(screen.getByRole("button", { name: "p99" }));
    await waitFor(() => expect(screen.getByTestId("value-ttft")).toHaveTextContent("Not enough data (n = 900)"));
    expect(screen.getByTestId("card-end_to_end")).toHaveTextContent("(p99)");
    expect(screen.getByTestId("breakdown-table")).toHaveTextContent("p99");
    expect(screen.getByTestId("chart")).toHaveTextContent("p50,p99");
    for (const suffix of ["", "/breakdown", "/series"]) {
      expect(apiClient.get).toHaveBeenCalledWith(`/llms/7/performance${suffix}`, {
        params: expect.objectContaining({ percentile: 99 }),
      });
    }
    expect(window.localStorage.getItem(PERCENTILE_KEY)).toBe("99");
    expect(percentileKey()).toBe(PERCENTILE_KEY); // no signed-in user here

    // A reload reads the remembered percentile.
    unmount();
    wrap(<Harness />);
    await screen.findByTestId("value-ttft");
    expect(screen.getByRole("button", { name: "p99" })).toHaveAttribute("aria-pressed", "true");
  });

  it("remembers the percentile per signed-in user", async () => {
    setIdentity({ id: "41", attributes: {} });
    window.localStorage.setItem(`${PERCENTILE_KEY}.42`, "50");
    try {
      wrap(<Harness />);
      await screen.findByTestId("value-ttft");
      expect(screen.getByRole("button", { name: "p95" })).toHaveAttribute("aria-pressed", "true");
      fireEvent.click(screen.getByRole("button", { name: "p90" }));
      expect(window.localStorage.getItem(`${PERCENTILE_KEY}.41`)).toBe("90");
      expect(window.localStorage.getItem(`${PERCENTILE_KEY}.42`)).toBe("50");
      await screen.findByText("Time to first token (TTFT) (p90)");
    } finally {
      clearIdentity();
    }
  });

  it("caps the date picker at retention and shows the notes", async () => {
    wrap(<Harness start={dateDaysAgo(7)} />);
    expect(await screen.findByTestId("retention-note")).toHaveTextContent("Performance data is kept for 35 days");
    expect(screen.getByTestId("recorded-from-note")).toHaveTextContent(
      `TTFT and output speed are recorded from ${dateDaysAgo(3)}`,
    );
    const start = screen.getByLabelText("Start Date");
    expect(start).toHaveAttribute("min", dateDaysAgo(35));
    expect(start).toHaveAttribute("max", today);
    expect(screen.getByLabelText("End Date")).toHaveAttribute("min", dateDaysAgo(35));

    fireEvent.change(start, { target: { value: dateDaysAgo(90) } });
    expect(screen.getByTestId("range")).toHaveTextContent(`${dateDaysAgo(35)}..${today}`);
    await waitFor(() =>
      expect(apiClient.get).toHaveBeenCalledWith("/llms/7/performance", {
        params: expect.objectContaining({ start_date: dateDaysAgo(35) }),
      }),
    );
    await screen.findByTestId("value-ttft");
  });

  it("never shows the previous selection's data while the new one loads", async () => {
    wrap(<Harness />);
    expect(await screen.findByTestId("value-ttft")).toHaveTextContent("840 ms");
    let release;
    const pending = new Promise((resolve) => {
      release = resolve;
    });
    apiClient.get.mockImplementation((url, cfg) => pending.then(() => respond(url, cfg)));
    fireEvent.click(screen.getByRole("button", { name: "p99" }));
    expect(screen.queryByTestId("value-ttft")).not.toBeInTheDocument();
    expect(screen.queryByTestId("performance-breakdown")).not.toBeInTheDocument();
    expect(screen.getByRole("progressbar")).toBeInTheDocument();
    release();
    await waitFor(() => expect(screen.getByTestId("value-ttft")).toHaveTextContent("Not enough data (n = 900)"));
  });

  it("keeps the newest selection when an older one answers late", async () => {
    wrap(<Harness />);
    expect(await screen.findByTestId("value-ttft")).toHaveTextContent("840 ms");
    // p90 and p99 answer only when released; p99 first, then p90.
    const held = { 90: [], 99: [] };
    apiClient.get.mockImplementation(
      (url, cfg) => new Promise((resolve) => held[cfg.params.percentile].push(() => resolve(respond(url, cfg)))),
    );
    fireEvent.click(screen.getByRole("button", { name: "p90" }));
    await waitFor(() => expect(held[90]).toHaveLength(3)); // summary, breakdown, series
    expect(screen.queryByTestId("value-ttft")).not.toBeInTheDocument(); // not p95's
    fireEvent.click(screen.getByRole("button", { name: "p99" }));
    await waitFor(() => expect(held[99]).toHaveLength(3));
    held[99].forEach((release) => release());
    await waitFor(() => expect(screen.getByTestId("value-ttft")).toHaveTextContent("Not enough data (n = 900)"));
    expect(await screen.findByTestId("chart")).toHaveTextContent("p50,p99");

    held[90].forEach((release) => release());
    // Let the late answers settle, then check p99 is still shown.
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(screen.getByTestId("value-ttft")).toHaveTextContent("Not enough data (n = 900)");
    expect(screen.getByTestId("card-end_to_end")).toHaveTextContent("(p99)");
    expect(screen.getByTestId("breakdown-table")).toHaveTextContent("p99");
    expect(screen.getByTestId("chart")).toHaveTextContent("p50,p99");
  });

  it("clamps a shared range that starts before retention, in the picker and the requests", async () => {
    wrap(<Harness start={dateDaysAgo(60)} />);
    await waitFor(() => expect(screen.getByLabelText("Start Date")).toHaveValue(dateDaysAgo(35)));
    await waitFor(() =>
      expect(apiClient.get).toHaveBeenLastCalledWith(expect.stringMatching(/^\/llms\/7\/performance/), {
        params: expect.objectContaining({ start_date: dateDaysAgo(35) }),
      }),
    );
    expect(screen.getByTestId("range")).toHaveTextContent(`${dateDaysAgo(60)}..${today}`); // the page's range is untouched
    await screen.findByTestId("value-ttft");
  });

  it("hides the recorded-from note when the range starts after it", async () => {
    wrap(<Harness start={dateDaysAgo(1)} />);
    await screen.findByTestId("retention-note");
    expect(screen.queryByTestId("recorded-from-note")).not.toBeInTheDocument();
  });

  it("in an outage shows the error rate and its trend", async () => {
    apiClient.get.mockImplementation((url, cfg) => {
      if (url.endsWith("/breakdown")) return Promise.resolve({ data: { data: { window: windowOf(), segments: [], average_end_to_end: null } } });
      if (url.endsWith("/series")) {
        return Promise.resolve({
          data: { data: { window: windowOf(), granularity: "day", points: [{ time: "2026-12-14T00:00:00Z", value: cfg.params.metric === "error_rate" ? 1 : null, n: 50 }] } },
        });
      }
      return Promise.resolve({
        data: { data: { window: windowOf(), current: stats({ requests: 0, streaming_requests: 0, attempts: 50, error_rate: 1 }), previous: null } },
      });
    });
    wrap(<Harness />);
    expect(await screen.findByTestId("card-error_rate")).toHaveTextContent("100.0%");
    await waitFor(() =>
      expect(apiClient.get).toHaveBeenCalledWith("/llms/7/performance/series", { params: expect.objectContaining({ metric: "error_rate" }) }),
    );
    expect(await screen.findByTestId("chart")).toHaveTextContent("Error rate");
    expect(screen.getByTestId("breakdown-empty")).toBeInTheDocument();
  });

  it("shows the empty state without requests or attempts", async () => {
    apiClient.get.mockImplementation((url, cfg) =>
      url.endsWith("/breakdown") || url.endsWith("/series")
        ? respond(url, cfg)
        : Promise.resolve({ data: { data: { window: windowOf(), current: stats({ requests: 0, attempts: 0 }), previous: null } } }),
    );
    wrap(<Harness />);
    expect(await screen.findByText("No requests in this period")).toBeInTheDocument();
    expect(screen.queryByTestId("performance-trend")).not.toBeInTheDocument();
    expect(screen.queryByTestId("performance-breakdown")).not.toBeInTheDocument();
  });
});
