import React, { useEffect, useState } from "react";
import { Alert, Box, CircularProgress, Typography } from "@mui/material";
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
// breakdown segments link.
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
}) => {
  const [summary, setSummary] = useState(null);
  const [breakdown, setBreakdown] = useState(null);
  const [series, setSeries] = useState(null);
  const [metric, setMetric] = useState("ttft");
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(true);

  const base = `/llms/${llmId}/performance`;
  const params = llmPerformanceParams({ startDate, endDate, percentile, model });
  const key = JSON.stringify(params);

  useEffect(() => {
    let live = true;
    setLoading(true);
    setError("");
    Promise.all([apiClient.get(base, { params }), apiClient.get(`${base}/breakdown`, { params })])
      .then(([s, b]) => {
        if (!live) return;
        setSummary(s.data?.data || null);
        setBreakdown(b.data?.data || null);
      })
      .catch((e) => {
        if (!live) return;
        setError(e?.response?.data?.errors?.[0]?.detail || "Performance data could not be loaded.");
      })
      .finally(() => live && setLoading(false));
    return () => {
      live = false;
    };
  }, [base, key]); // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    let live = true;
    apiClient
      .get(`${base}/series`, { params: { ...params, metric } })
      .then((r) => live && setSeries(r.data?.data || null))
      .catch(() => live && setSeries(null));
    return () => {
      live = false;
    };
  }, [base, key, metric]); // eslint-disable-line react-hooks/exhaustive-deps

  // A window with attempts but no requests (every attempt failed) has
  // nothing to plot but its error rate.
  const outage = summary?.current && !summary.current.requests && summary.current.attempts > 0;
  useEffect(() => {
    if (outage) setMetric("error_rate");
  }, [outage]);

  const retention = summary?.window?.retention_days;
  const bounds = retention ? clampDateRange(startDate, endDate, retention) : null;
  const setStart = (v) => onStartDateChange(bounds && v && v < bounds.min ? bounds.min : v);
  const setEnd = (v) => onEndDateChange(bounds && v && v > bounds.max ? bounds.max : v);

  return (
    <Box data-testid="performance-section">
      <Box display="flex" alignItems="flex-start" justifyContent="space-between" flexWrap="wrap" gap={2} mb={2}>
        <Box>
          <PercentileSelector value={percentile} onChange={onPercentileChange} />
          <RetentionNotes window={summary?.window} startDate={startDate} />
        </Box>
        <DateRangePicker
          startDate={startDate}
          endDate={endDate}
          onStartDateChange={setStart}
          onEndDateChange={setEnd}
          minDate={bounds?.min}
          maxDate={bounds?.max}
        />
      </Box>
      {error && <Alert severity="error">{error}</Alert>}
      {loading && !summary ? (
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
                  series={series}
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
                <PerformanceBreakdown breakdown={breakdown} percentile={percentile} configPath={configPath} />
              </>
            )}
          </>
        )
      )}
    </Box>
  );
};

export default PerformanceSection;
