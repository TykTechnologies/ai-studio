import React, { useEffect, useMemo, useState } from "react";
import { Link as RouterLink } from "react-router-dom";
import {
  Box,
  Button,
  Chip,
  CircularProgress,
  Link,
  Table,
  TableBody,
  TableCell,
  TableContainer,
  TableHead,
  TableRow,
  TableSortLabel,
  Tooltip,
  Typography,
} from "@mui/material";
import apiClient from "../../utils/apiClient";
import { nextSortConfig, sortUsageRows } from "../../utils/modelUsage";
import usePercentile from "./usePercentile";
import { llmPerformanceParams } from "./PerformanceSection";
import { MetricValue, PercentileSelector, PerformanceEmpty, RetentionNotes } from "./PerformanceParts";
import { METRICS, NO_REQUESTS_TEXT, formatCount, formatRate, llmPerformancePath } from "./performanceFormat";

// TOP_ROWS is how many providers the panel shows before "Show all".
export const TOP_ROWS = 10;

// SORT_COLUMNS are the sortable columns and their sort types: metric
// values may be null (not enough data) and sort last.
export const SORT_COLUMNS = {
  requests: "number",
  providerTtft: "metric",
  outputSpeed: "metric",
  endToEnd: "metric",
  errorRate: "metric",
};
export const DEFAULT_SORT = { field: "requests", direction: "desc" };

// performanceRows flattens /performance/llms rows for sorting; llmId (the
// Dashboard's llm_id deep link) keeps only that provider.
export const performanceRows = (llms, llmId) =>
  (llms || [])
    .filter((r) => !llmId || String(r.llm?.id) === String(llmId))
    .map((r) => ({
      id: r.llm?.id,
      name: r.llm?.name || `Model provider #${r.llm?.id}`,
      vendor: r.llm?.vendor || "",
      requests: r.requests || 0,
      providerTtft: r.metrics?.provider_ttft?.value ?? null,
      outputSpeed: r.metrics?.output_speed?.value ?? null,
      endToEnd: r.metrics?.end_to_end?.value ?? null,
      errorRate: r.error_rate ?? null,
      stats: r,
    }));

