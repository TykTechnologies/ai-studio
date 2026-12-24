import React from "react";
import { Link as RouterLink } from "react-router-dom";
import { Box, Link, Typography } from "@mui/material";
import DataTable from "../common/DataTable";
import { formatTokens } from "../agent-tracing/sessionFilters";
import { formatMoney, formatTime } from "./format";

const words = (key) => {
  const text = String(key).replace(/_/g, " ").trim();
  return text.charAt(0).toUpperCase() + text.slice(1);
};

/** The server's rules are fixed, but newer ones come with it: any name works. */
export const ruleName = words;

export const WASTE_TEXT =
  "The waste is an estimate. Different rules can find the same tokens, so what they found must not be added up.";

/** An insight without wasted tokens is a hint: it claims no waste, known or not. */
export const wastedTokens = (tokens) => (tokens ? `~${formatTokens(tokens)}` : "–");
export const wastedCost = (row, unknown) => {
  if (!row.wasted_tokens) return "–";
  return unknown ? "Not known" : `~${formatMoney(row.wasted_cost, row.currency)}`;
};

/** A call of a session, opened with what its context was made of. */
export const callPath = (sessionId, callId) => `/admin/coding-sessions/${sessionId}?call=${callId}`;

// Details whose values are the API's own words, not names from a session.
const FIXED = ["cause", "caused_by", "changed"];

const detailText = (key, value, currency) => {
  if (key === "cost" && currency) return formatMoney(value, currency);
  if (Array.isArray(value) && value.every((v) => typeof v === "string"))
    return value.map((v) => (FIXED.includes(key) ? v.replace(/_/g, " ") : v)).join(", ");
  if (FIXED.includes(key) && typeof value === "string") return value.replace(/_/g, " ");
  if (typeof value === "number") return value.toLocaleString();
  if (typeof value === "boolean") return value ? "yes" : "no";
  return typeof value === "string" ? value : JSON.stringify(value);
};

const Calls = ({ insight, sessionId }) => {
  const ids = insight.call_ids;
  return (
    <>
      {ids.map((id, i) => (
        <React.Fragment key={id}>
          {i > 0 && ", "}
          {sessionId ? (
            <Link component={RouterLink} to={callPath(sessionId, id)}>
              {id}
            </Link>
          ) : (
            id
          )}
        </React.Fragment>
      ))}
      <Typography variant="caption" color="text.secondary" component="div">
        {insight.calls > ids.length
          ? `The first ${ids.length} of ${insight.calls.toLocaleString()} calls`
          : `${insight.calls.toLocaleString()} ${insight.calls === 1 ? "call" : "calls"}`}
      </Typography>
    </>
  );
};

/** Insights of the API. sessionOf gives the ID of an insight's session; more are further columns, after the first. */
const InsightTable = ({ insights, sessionOf, more = [], ...props }) => {
  const columns = [
    {
      field: "rule",
      headerName: "Rule",
      renderCell: (i) => (
        <>
          {ruleName(i.rule)}
          <Typography variant="caption" color="text.secondary" component="div">
            Version {i.rule_version}
          </Typography>
        </>
      ),
    },
    ...more,
    {
      field: "details",
      headerName: "Details",
      sx: { overflowWrap: "anywhere" },
      renderCell: (i) => {
        const details = Object.entries(i.details || {}).filter(
          ([k, v]) => v !== null && v !== "" && !(Array.isArray(v) && v.length === 0) && !(k === "currency" && "cost" in i.details),
        );
        return details.length === 0
          ? "–"
          : details.map(([key, value]) => (
              <Box key={key}>
                {words(key)}: {detailText(key, value, i.details.currency)}
              </Box>
            ));
      },
    },
    { field: "calls", headerName: "Calls", renderCell: (i) => <Calls insight={i} sessionId={sessionOf(i)} /> },
    { field: "last_call_at", headerName: "Last call", renderCell: (i) => formatTime(i.last_call_at) },
    { field: "wasted_tokens", headerName: "Wasted tokens", align: "right", renderCell: (i) => wastedTokens(i.wasted_tokens) },
    {
      field: "wasted_cost",
      headerName: "Wasted cost",
      align: "right",
      renderCell: (i) => wastedCost(i, i.wasted_cost === null),
    },
  ];
  return <DataTable columns={columns} data={insights} {...props} />;
};

export default InsightTable;
