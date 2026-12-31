import { formatBytes } from "../agent-tracing/spanModel";
import { formatTokens } from "../agent-tracing/sessionFilters";
import { formatMoney } from "./format";

const about = (t) => (t.tokens_estimated ? "~" : "");
const money = (t, field) => (t.costs.length ? about(t) + t.costs.map((c) => formatMoney(c[field], c.currency)).join(" + ") : "–");

/** What a tool result cost in context, as columns: for the Tool calls tab and for a step of a trace. */
export const TOOL_CALL_FIGURES = [
  { field: "bytes", headerName: "Result", align: "right", renderCell: (t) => formatBytes(t.bytes) },
  { field: "tokens", headerName: "Tokens", align: "right", renderCell: (t) => about(t) + formatTokens(t.tokens) },
  {
    field: "first_cost",
    headerName: "First cost",
    align: "right",
    // Without the call that first sent it, that cost is not known.
    renderCell: (t) => (t.call_id === null ? "Not known" : money(t, "first_cost")),
  },
  {
    field: "carried_calls",
    headerName: "Sent again",
    align: "right",
    renderCell: (t) => (t.carried_calls ? `${formatTokens(t.carried_calls)} ${t.carried_calls === 1 ? "call" : "calls"}` : "–"),
  },
  {
    field: "carried_cost",
    headerName: "Cost of that",
    align: "right",
    renderCell: (t) => (t.carried_calls ? money(t, "carried_cost") : "–"),
  },
];
