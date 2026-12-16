import React, { useMemo } from "react";
import { Box, CircularProgress, ToggleButton, ToggleButtonGroup, Typography } from "@mui/material";
import { useTheme } from "@mui/material/styles";
import { Line } from "react-chartjs-2";
import {
  CategoryScale,
  Chart as ChartJS,
  Legend,
  LinearScale,
  LineElement,
  PointElement,
  TimeScale,
  Tooltip as ChartTooltip,
} from "chart.js";
import "chartjs-adapter-date-fns";
import { PerformanceEmpty, StreamingOnlyChip } from "./PerformanceParts";
import {
  METRICS,
  NO_REQUESTS_TEXT,
  NO_STREAMING_TEXT,
  STREAMING_ONLY_CAPTION,
  formatMetric,
  tooltipFor,
} from "./performanceFormat";

ChartJS.register(CategoryScale, LinearScale, PointElement, LineElement, ChartTooltip, Legend, TimeScale);

// TREND_METRICS are the metrics the trend chart can show, in toggle order.
export const TREND_METRICS = ["ttft", "first_answer", "output_speed", "end_to_end", "error_rate"];

const hasValue = (p) => (p.value !== null && p.value !== undefined) || (p.p50 !== null && p.p50 !== undefined);

// buildTrendData turns series points into chart datasets: p50 and the
// selected percentile (error_rate: one line). Points below the sample-size
// rule are gaps, never zeros.
export const buildTrendData = (series, metric, percentile, colors) => {
  const points = series?.points || [];
  const def = METRICS[metric];
  const scale = (v) => (v === null || v === undefined ? null : def.kind === "rate" ? v * 100 : v);
  const datasets = [];
  if (def.kind !== "rate") {
    datasets.push({
      label: "p50",
      data: points.map((p) => ({ x: p.time, y: scale(p.p50) })),
      borderColor: colors.p50,
      backgroundColor: colors.p50,
      borderDash: [4, 4],
      spanGaps: false,
    });
  }
  datasets.push({
    label: def.kind === "rate" ? def.label : `p${percentile}`,
    data: points.map((p) => ({ x: p.time, y: scale(p.value) })),
    borderColor: colors.main,
    backgroundColor: colors.main,
    spanGaps: false,
  });
  return { datasets };
};

// PerformanceTrend is the trend chart with its metric toggle: p50 plus the
// selected percentile per hour (ranges up to 2 days) or per day.
// requests are chat records (latency); attempts are proxy log attempts
// (error rate): a window where every attempt failed has only attempts.
// loading: the series for this selection is in flight; failed: it could
// not be loaded. Neither draws a chart, and nor do points without values.
const PerformanceTrend = ({ series, loading, failed, metric, onMetricChange, percentile, streamingRequests, requests, attempts }) => {
  const theme = useTheme();
  const def = METRICS[metric];
  const points = useMemo(() => series?.points || [], [series]);
  const colors = { main: theme.palette.primary.main, p50: theme.palette.grey[500] };
  const data = useMemo(() => buildTrendData(series, metric, percentile, colors), [series, metric, percentile, colors.main, colors.p50]); // eslint-disable-line react-hooks/exhaustive-deps

  const options = useMemo(
    () => ({
      responsive: true,
      maintainAspectRatio: false,
      interaction: { mode: "index", intersect: false },
      scales: {
        x: { type: "time", time: { unit: series?.granularity === "hour" ? "hour" : "day" } },
        y: {
          beginAtZero: true,
          ticks: {
            callback: (v) => (def.kind === "rate" ? `${v}%` : formatMetric(def.kind, v)),
          },
        },
      },
      plugins: {
        tooltip: {
          callbacks: {
            label: (ctx) => {
              const p = points[ctx.dataIndex];
              const v = def.kind === "rate" ? `${ctx.parsed.y.toFixed(1)}%` : formatMetric(def.kind, ctx.parsed.y);
              return `${ctx.dataset.label}: ${v}${p ? ` (n = ${p.n})` : ""}`;
            },
          },
        },
      },
    }),
    [series?.granularity, def.kind, points],
  );

  let empty = null;
  if (def.kind === "rate" ? !attempts && !requests : !requests) empty = NO_REQUESTS_TEXT;
  else if (def.streamingOnly && !streamingRequests) empty = NO_STREAMING_TEXT;

  return (
    <Box data-testid="performance-trend">
      <Box display="flex" alignItems="center" justifyContent="space-between" flexWrap="wrap" gap={1} mb={1}>
        <ToggleButtonGroup
          exclusive
          size="small"
          value={metric}
          onChange={(_, v) => v && onMetricChange(v)}
          aria-label="Trend metric"
          data-testid="trend-metric"
          sx={{ "& .MuiToggleButton-root": { textTransform: "none" } }}
        >
          {TREND_METRICS.map((m) => (
            <ToggleButton key={m} value={m} title={tooltipFor(m, series?.window)}>
              {METRICS[m].short}
            </ToggleButton>
          ))}
        </ToggleButtonGroup>
        {def.streamingOnly && <StreamingOnlyChip text={STREAMING_ONLY_CAPTION} />}
      </Box>
      {empty ? (
        <PerformanceEmpty text={empty} testId="trend-empty" />
      ) : loading ? (
        <Box display="flex" justifyContent="center" py={4} data-testid="trend-loading">
          <CircularProgress size={24} />
        </Box>
      ) : failed || !series ? (
        <PerformanceEmpty text="The trend could not be loaded." testId="trend-failed" />
      ) : !points.some(hasValue) ? (
        <Typography variant="body2" color="text.secondary" py={4} textAlign="center" data-testid="trend-insufficient">
          Not enough data in any {series?.granularity === "hour" ? "hour" : "day"} of this period
        </Typography>
      ) : (
        <Box height={280}>
          <Line options={options} data={data} />
        </Box>
      )}
    </Box>
  );
};

export default PerformanceTrend;
