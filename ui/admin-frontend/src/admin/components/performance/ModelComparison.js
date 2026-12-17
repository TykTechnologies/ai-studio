import React, { useEffect, useMemo, useRef, useState } from "react";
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
// UNCHECKED_NOTE is the mark's note when that could not be checked.
export const HELD_NOTE =
  "This provider's response filters ran in this range and may have held its streams. A hold is taken out of provider TTFT and output speed, including any time the provider was still working, so these may read faster than the provider was.";
export const UNCHECKED_NOTE =
  "Whether this provider's response filters held its streams could not be checked. A hold is taken out of provider TTFT and output speed, including any time the provider was still working, so these may read faster than the provider was.";

// heldCheckIds is the providers whose response filter time decides a mark:
// those with a best value in a column that holds can make read faster.
export const heldCheckIds = (rows, best) =>
  [
    ...new Set(
      (rows || [])
        .filter((r) => COLUMNS.some((col) => col.heldFaster && isNum(col.value(r)) && best[col.key] === col.value(r)))
        .map((r) => String(r.llm.id)),
    ),
  ].sort();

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

  // held says, for each provider with a best provider TTFT or output speed
  // (at most two), whether its response filters ran in the range: true,
  // false, or "unchecked" when its breakdown failed. It is read from that
  // provider's breakdown, which does not depend on the percentile, and kept
  // with the request it answers (holdKey). A changed selection cancels the
  // requests; a check already made (checked) is not made again, so a
  // percentile change refetches nothing unless the best providers change.
  const checkIdsKey = heldCheckIds(rows, best).join(",");
  const holdParams = useMemo(() => llmPerformanceParams({ model, startDate, endDate }), [model, startDate, endDate]);
  const holdKey = JSON.stringify([holdParams, checkIdsKey]);
  const [held, setHeld] = useState({ key: null, byId: {} });
  const checked = useRef(null);
  useEffect(() => {
    if (checkIdsKey === "" || checked.current === holdKey) return undefined;
    const abort = new AbortController();
    Promise.all(
      checkIdsKey.split(",").map((id) =>
        apiClient
          .get(`/llms/${id}/performance/breakdown`, { params: holdParams, signal: abort.signal })
          .then((r) => [id, hadResponseHolds(r.data?.data)])
          .catch(() => [id, "unchecked"]),
      ),
    ).then((pairs) => {
      if (abort.signal.aborted) return;
      checked.current = holdKey;
      setHeld({ key: holdKey, byId: Object.fromEntries(pairs) });
    });
    return () => abort.abort();
  }, [checkIdsKey, holdParams, holdKey]);
  // heldOf is a provider's check result, undefined while it is running.
  const heldOf = (id) => (held.key === holdKey ? held.byId[String(id)] : undefined);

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
    // A best value holds can make read faster is marked only once its
    // provider's check is in: never a plain "Fastest" that turns into a
    // qualified one.
    const check = isBest && col.heldFaster ? heldOf(row.llm.id) : false;
    const heldBest = check === true || check === "unchecked";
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
          {isBest && check === false && (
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
            <Tooltip title={check === true ? HELD_NOTE : UNCHECKED_NOTE}>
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
        a best value marked * is a provider whose response filters ran in this period, or could not be checked. Only
        providers you can see are listed.
      </Typography>
    </TableContainer>
  );
};

export default ModelComparison;
