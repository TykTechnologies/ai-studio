import React, { useEffect, useMemo, useState } from "react";
import {
  Alert,
  Box,
  Chip,
  CircularProgress,
  Link,
  Table,
  TableBody,
  TableContainer,
  TableHead,
  TableRow,
  Tooltip,
  Typography,
} from "@mui/material";
import { useNavigate } from "react-router-dom";
import apiClient from "../../utils/apiClient";
import { StyledTableCell, StyledTableHeaderCell, StyledTableRow } from "../../styles/sharedStyles";
import { getVendorName } from "../../utils/vendorLogos";
import { MetricLabel, MetricValue, PerformanceEmpty } from "./PerformanceParts";
import { llmPerformanceParams } from "./PerformanceSection";
import { METRICS, NO_REQUESTS_TEXT, formatCount, formatRate, tooltipFor } from "./performanceFormat";

// COLUMNS are the compared values of a provider row. Provider TTFT (not
// TTFT) is compared, so one LLM's request filters or plugins don't skew the
// comparison. value reads the number the best value is picked on. A column
// with heldFaster can read faster than the provider was when response
// filters held the stream: the gateway takes the whole hold out of the
// provider's time, also where the provider was still working meanwhile.
const COLUMNS = [
  { key: "provider_ttft", kind: "latency", value: (r) => r.metrics?.provider_ttft?.value, heldFaster: true },
  { key: "output_speed", kind: "speed", value: (r) => r.metrics?.output_speed?.value, heldFaster: true },
  { key: "end_to_end", kind: "latency", value: (r) => r.metrics?.end_to_end?.value },
  { key: "error_rate", kind: "rate", value: (r) => (r.attempts > 0 ? r.error_rate : null) },
];

const isNum = (v) => typeof v === "number" && Number.isFinite(v);

// bestValues is the best value of each column (lowest, or highest where
// higher is better). A column is marked only when at least two providers
// have a value in it: a single value is not a comparison.
export const bestValues = (rows) => {
  const best = {};
  COLUMNS.forEach((col) => {
    const values = (rows || []).map(col.value).filter(isNum);
    if (values.length < 2) return;
    best[col.key] = METRICS[col.key].better === "higher" ? Math.max(...values) : Math.min(...values);
  });
  return best;
};

export const modelDetailsPath = (llmId, model) => `/admin/llms/${llmId}/models?model=${encodeURIComponent(model)}`;

const bestLabel = (key) => (key === "error_rate" ? "Lowest" : "Fastest");

// HELD_NOTE explains the mark on a best value of a provider with response
// filter time in the range. That time also counts the end-of-stream and
// buffered checks, which are never taken out, so the note says "may".
export const HELD_NOTE =
  "This provider's response filters ran in this range and may have held its streams. A hold is taken out of provider TTFT and output speed, including any time the provider was still working, so these may read faster than the provider was.";

// hadResponseHolds: a breakdown (GET /llms/{id}/performance/breakdown) with
// any response filter time.
export const hadResponseHolds = (breakdown) =>
  (breakdown?.segments || []).some((s) => s.segment === "response_filter_hold" && s.average > 0);

