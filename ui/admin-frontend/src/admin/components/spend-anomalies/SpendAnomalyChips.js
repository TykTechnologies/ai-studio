import React from "react";
import { Chip } from "@mui/material";
import { SEVERITY_LABELS, STATUS_LABELS, label } from "./format";

// Severity and status chips for spend anomalies, shared by the admin page and
// the portal view. Filled MUI palette colors keep the text contrast at AA.

const SEVERITY_COLORS = { critical: "error", high: "warning", medium: "info" };
const STATUS_COLORS = { open: "error", acknowledged: "warning", expected: "default", resolved: "success" };

export const SeverityChip = ({ severity }) => (
  <Chip size="small" color={SEVERITY_COLORS[severity] || "default"} label={label(SEVERITY_LABELS, severity)} />
);

export const StatusChip = ({ status }) => (
  <Chip
    size="small"
    variant={status === "resolved" || status === "expected" ? "outlined" : "filled"}
    color={STATUS_COLORS[status] || "default"}
    label={label(STATUS_LABELS, status)}
  />
);
