import React, { useEffect, useMemo, useState } from "react";
import { Link as RouterLink } from "react-router-dom";
import {
  Alert,
  Box,
  Chip,
  CircularProgress,
  Link,
  Table,
  TableBody,
  TableCell,
  TableContainer,
  TableHead,
  TableRow,
  Tooltip,
  Typography,
} from "@mui/material";
import apiClient from "../../utils/apiClient";
import Section from "../common/Section";
import DateRangePicker from "../common/DateRangePicker";
import usePercentile from "./usePercentile";
import { llmPerformanceParams } from "./PerformanceSection";
import { MetricValue, PercentileSelector, PerformanceEmpty, RetentionNotes } from "./PerformanceParts";
import {
  METRICS,
  NO_REQUESTS_TEXT,
  clampDateRange,
  dateDaysAgo,
  formatCount,
  formatRate,
  llmPerformancePath,
} from "./performanceFormat";

export const SHARE_TOOLTIP = "This target's share of the router's attempts in the period.";
export const TARGET_ERROR_TOOLTIP =
  "Share of the router's attempts to this target that ended with a provider error (status ≥ 400 or upstream timeout). Gateway refusals are not provider errors.";
export const TARGET_LATENCY_CAPTION =
  "Provider TTFT and end-to-end are the target's (model provider and model) over all its traffic, not only the router's. Requests counts that traffic too.";

// routerHasTraffic: any target received an attempt from the router.
export const routerHasTraffic = (targets) => (targets || []).some((t) => t.attempts > 0);

// TargetMetric is a target's {value, n} at the percentile; "–" when the
// target had no requests at all, so a configured but idle target does not
// read as "Not enough data".
const TargetMetric = ({ target, metric, kind, testId }) =>
  target.requests > 0 ? (
    <MetricValue metric={target[metric]} kind={kind} compact testId={testId} />
  ) : (
    <span data-testid={testId}>–</span>
  );

