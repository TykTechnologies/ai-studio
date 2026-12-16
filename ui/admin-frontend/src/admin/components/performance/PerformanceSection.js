import React, { useEffect, useMemo, useState } from "react";
import { Alert, Box, Button, CircularProgress, Typography } from "@mui/material";
import apiClient from "../../utils/apiClient";
import DateRangePicker from "../common/DateRangePicker";
import PerformanceCards from "./PerformanceCards";
import PerformanceTrend from "./PerformanceTrend";
import PerformanceBreakdown from "./PerformanceBreakdown";
import { PercentileSelector, RetentionNotes } from "./PerformanceParts";
import { clampDateRange, hasTraffic } from "./performanceFormat";

// llmPerformanceParams are the query parameters of the LLM performance
// endpoints.
export const llmPerformanceParams = ({ startDate, endDate, percentile, model, ...rest }) => {
  const params = { start_date: startDate, end_date: endDate, percentile, ...rest };
  if (model !== undefined && model !== null) params.model = model;
  return params;
};

// PerformanceSection is an LLM's performance (optionally one of its
// models): percentile selector, a date range picker capped at retention
// (sharing the page's range), the headline cards, the trend chart and the
// breakdown. percentile and onPercentileChange are the page's, so other
// tables on the page follow the selector; configPath is where gateway
// breakdown segments link. onViewSlowest, when given (users who can read
// proxy logs), adds "View slowest requests": it is called with the shown
// range, and the page opens its Proxy Logs on it, slowest first.
const PerformanceSection = ({
  llmId,
  model,
  startDate,
  endDate,
  onStartDateChange,
  onEndDateChange,
  percentile,
  onPercentileChange,
  configPath,
  onViewSlowest,
}) => {
  // Each response is kept with the request it answers (its key), so a
  // changed selection never shows the previous one's data while it loads.
  const [loaded, setLoaded] = useState({ key: null, summary: null, breakdown: null, error: "" });
  const [loadedSeries, setLoadedSeries] = useState({ key: null, series: null, error: false });
  const [metric, setMetric] = useState("ttft");

  const base = `/llms/${llmId}/performance`;
  // Retention is known after the first response: the range is then
  // clamped to it, in the picker and in the requests.
  const retention = loaded.summary?.window?.retention_days;
  const bounds = retention ? clampDateRange(startDate, endDate, retention) : null;
  const shownStart = bounds ? bounds.start : startDate;
  const shownEnd = bounds ? bounds.end : endDate;
  const params = useMemo(
    () => llmPerformanceParams({ startDate: shownStart, endDate: shownEnd, percentile, model }),
    [shownStart, shownEnd, percentile, model],
  );
  const key = `${base}?${JSON.stringify(params)}`;
  const seriesKey = `${key}&${metric}`;

  useEffect(() => {
    let live = true;
    Promise.all([apiClient.get(base, { params }), apiClient.get(`${base}/breakdown`, { params })])
      .then(([s, b]) => {
        if (live) setLoaded({ key, summary: s.data?.data || null, breakdown: b.data?.data || null, error: "" });
      })
      .catch((e) => {
        if (!live) return;
        const error = e?.response?.data?.errors?.[0]?.detail || "Performance data could not be loaded.";
        setLoaded((prev) => ({ ...prev, key, breakdown: null, error }));
      });
    return () => {
      live = false;
    };
  }, [base, params, key]);

  useEffect(() => {
    let live = true;
    apiClient
      .get(`${base}/series`, { params: { ...params, metric } })
      .then((r) => live && setLoadedSeries({ key: seriesKey, series: r.data?.data || null, error: false }))
      .catch(() => live && setLoadedSeries({ key: seriesKey, series: null, error: true }));
    return () => {
      live = false;
    };
  }, [base, params, metric, seriesKey]);

  const fresh = loaded.key === key;
  const summary = fresh && !loaded.error ? loaded.summary : null;
  const breakdown = fresh ? loaded.breakdown : null;
  const error = fresh ? loaded.error : "";
  const seriesFresh = loadedSeries.key === seriesKey;

  // A window with attempts but no requests (every attempt failed) has
  // nothing to plot but its error rate.
  const outage = summary?.current && !summary.current.requests && summary.current.attempts > 0;
  useEffect(() => {
    if (outage) setMetric("error_rate");
  }, [outage]);
  const setStart = (v) => onStartDateChange(bounds && v && v < bounds.min ? bounds.min : v);
  const setEnd = (v) => onEndDateChange(bounds && v && v > bounds.max ? bounds.max : v);

  return (
    <Box data-testid="performance-section">
      <Box display="flex" alignItems="flex-start" justifyContent="space-between" flexWrap="wrap" gap={2} mb={2}>
        <Box>
          <PercentileSelector value={percentile} onChange={onPercentileChange} />
          <RetentionNotes window={loaded.summary?.window} startDate={shownStart} />
          {onViewSlowest && hasTraffic(summary?.current) && (
            <Button
              size="small"
              sx={{ mt: 1, px: 0, textTransform: "none" }}
              onClick={() => onViewSlowest({ startDate: shownStart, endDate: shownEnd })}
              data-testid="view-slowest-requests"
            >
              View slowest requests
            </Button>
          )}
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
      {error && <Alert severity="error">{error}</Alert>}
      {!fresh ? (
        <Box display="flex" justifyContent="center" py={4}>
          <CircularProgress size={24} />
        </Box>
      ) : (
        !error && (
          <>
            <PerformanceCards summary={summary} />
            {hasTraffic(summary?.current) && (
              <>
                <Typography variant="subtitle1" mt={3} mb={1}>
                  Trend
                </Typography>
                <PerformanceTrend
                  series={seriesFresh ? loadedSeries.series : null}
                  loading={!seriesFresh}
                  failed={seriesFresh && loadedSeries.error}
                  metric={metric}
                  onMetricChange={setMetric}
                  percentile={percentile}
                  requests={summary.current.requests}
                  attempts={summary.current.attempts}
                  streamingRequests={summary.current.streaming_requests}
                />
                <Typography variant="subtitle1" mt={3} mb={1}>
                  Where the time goes
                </Typography>
                <PerformanceBreakdown
                  breakdown={breakdown}
                  percentile={percentile}
                  configPath={configPath}
                  requests={summary.current.requests}
                />
              </>
            )}
          </>
        )
      )}
    </Box>
  );
};

export default PerformanceSection;
