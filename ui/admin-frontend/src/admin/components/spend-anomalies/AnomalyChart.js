import React, { useMemo, useState } from "react";
import {
  Box,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  ToggleButton,
  ToggleButtonGroup,
  Typography,
} from "@mui/material";
import { useTheme } from "@mui/material/styles";
import {
  CategoryScale,
  Chart as ChartJS,
  Legend,
  LinearScale,
  LineElement,
  PointElement,
  Tooltip,
} from "chart.js";
import { MemoizedLineChart } from "../common/MemoizedChart";
import { formatAmount } from "./format";

// Registered here so the chart works when it is the first on the page (a
// portal deep link from a notification).
ChartJS.register(CategoryScale, LinearScale, PointElement, LineElement, Tooltip, Legend);

// "2026-03-10 14:00 UTC": the detector's windows are UTC hours.
export const formatHour = (hour) => {
  const d = new Date(hour);
  if (Number.isNaN(d.getTime())) return "—";
  return `${d.toISOString().slice(0, 16).replace("T", " ")} UTC`;
};

const inWindow = (hour, windowStart, windowEnd) => {
  const t = new Date(hour).getTime();
  return t >= new Date(windowStart).getTime() && t < new Date(windowEnd).getTime();
};

/**
 * AnomalyChart plots an anomaly's hourly actual amount against the expected
 * amount and the upper edge of the band, with a table alternative (the same
 * numbers, the anomaly's window marked) for keyboard and screen reader users.
 * Hours with no baseline have no expected value or band. Shared by the admin
 * drawer and the portal detail.
 */
const AnomalyChart = ({ series, metric, currency, windowStart, windowEnd, granularity }) => {
  const [view, setView] = useState("chart");
  const points = useMemo(() => series || [], [series]);
  // Theme colors, so the lines keep their contrast in dark mode.
  const { palette } = useTheme();
  const colors = { actual: palette.error.main, expected: palette.primary.main, band: palette.text.secondary };

  const data = useMemo(
    () => ({
      labels: points.map((p) => formatHour(p.hour)),
      datasets: [
        { label: "Actual", data: points.map((p) => p.actual), borderColor: colors.actual, backgroundColor: colors.actual, tension: 0.2 },
        { label: "Expected", data: points.map((p) => p.expected ?? null), borderColor: colors.expected, backgroundColor: colors.expected, tension: 0.2 },
        {
          label: "Upper edge of the expected range",
          data: points.map((p) => p.band_upper ?? null),
          borderColor: colors.band,
          backgroundColor: colors.band,
          borderDash: [6, 4],
          pointRadius: 0,
        },
      ],
    }),
    [points, colors.actual, colors.expected, colors.band]
  );
  const options = useMemo(
    () => ({
      responsive: true,
      maintainAspectRatio: false,
      spanGaps: false,
      interaction: { mode: "index", intersect: false },
      plugins: {
        legend: { position: "bottom" },
        tooltip: { callbacks: { label: (ctx) => `${ctx.dataset.label}: ${formatAmount(metric, currency, ctx.parsed.y)}` } },
      },
      scales: { y: { beginAtZero: true } },
    }),
    [metric, currency]
  );

  if (points.length === 0) {
    return (
      <Typography variant="body2" color="text.secondary">
        No hourly data for this window.
      </Typography>
    );
  }
  const windowLabel = granularity === "day" ? "the anomalous day" : "the anomalous hour";
  return (
    <Box>
      <ToggleButtonGroup
        size="small"
        exclusive
        value={view}
        onChange={(_, v) => v && setView(v)}
        aria-label="Show the hourly amounts as"
        sx={{ mb: 1 }}
      >
        <ToggleButton value="chart">Chart</ToggleButton>
        <ToggleButton value="table">Table</ToggleButton>
      </ToggleButtonGroup>
      {view === "chart" ? (
        <Box sx={{ height: 260 }} role="img" aria-label="Hourly actual and expected amounts; switch to the table for the values">
          <MemoizedLineChart data={data} options={options} />
        </Box>
      ) : (
        <Table size="small" aria-label="Hourly actual and expected amounts">
          <TableHead>
            <TableRow>
              <TableCell>Hour</TableCell>
              <TableCell align="right">Actual</TableCell>
              <TableCell align="right">Expected</TableCell>
              <TableCell align="right">Upper edge</TableCell>
              <TableCell>In {windowLabel}</TableCell>
            </TableRow>
          </TableHead>
          <TableBody>
            {points.map((p) => {
              const anomalous = inWindow(p.hour, windowStart, windowEnd);
              return (
                <TableRow key={p.hour} selected={anomalous}>
                  <TableCell>{formatHour(p.hour)}</TableCell>
                  <TableCell align="right">{formatAmount(metric, currency, p.actual)}</TableCell>
                  <TableCell align="right">{p.expected == null ? "—" : formatAmount(metric, currency, p.expected)}</TableCell>
                  <TableCell align="right">{p.band_upper == null ? "—" : formatAmount(metric, currency, p.band_upper)}</TableCell>
                  <TableCell>{anomalous ? "Yes" : ""}</TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      )}
    </Box>
  );
};

export default AnomalyChart;