// ModelComparison is the "Same model, other providers" table: every LLM the
// caller can read that served model in the range (GET
// /performance/model-comparison; the API leaves out LLMs the caller can't
// read), with the current LLM highlighted, the best value of each column
// marked and each row linking to that provider's model page. percentile is
// the page's selector.
const ModelComparison = ({ model, currentLlmId, startDate, endDate, percentile }) => {
  const navigate = useNavigate();
  // The response is kept with the request it answers (its key), so a
  // changed model, range or percentile never shows the previous one's rows.
  const [loaded, setLoaded] = useState({ key: null, data: null, error: "" });
  const params = useMemo(
    () => llmPerformanceParams({ model, startDate, endDate, percentile }),
    [model, startDate, endDate, percentile],
  );
  const key = JSON.stringify(params);

  useEffect(() => {
    let live = true;
    apiClient
      .get("/performance/model-comparison", { params })
      .then((r) => live && setLoaded({ key, data: r.data?.data || null, error: "" }))
      .catch((e) => {
        if (!live) return;
        const error = e?.response?.data?.errors?.[0]?.detail || "The provider comparison could not be loaded.";
        setLoaded({ key, data: null, error });
      });
    return () => {
      live = false;
    };
  }, [params, key]);

  const fresh = loaded.key === key;
  const data = fresh ? loaded.data : null;
  const error = fresh ? loaded.error : "";
  const rows = useMemo(() => data?.llms || [], [data]);
  const best = useMemo(() => bestValues(rows), [rows]);

  // held is the providers whose response filters held their streams in the
  // range, from each row's breakdown, kept with the request it answers. A
  // breakdown that fails to load marks nothing.
  const [held, setHeld] = useState({ key: null, ids: new Set() });
  useEffect(() => {
    if (!fresh || rows.length === 0) return undefined;
    let live = true;
    Promise.all(
      rows.map((row) =>
        apiClient
          .get(`/llms/${row.llm.id}/performance/breakdown`, { params })
          .then((r) => (hadResponseHolds(r.data?.data) ? String(row.llm.id) : null))
          .catch(() => null),
      ),
    ).then((ids) => live && setHeld({ key, ids: new Set(ids.filter(Boolean)) }));
    return () => {
      live = false;
    };
  }, [fresh, rows, params, key]);
  const heldIds = held.key === key ? held.ids : null;

  if (!fresh) {
    return (
      <Box display="flex" justifyContent="center" py={4}>
        <CircularProgress size={24} />
      </Box>
    );
  }
  if (error) return <Alert severity="error">{error}</Alert>;
  if (rows.length === 0) return <PerformanceEmpty text={NO_REQUESTS_TEXT} testId="model-comparison-empty" />;

  const header = (key) => (
    <StyledTableHeaderCell align="right" key={key}>
      <MetricLabel
        label={key === "error_rate" ? METRICS[key].short : `${METRICS[key].short} (p${percentile})`}
        tooltip={tooltipFor(key, data?.window)}
      />
    </StyledTableHeaderCell>
  );

  const cell = (row, col) => {
    const v = col.value(row);
    const isBest = isNum(v) && best[col.key] === v;
    const heldBest = isBest && col.heldFaster && heldIds?.has(String(row.llm.id));
    const content =
      col.key === "error_rate" ? (
        <Tooltip title={`n = ${formatCount(row.attempts)} attempts`}>
          <span>{formatRate(row.attempts > 0 ? row.error_rate : null)}</span>
        </Tooltip>
      ) : (
        <MetricValue metric={row.metrics?.[col.key]} kind={col.kind} compact />
      );
    return (
      <StyledTableCell align="right" key={col.key} data-testid={`comparison-${col.key}`} data-best={isBest || undefined}>
        <Box display="inline-flex" alignItems="center" gap={0.5} sx={isBest ? { fontWeight: 600 } : undefined}>
          {content}
          {isBest && !heldBest && (
            <Chip
              label={bestLabel(col.key)}
              size="small"
              color="success"
              variant="outlined"
              sx={{ height: 18, fontSize: "0.65rem" }}
              data-testid={`best-${col.key}`}
            />
          )}
          {heldBest && (
            <Tooltip title={HELD_NOTE}>
              <Chip
                label={`${bestLabel(col.key)}*`}
                size="small"
                color="warning"
                variant="outlined"
                sx={{ height: 18, fontSize: "0.65rem" }}
                data-testid={`best-${col.key}`}
                data-held
              />
            </Tooltip>
          )}
        </Box>
      </StyledTableCell>
    );
  };

  return (
    <TableContainer sx={{ overflowX: "auto" }}>
      <Table size="small" data-testid="model-comparison-table">
        <TableHead>
          <TableRow>
            <StyledTableHeaderCell>Provider</StyledTableHeaderCell>
            {COLUMNS.map((col) => header(col.key))}
            <StyledTableHeaderCell align="right">Requests</StyledTableHeaderCell>
          </TableRow>
        </TableHead>
        <TableBody>
          {rows.map((row) => {
            const current = String(row.llm.id) === String(currentLlmId);
            const vendor = getVendorName(row.llm.vendor) || row.llm.vendor;
            return (
              <StyledTableRow
                key={row.llm.id}
                selected={current}
                sx={current ? { "&&": { backgroundColor: "action.selected" } } : undefined}
                data-testid="model-comparison-row"
                data-current={current || undefined}
              >
                <StyledTableCell>
                  <Link
                    component="button"
                    variant="body2"
                    underline="hover"
                    sx={{ textAlign: "left", fontWeight: current ? 600 : undefined }}
                    onClick={() => navigate(modelDetailsPath(row.llm.id, model))}
                  >
                    {row.llm.name}
                  </Link>
                  {current && (
                    <Chip label="This provider" size="small" sx={{ ml: 1, height: 18, fontSize: "0.65rem" }} />
                  )}
                  {vendor && <div style={{ fontSize: "0.85em", color: "gray" }}>{vendor}</div>}
                </StyledTableCell>
                {COLUMNS.map((col) => cell(row, col))}
                <StyledTableCell align="right">{formatCount(row.requests)}</StyledTableCell>
              </StyledTableRow>
            );
          })}
        </TableBody>
      </Table>
      <Typography variant="caption" color="text.secondary" display="block" mt={1}>
        Provider TTFT is compared, not TTFT, so one provider's request filters and plugins don't skew the comparison.
        Response filters that hold a stream can make provider TTFT and output speed read faster than the provider was:
        a best value marked * is a provider whose response filters ran in this period. Only providers you can see are
        listed.
      </Typography>
    </TableContainer>
  );
};

export default ModelComparison;
