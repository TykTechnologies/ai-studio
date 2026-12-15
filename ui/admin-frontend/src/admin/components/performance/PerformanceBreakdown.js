import React from "react";
import { Box, Link, Table, TableBody, TableCell, TableHead, TableRow, Tooltip, Typography } from "@mui/material";
import { useTheme } from "@mui/material/styles";
import { Link as RouterLink } from "react-router-dom";
import { MetricLabel, MetricValue, PerformanceEmpty } from "./PerformanceParts";
import { METRICS, NO_REQUESTS_TEXT, formatLatency, formatRate } from "./performanceFormat";

// SEGMENTS names the breakdown segments of the API, in bar order. A
// gateway segment with configurable: true links to the LLM's filter and
// plugin configuration.
export const SEGMENTS = {
  auth_plugins: { label: "Auth & plugins", configurable: true },
  request_filters: { label: "Request filters & guardrails", configurable: true },
  translate: { label: "Translate", configurable: false },
  provider: { label: "Provider", configurable: false },
  response_filter_hold: { label: "Response filter hold", configurable: true },
  other_gateway: { label: "Other gateway time", configurable: false },
};

export const BREAKDOWN_CAPTION =
  "Bar segments are averages, so they add up to the average end-to-end latency. The table shows each segment at the selected percentile.";

// segmentColor: provider time in the primary color, gateway segments in
// shades of the warning color, so gateway time stands out.
const segmentColor = (theme, seg, i) => {
  if (!seg.gateway) return theme.palette.primary.main;
  const shades = [theme.palette.warning.main, theme.palette.warning.dark, theme.palette.warning.light, theme.palette.grey[500]];
  return shades[i % shades.length];
};

// verdictText is the verdict line, e.g. "Gateway overhead: 120 ms (6%) at
// p95"; on average when the percentile is below the sample-size rule.
export const verdictText = (breakdown, percentile) => {
  const oh = breakdown?.gateway_overhead?.value;
  const e2e = breakdown?.end_to_end?.value;
  if (oh !== null && oh !== undefined && e2e) {
    return `Gateway overhead: ${formatLatency(oh)} (${Math.round((oh / e2e) * 100)}%) at p${percentile}`;
  }
  const avg = breakdown?.gateway_overhead_average;
  const avgE2E = breakdown?.average_end_to_end;
  if (avg !== null && avg !== undefined && avgE2E) {
    return `Gateway overhead: ${formatLatency(avg)} (${Math.round((avg / avgE2E) * 100)}%) on average`;
  }
  return null;
};

// PerformanceBreakdown is "Where the time goes": a stacked bar of segment
// averages, a table of each segment at the percentile and its share, and
// the verdict line. configPath is where gateway segments link (the LLM's
// filter and plugin configuration); none when the user cannot edit it.
const PerformanceBreakdown = ({ breakdown, percentile, configPath }) => {
  const theme = useTheme();
  const segments = (breakdown?.segments || []).filter((s) => SEGMENTS[s.segment]);
  const total = breakdown?.average_end_to_end;
  if (!segments.length || !total) {
    return <PerformanceEmpty text={NO_REQUESTS_TEXT} testId="breakdown-empty" />;
  }
  const verdict = verdictText(breakdown, percentile);
  const label = (s) => {
    const name = SEGMENTS[s.segment].label;
    if (s.gateway && SEGMENTS[s.segment].configurable && configPath) {
      return (
        <Link component={RouterLink} to={configPath} underline="hover" data-testid={`segment-link-${s.segment}`}>
          {name}
        </Link>
      );
    }
    return name;
  };
  return (
    <Box data-testid="performance-breakdown">
      {verdict && (
        <Typography variant="subtitle2" mb={1} data-testid="breakdown-verdict">
          {verdict}
        </Typography>
      )}
      <Box display="flex" height={24} borderRadius={1} overflow="hidden" data-testid="breakdown-bar" aria-label="Average time per segment">
        {segments.map((s, i) => {
          const avg = s.average || 0;
          if (avg <= 0) return null;
          return (
            <Tooltip key={s.segment} title={`${SEGMENTS[s.segment].label}: ${formatLatency(avg)} on average`}>
              <Box
                data-testid={`bar-${s.segment}`}
                data-gateway={s.gateway ? "true" : "false"}
                sx={{ width: `${(avg / total) * 100}%`, bgcolor: segmentColor(theme, s, i), minWidth: 2 }}
              />
            </Tooltip>
          );
        })}
      </Box>
      <Typography variant="caption" color="text.secondary" display="block" mt={0.5} data-testid="breakdown-caption">
        {BREAKDOWN_CAPTION} Average end-to-end: {formatLatency(total)}.
      </Typography>
      <Table size="small" sx={{ mt: 1 }} data-testid="breakdown-table">
        <TableHead>
          <TableRow>
            <TableCell>Segment</TableCell>
            <TableCell align="right">Average</TableCell>
            <TableCell align="right">p{percentile}</TableCell>
            <TableCell align="right">Share</TableCell>
          </TableRow>
        </TableHead>
        <TableBody>
          {segments.map((s, i) => (
            <TableRow key={s.segment} data-testid={`breakdown-row-${s.segment}`}>
              <TableCell>
                <Box display="flex" alignItems="center" gap={1}>
                  <Box width={10} height={10} borderRadius="2px" bgcolor={segmentColor(theme, s, i)} />
                  {label(s)}
                  {s.gateway && (
                    <Typography variant="caption" color="text.secondary">
                      gateway
                    </Typography>
                  )}
                </Box>
              </TableCell>
              <TableCell align="right">{formatLatency(s.average)}</TableCell>
              <TableCell align="right">
                <MetricValue metric={s.at_percentile} kind="latency" />
              </TableCell>
              <TableCell align="right">{formatRate(s.share)}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
      <Box mt={1}>
        <MetricLabel label={METRICS.gateway_overhead.label} tooltip={METRICS.gateway_overhead.tooltip} variant="caption" />
      </Box>
    </Box>
  );
};

export default PerformanceBreakdown;
