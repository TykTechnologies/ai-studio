import React from "react";
import { Chip } from "@mui/material";
import { SEVERITY_LABELS, STATUS_LABELS, label } from "./format";

// Severity and status chips for spend anomalies, shared by the admin page and
// the portal view. Filled MUI palette colors keep the text contrast at AA,
// except warning: MUI puts white text on it (3.11:1 on the light theme's
// #ed6c02), so warning chips use dark text, which passes in light and dark.

const SEVERITY_COLORS = { critical: "error", high: "warning", medium: "info" };
const STATUS_COLORS = { open: "error", acknowledged: "warning", expected: "default", resolved: "success" };

const textSx = (color, variant = "filled") =>
  color === "warning" && variant === "filled" ? { color: (theme) => theme.palette.grey[900] } : undefined;

export const SeverityChip = ({ severity }) => {
  const color = SEVERITY_COLORS[severity] || "default";
  return <Chip size="small" color={color} sx={textSx(color)} label={label(SEVERITY_LABELS, severity)} />;
};

export const StatusChip = ({ status }) => {
  const color = STATUS_COLORS[status] || "default";
  const variant = status === "resolved" || status === "expected" ? "outlined" : "filled";
  return <Chip size="small" variant={variant} color={color} sx={textSx(color, variant)} label={label(STATUS_LABELS, status)} />;
};
