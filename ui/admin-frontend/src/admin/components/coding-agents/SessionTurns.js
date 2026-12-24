import React, { useCallback, useRef, useState } from "react";
import {
  Accordion,
  AccordionDetails,
  AccordionSummary,
  Alert,
  Box,
  CircularProgress,
  Typography,
} from "@mui/material";
import ExpandMoreIcon from "@mui/icons-material/ExpandMore";
import PaginationControls from "../common/PaginationControls";
import { useLoaded } from "../agent-policies/useAgentPolicies";
import { codingSessionService } from "../../services/codingSessionService";
import { coverageText, groupUsage } from "./ledgerUsage";
import UsageTable from "./UsageTable";
import { apiError, formatMoney, formatTime } from "./format";

const calls = (n) => `${Number(n).toLocaleString()} ${n === 1 ? "call" : "calls"}`;

// A turn's cost is that of the calls the ledger covers; without one it is not known.
const costOf = (turn) => {
  if (!turn.covered_calls) return "Cost not known";
  const byCurrency = {};
  turn.usage.forEach((u) => {
    byCurrency[u.currency] = (byCurrency[u.currency] || 0) + (Number(u.cost) || 0);
  });
  const cost = Object.keys(byCurrency)
    .sort()
    .map((currency) => formatMoney(byCurrency[currency], currency))
    .join(" + ");
  return turn.covered_calls < turn.calls ? `${cost || "–"} for ${turn.covered_calls} of them` : cost || "–";
};

const Turn = ({ turn, name }) => {
  const coverage = coverageText(turn);
  return (
    <Accordion variant="outlined" disableGutters TransitionProps={{ unmountOnExit: true }}>
      <AccordionSummary expandIcon={<ExpandMoreIcon />}>
        <Typography variant="body2" sx={{ width: 90, flexShrink: 0 }}>
          {name}
        </Typography>
        <Typography variant="body2" sx={{ flex: 1 }}>
          {formatTime(turn.started_at)}
        </Typography>
        <Typography variant="body2" sx={{ width: 100 }}>
          {calls(turn.calls)}
        </Typography>
        <Typography variant="body2" align="right" sx={{ width: 190, mr: 2 }}>
          {costOf(turn)}
        </Typography>
      </AccordionSummary>
      <AccordionDetails>
        <Typography variant="caption" color="text.secondary" component="div" sx={{ mb: 1, wordBreak: "break-all" }}>
          Turn ID {turn.turn_id || "–"}
        </Typography>
        {coverage && (
          <Alert severity="info" sx={{ mb: 1 }}>
            {turn.covered_calls ? coverage : "The context ledger covers none of this turn's calls, so there is no breakdown."}
          </Alert>
        )}
        {turn.covered_calls > 0 && <UsageTable rows={groupUsage(turn.usage, false)} ariaLabel="Context of the turn" />}
      </AccordionDetails>
    </Accordion>
  );
};

/** The turns of a session, oldest first; a turn opens its categories. */
const SessionTurns = ({ id }) => {
  const [{ page, size }, setPaging] = useState({ page: 1, size: 25 });
  const load = useCallback(() => codingSessionService.turns(id, { page, page_size: size }), [id, page, size]);
  const { data, error } = useLoaded(load);
  // The page controls stay while another page loads.
  const lastTotal = useRef(0);
  if (data) lastTotal.current = data.meta?.total_count || 0;
  const total = lastTotal.current;

  let content;
  if (error) content = <Alert severity="error">{apiError(error, "Could not load the turns.")}</Alert>;
  else if (!data) content = <CircularProgress size={24} aria-label="Loading the turns" />;
  else {
    content = (
      <>
        {data.kept_from && (
          <Alert severity="info" sx={{ mb: 2 }}>
            Turns are kept from {data.kept_from} on. This session started earlier, so its first turns are not in the list.
          </Alert>
        )}
        {data.data.length === 0 && (
          <Typography variant="body2" color="text.secondary">
            No turns are stored for this session.
          </Typography>
        )}
        {data.data.map((turn, i) => (
          // Without the first turns, their numbers are not known.
          <Turn key={turn.turn_id} turn={turn} name={data.kept_from ? "Turn" : `Turn ${(page - 1) * size + i + 1}`} />
        ))}
      </>
    );
  }

  return (
    <Box sx={{ mt: 4 }}>
      <Typography variant="headingSmall" component="h3" sx={{ mb: 1 }}>
        Turns
      </Typography>
      {content}
      {total > 0 && (
        <PaginationControls
          page={page}
          pageSize={size}
          totalPages={Math.ceil(total / size)}
          onPageChange={(_, p) => setPaging({ page: p, size })}
          onPageSizeChange={(e) => setPaging({ page: 1, size: e.target.value })}
        />
      )}
    </Box>
  );
};

export default SessionTurns;