// ModelPerformancePanel is the Dashboard's "Model performance" table
// (TAS-135 LP10): every model provider the user can read with traffic in
// the Dashboard's range, most requests first, sortable by provider TTFT
// (the TTFT comparable across providers), output speed, end-to-end and
// error rate at the selected percentile; the top 10 with "Show all". Rows
// open the provider's Performance section. Hidden for users who cannot
// read model providers (403): frame (the page's heading and box around the
// panel) is rendered only with the panel, so nothing of it is left then.
const ModelPerformancePanel = ({ startDate, endDate, llmId, onClearLlm, frame = (panel) => panel }) => {
  const [percentile, setPercentile] = usePercentile();
  const [sort, setSort] = useState(DEFAULT_SORT);
  const [showAll, setShowAll] = useState(false);
  const [loaded, setLoaded] = useState({ key: null, data: null, status: 0 });

  const params = useMemo(
    () => llmPerformanceParams({ startDate, endDate, percentile }),
    [startDate, endDate, percentile],
  );
  const key = JSON.stringify(params);

  useEffect(() => {
    let live = true;
    apiClient
      .get("/performance/llms", { params })
      .then((r) => live && setLoaded({ key, data: r.data?.data || null, status: 200 }))
      .catch((e) => live && setLoaded((prev) => ({ ...prev, key, status: e?.response?.status || -1 })));
    return () => {
      live = false;
    };
  }, [params, key]);

  const fresh = loaded.key === key;
  const rows = useMemo(
    () => sortUsageRows(performanceRows(fresh ? loaded.data?.llms : [], llmId), sort, SORT_COLUMNS),
    [fresh, loaded.data, llmId, sort],
  );

  // Without read on model providers there is nothing to show.
  if (loaded.status === 403 || loaded.status === 401) return null;

  const sortLabel = (field, label, tooltip) => (
    <TableCell align="right" sortDirection={sort.field === field ? sort.direction : false}>
      <Tooltip title={tooltip || ""} disableHoverListener={!tooltip}>
        <TableSortLabel
          active={sort.field === field}
          direction={sort.field === field ? sort.direction : "desc"}
          onClick={() => setSort((s) => nextSortConfig(s, field, SORT_COLUMNS))}
          data-testid={`sort-${field}`}
        >
          {label}
        </TableSortLabel>
      </Tooltip>
    </TableCell>
  );

  let body;
  if (!fresh) {
    body = (
      <Box display="flex" justifyContent="center" py={4}>
        <CircularProgress size={24} />
      </Box>
    );
  } else if (loaded.status !== 200) {
    body = (
      <Typography color="error" data-testid="model-performance-error">
        Model performance could not be loaded.
      </Typography>
    );
  } else if (rows.length === 0) {
    body = <PerformanceEmpty text={NO_REQUESTS_TEXT} />;
  } else {
    const shown = showAll ? rows : rows.slice(0, TOP_ROWS);
    body = (
      <>
        <TableContainer sx={{ overflowX: "auto" }}>
          <Table size="small" data-testid="model-performance-table">
            <TableHead>
              <TableRow>
                <TableCell>Model provider</TableCell>
                <TableCell>Vendor</TableCell>
                {sortLabel("requests", "Requests")}
                {sortLabel("providerTtft", `${METRICS.provider_ttft.short} (p${percentile})`, METRICS.provider_ttft.tooltip)}
                {sortLabel("outputSpeed", `${METRICS.output_speed.short} (p${percentile})`, METRICS.output_speed.tooltip)}
                {sortLabel("endToEnd", `${METRICS.end_to_end.short} (p${percentile})`, METRICS.end_to_end.tooltip)}
                {sortLabel("errorRate", METRICS.error_rate.short, METRICS.error_rate.tooltip)}
              </TableRow>
            </TableHead>
            <TableBody>
              {shown.map((r) => (
                <TableRow key={r.id} data-testid="model-performance-row">
                  <TableCell>
                    <Link component={RouterLink} to={llmPerformancePath(r.id)} underline="hover">
                      {r.name}
                    </Link>
                  </TableCell>
                  <TableCell>{r.vendor && <Chip label={r.vendor} size="small" />}</TableCell>
                  <TableCell align="right" data-testid="row-requests">
                    {formatCount(r.requests)}
                  </TableCell>
                  <TableCell align="right">
                    <MetricValue metric={r.stats.metrics?.provider_ttft} kind="latency" compact testId="row-provider-ttft" />
                  </TableCell>
                  <TableCell align="right">
                    <MetricValue metric={r.stats.metrics?.output_speed} kind="speed" compact testId="row-output-speed" />
                  </TableCell>
                  <TableCell align="right">
                    <MetricValue metric={r.stats.metrics?.end_to_end} kind="latency" compact testId="row-end-to-end" />
                  </TableCell>
                  <TableCell align="right" data-testid="row-error-rate">
                    {formatRate(r.errorRate)}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </TableContainer>
        {rows.length > TOP_ROWS && (
          <Box display="flex" justifyContent="center" mt={1}>
            <Button size="small" onClick={() => setShowAll((v) => !v)} data-testid="model-performance-show-all">
              {showAll ? `Show top ${TOP_ROWS}` : `Show all (${rows.length})`}
            </Button>
          </Box>
        )}
      </>
    );
  }

  return frame(
    <Box data-testid="model-performance-panel">
      <Box display="flex" alignItems="flex-start" justifyContent="space-between" flexWrap="wrap" gap={2} mb={2}>
        <Box>
          <PercentileSelector value={percentile} onChange={setPercentile} />
          <RetentionNotes window={fresh ? loaded.data?.window : null} startDate={startDate} />
        </Box>
        {llmId && (
          <Chip size="small" label={`LLM #${llmId} only`} onDelete={onClearLlm} data-testid="model-performance-llm-scope" />
        )}
      </Box>
      {body}
    </Box>
  );
};

export default ModelPerformancePanel;
