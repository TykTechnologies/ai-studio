import React, { useState } from "react";
import { Alert, Box, Button, FormControlLabel, Switch, Typography } from "@mui/material";

// TT-20027 is Tyk's ticket for the aggregator's identity forwarding.
export const AGGREGATOR_LIMITATION =
  "Known Tyk limitation (TT-20027): the aggregator does not pass the caller's identity on to the MCP servers behind it, and it does not run their token exchange. Call servers that need the caller's identity upstream directly.";

export const AGGREGATOR_MEMBERS_FIXED =
  "Removals apply immediately: a server this app's key no longer reaches leaves the aggregator. New servers join on the next save.";

export const AGGREGATOR_LIMITS =
  "Calls through the aggregator count separately from direct calls to a server. All servers in it share one limit, the strictest of theirs.";

/**
 * AppMCPAggregator is the opt-in Tyk MCP aggregator of an App on one
 * connection: one MCP endpoint for the App's servers there. It is shown
 * only when the connection's gateways run aggregators (Tyk 5.17+, the
 * mcp_aggregator capability), or when one exists and can be turned off.
 */
const AppMCPAggregator = ({ conn, busy, onSet }) => {
  const [result, setResult] = useState(null);
  const aggregator = conn.aggregator;
  if (!conn.aggregator_supported && !aggregator) return null;
  const id = conn.connection_id;

  const set = async (enabled) => {
    setResult(await onSet(id, enabled));
  };

  // The last save's answer, else what the App page's summary says.
  const { left_out: leftOut, warnings } = { left_out: [], warnings: [], ...(result || aggregator) };
  return (
    <Box sx={{ mt: 2, pt: 1, borderTop: 1, borderColor: "divider" }} data-testid={`aggregator-${id}`}>
      <FormControlLabel
        control={
          <Switch
            checked={!!aggregator}
            disabled={busy || (!aggregator && !conn.aggregator_supported)}
            onChange={(e) => set(e.target.checked)}
            inputProps={{ "data-testid": `aggregator-toggle-${id}` }}
          />
        }
        label="One MCP endpoint for this app's servers (aggregator)"
      />
      <Alert severity="warning" sx={{ my: 1 }} data-testid={`aggregator-limitation-${id}`}>
        {AGGREGATOR_LIMITATION}
      </Alert>
      <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }} data-testid={`aggregator-limits-${id}`}>
        {AGGREGATOR_LIMITS}
      </Typography>
      {aggregator && (
        <Box data-testid={`aggregator-details-${id}`}>
          <Typography variant="body2" sx={{ fontFamily: "monospace", wordBreak: "break-all" }}>
            {aggregator.endpoint_url || "The gateway URL has not been configured for this connection yet."}
          </Typography>
          <Typography variant="body2" color="text.secondary">
            Servers: {(aggregator.members || []).map((m) => `${m.name} (${m.alias})`).join(", ") || "none"}.
          </Typography>
          <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
            {AGGREGATOR_MEMBERS_FIXED}
          </Typography>
          <Button size="small" disabled={busy} onClick={() => set(true)} data-testid={`aggregator-save-${id}`}>
            Save again
          </Button>
        </Box>
      )}
      {leftOut?.length > 0 && (
        <Alert severity="info" sx={{ mt: 1 }} data-testid={`aggregator-left-out-${id}`}>
          Not in the aggregator: {leftOut.map((s) => `${s.name} (${s.reason})`).join(", ")}
        </Alert>
      )}
      {(warnings || []).map((w) => (
        <Alert key={w} severity="info" sx={{ mt: 1 }}>
          {w}
        </Alert>
      ))}
    </Box>
  );
};

export default AppMCPAggregator;
