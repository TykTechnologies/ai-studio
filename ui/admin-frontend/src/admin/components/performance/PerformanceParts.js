import React from "react";
import { Box, Chip, ToggleButton, ToggleButtonGroup, Tooltip, Typography } from "@mui/material";
import InfoOutlinedIcon from "@mui/icons-material/InfoOutlined";
import {
  PERCENTILES,
  formatCount,
  formatMetric,
  notEnoughDataText,
  previousChange,
  recordedFromText,
  retentionNoteText,
} from "./performanceFormat";

// PercentileSelector picks p50/p90/p95/p99.
export const PercentileSelector = ({ value, onChange, size = "small" }) => (
  <ToggleButtonGroup
    exclusive
    size={size}
    value={value}
    onChange={(_, v) => v != null && onChange(v)}
    aria-label="Percentile"
    data-testid="percentile-selector"
    sx={{ "& .MuiToggleButton-root": { textTransform: "none", px: 1.5 } }}
  >
    {PERCENTILES.map((p) => (
      <ToggleButton key={p} value={p} aria-label={`p${p}`}>
        p{p}
      </ToggleButton>
    ))}
  </ToggleButtonGroup>
);

// MetricLabel is a metric's label with its definition on hover.
export const MetricLabel = ({ label, tooltip, variant = "body2", ...rest }) => (
  <Box component="span" sx={{ display: "inline-flex", alignItems: "center", gap: 0.5 }} {...rest}>
    <Typography component="span" variant={variant} color="text.secondary">
      {label}
    </Typography>
    {tooltip && (
      <Tooltip title={tooltip}>
        <InfoOutlinedIcon sx={{ fontSize: 14, color: "text.secondary" }} aria-label={`About ${label}`} />
      </Tooltip>
    )}
  </Box>
);

// MetricValue shows a {value, n} at a percentile: the formatted value
// with n on hover, or "Not enough data (n = …)" when the value is null
// below the sample-size rule. It never shows a zero-looking value. compact
// (table cells) says "Not enough data" with n on hover.
export const MetricValue = ({ metric, kind, variant = "body2", testId, compact = false }) => {
  const n = metric?.n ?? 0;
  const v = metric?.value;
  if ((v === null || v === undefined) && compact) {
    return (
      <Tooltip title={`n = ${formatCount(n)}`}>
        <Typography component="span" variant="body2" color="text.secondary" data-testid={testId}>
          Not enough data
        </Typography>
      </Tooltip>
    );
  }
  if (v === null || v === undefined) {
    return (
      <Typography component="span" variant="body2" color="text.secondary" data-testid={testId}>
        {notEnoughDataText(n)}
      </Typography>
    );
  }
  return (
    <Tooltip title={`n = ${formatCount(n)}`}>
      <Typography component="span" variant={variant} data-testid={testId}>
        {formatMetric(kind, v)}
      </Typography>
    </Tooltip>
  );
};

// PreviousChange is the change from the previous period ("▲ 18%"): red
// when worse, green when better; nothing without a previous value.
export const PreviousChange = ({ current, previous, better, testId }) => {
  const change = previousChange(current, previous, better);
  if (!change) return null;
  const color = change.tone === "worse" ? "error.main" : change.tone === "better" ? "success.main" : "text.secondary";
  return (
    <Tooltip title="Change from the previous period of the same length">
      <Typography component="span" variant="caption" sx={{ color, ml: 1 }} data-testid={testId} data-tone={change.tone}>
        {change.text}
      </Typography>
    </Tooltip>
  );
};

// PerformanceEmpty is an empty state: a message, no chart or zero axes.
export const PerformanceEmpty = ({ text, testId = "performance-empty" }) => (
  <Box py={4} display="flex" justifyContent="center" data-testid={testId}>
    <Typography variant="body1" color="text.secondary">
      {text}
    </Typography>
  </Box>
);

// StreamingOnlyChip marks a streaming-only metric.
export const StreamingOnlyChip = ({ text }) => (
  <Chip label={text} size="small" variant="outlined" sx={{ height: 20, fontSize: "0.7rem" }} />
);

// RetentionNotes are the window notes: how long data is kept, and when
// the range starts before TTFT and output speed were recorded.
export const RetentionNotes = ({ window: w, startDate }) => {
  if (!w) return null;
  const recordedFrom = w.timings_recorded_from;
  const showRecorded = recordedFrom && startDate && startDate < recordedFrom.split("T")[0];
  return (
    <Box data-testid="performance-notes">
      {w.retention_days > 0 && (
        <Typography variant="caption" color="text.secondary" display="block" data-testid="retention-note">
          {retentionNoteText(w.retention_days)}
        </Typography>
      )}
      {showRecorded && (
        <Typography variant="caption" color="text.secondary" display="block" data-testid="recorded-from-note">
          {recordedFromText(recordedFrom)}
        </Typography>
      )}
    </Box>
  );
};