// RouterTargetPerformance is the "Target performance" section of a model
// router's details page (TAS-135 LP10): per pool target, its weight, its
// share of the router's traffic, the router's error rate to it, and the
// target's provider TTFT, end-to-end latency and requests at the selected
// percentile. Hidden in CE (the endpoint answers 402).
const RouterTargetPerformance = ({ routerId }) => {
  const [percentile, setPercentile] = usePercentile();
  const [startDate, setStartDate] = useState(() => dateDaysAgo(7));
  const [endDate, setEndDate] = useState(() => dateDaysAgo(0));
  // The response is kept with the request it answers (its key), so a
  // changed selection never shows the previous one's rows while it loads.
  const [loaded, setLoaded] = useState({ key: null, data: null, status: 0 });

  const retention = loaded.data?.window?.retention_days;
  const bounds = retention ? clampDateRange(startDate, endDate, retention) : null;
  const shownStart = bounds ? bounds.start : startDate;
  const shownEnd = bounds ? bounds.end : endDate;
  const path = `/model-routers/${routerId}/performance`;
  const params = useMemo(
    () => llmPerformanceParams({ startDate: shownStart, endDate: shownEnd, percentile }),
    [shownStart, shownEnd, percentile],
  );
  const key = `${path}?${JSON.stringify(params)}`;

  useEffect(() => {
    let live = true;
    apiClient
      .get(path, { params })
      .then((r) => live && setLoaded({ key, data: r.data?.data || null, status: 200 }))
      .catch((e) => live && setLoaded((prev) => ({ ...prev, key, status: e?.response?.status || -1 })));
    return () => {
      live = false;
    };
  }, [path, params, key]);

  // Router performance is Enterprise: CE answers 402, and the section is
  // left out.
  if (loaded.status === 402) return null;

  const fresh = loaded.key === key;
  const failed = fresh && loaded.status !== 200;
  const targets = fresh && !failed ? loaded.data?.targets || [] : [];
  const setStart = (v) => setStartDate(bounds && v && v < bounds.min ? bounds.min : v);
  const setEnd = (v) => setEndDate(bounds && v && v > bounds.max ? bounds.max : v);

  let body;
  if (!fresh) {
    body = (
      <Box display="flex" justifyContent="center" py={4}>
        <CircularProgress size={24} />
      </Box>
    );
  } else if (failed) {
    body = (
      <Alert severity={loaded.status === 403 ? "info" : "error"} data-testid="router-performance-error">
        {loaded.status === 403
          ? "Target performance needs read access to model providers."
          : "Target performance could not be loaded."}
      </Alert>
    );
  } else if (!routerHasTraffic(targets)) {
    body = <PerformanceEmpty text={NO_REQUESTS_TEXT} />;
  } else {
    body = (
      <>
        <TableContainer sx={{ overflowX: "auto" }}>
          <Table size="small" data-testid="router-targets-table">
            <TableHead>
              <TableRow>
                <TableCell>Model provider</TableCell>
                <TableCell>Model</TableCell>
                <TableCell>Pool</TableCell>
                <TableCell align="right">Weight</TableCell>
                <TableCell align="right">
                  <Tooltip title={SHARE_TOOLTIP}>
                    <span>Share of traffic</span>
                  </Tooltip>
                </TableCell>
                <TableCell align="right">
                  <Tooltip title={METRICS.provider_ttft.tooltip}>
                    <span>{`${METRICS.provider_ttft.short} (p${percentile})`}</span>
                  </Tooltip>
                </TableCell>
                <TableCell align="right">
                  <Tooltip title={METRICS.end_to_end.tooltip}>
                    <span>{`${METRICS.end_to_end.short} (p${percentile})`}</span>
                  </Tooltip>
                </TableCell>
                <TableCell align="right">
                  <Tooltip title={TARGET_ERROR_TOOLTIP}>
                    <span>{METRICS.error_rate.short}</span>
                  </Tooltip>
                </TableCell>
                <TableCell align="right">Requests</TableCell>
              </TableRow>
            </TableHead>
            <TableBody>
              {targets.map((t) => (
                <TableRow key={`${t.llm?.id}:${t.model}:${t.pool}`} data-testid="router-target-row">
                  <TableCell>
                    <Link component={RouterLink} to={llmPerformancePath(t.llm?.id)} underline="hover">
                      {t.llm?.name || `Model provider #${t.llm?.id}`}
                    </Link>
                    {!t.active && t.pool && (
                      <Chip label="Inactive" size="small" variant="outlined" sx={{ ml: 1, height: 20 }} />
                    )}
                  </TableCell>
                  <TableCell sx={{ fontFamily: "monospace" }}>{t.model || "–"}</TableCell>
                  <TableCell>
                    {t.pool || (
                      <Typography component="span" variant="body2" color="text.secondary">
                        Not in a pool
                      </Typography>
                    )}
                  </TableCell>
                  <TableCell align="right" data-testid="target-weight">
                    {t.pool ? t.weight : "–"}
                  </TableCell>
                  <TableCell align="right" data-testid="target-share">
                    {formatRate(t.share)}
                  </TableCell>
                  <TableCell align="right">
                    <TargetMetric target={t} metric="provider_ttft" kind="latency" testId="target-provider-ttft" />
                  </TableCell>
                  <TableCell align="right">
                    <TargetMetric target={t} metric="end_to_end" kind="latency" testId="target-end-to-end" />
                  </TableCell>
                  <TableCell align="right" data-testid="target-error-rate">
                    {formatRate(t.error_rate)}
                  </TableCell>
                  <TableCell align="right" data-testid="target-requests">
                    {formatCount(t.requests)}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </TableContainer>
        <Typography variant="caption" color="text.secondary" display="block" mt={1}>
          {TARGET_LATENCY_CAPTION}
        </Typography>
      </>
    );
  }

  return (
    <Section
      title="Target performance"
      description="How the router spread its traffic over its targets in the selected period, and how fast and reliable each target was."
      sx={{ mb: 0 }}
      data-testid="router-target-performance"
    >
      <Box display="flex" alignItems="flex-start" justifyContent="space-between" flexWrap="wrap" gap={2} mb={2}>
        <Box>
          <PercentileSelector value={percentile} onChange={setPercentile} />
          <RetentionNotes window={loaded.data?.window} startDate={shownStart} />
        </Box>
        <DateRangePicker
          startDate={shownStart}
          endDate={shownEnd}
          onStartDateChange={setStart}
          onEndDateChange={setEnd}
          minDate={bounds?.min}
          maxDate={bounds?.max}
        />
      </Box>
      {body}
    </Section>
  );
};

export default RouterTargetPerformance;
