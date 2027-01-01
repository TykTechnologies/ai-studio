import React, { useEffect, useState } from "react";
import { Link as RouterLink } from "react-router-dom";
import { Alert, Box, Button, Chip, Collapse, Link, Stack, Typography } from "@mui/material";
import agentTracingService from "../../services/agentTracingService";
import { usePermissions } from "../../context/PermissionsContext";
import { P } from "../../rbac/permissions";
import { isEnterpriseFeature } from "../../utils/apiErrors";
import { formatTime } from "../coding-agents/format";
import { LOG_ONLY_TEXT, gapText, outcomeColor, outcomeLabel } from "../coding-agents/toolDecisionText";
import { useSessionDetail } from "./SessionDetailContext";
import { MATCH_TEXT, MISSING_TEXT, NO_DECISIONS, indexDecisions } from "./toolDecisionModel";

// What tool rules decided about the calls of a trace (TAS-138): at the step, at
// the turn, and all of them in the summary. Nothing shows without the right to
// read tool decisions.

const SHOWN = 5;

/** The decisions of a trace. Without the right to read them it asks nothing and has none. */
export const useToolDecisions = (sessionId) => {
  const { can } = usePermissions();
  const allowed = can(P.TOOL_DECISIONS_READ);
  const [decisions, setDecisions] = useState(NO_DECISIONS);
  useEffect(() => {
    setDecisions(NO_DECISIONS);
    if (!allowed) return undefined;
    let current = true;
    agentTracingService.toolDecisions(sessionId).then(
      (answer) => current && setDecisions(indexDecisions(answer)),
      // A licence without tool rules has no decisions.
      (error) => current && !isEnterpriseFeature(error) && setDecisions({ ...NO_DECISIONS, failed: true }),
    );
    return () => {
      current = false;
    };
  }, [sessionId, allowed]);
  return decisions;
};

const toolText = (d) => [d.tool_kind, [d.mcp_server, d.tool].filter(Boolean).join("/")].filter(Boolean).join(" · ");

const Decision = ({ decision: d, children }) => (
  <Box component="li" data-testid="tool-decision" sx={{ py: 0.5 }}>
    <Stack direction="row" spacing={1} alignItems="center" flexWrap="wrap" useFlexGap>
      <Chip size="small" variant="outlined" color={outcomeColor(d)} label={outcomeLabel(d)} />
      <Typography variant="body2">{d.rule_id ? `Rule ${d.rule_id} (${d.pack_id}, version ${d.pack_version})` : "No rule named"}</Typography>
      <Typography variant="caption" color="text.secondary">
        {toolText(d)} · {formatTime(d.decided_at)}
      </Typography>
    </Stack>
    <Typography variant="caption" color="text.secondary" component="div">
      {MATCH_TEXT[d.match]}.{d.mode === "log_only" && ` ${LOG_ONLY_TEXT}`}
      {d.gap && ` ${gapText(d.gap)}`} {children}
    </Typography>
  </Box>
);

/** The decisions about one step or turn. */
export const DecisionList = ({ decisions, label }) => {
  const [all, setAll] = useState(false);
  return (
    <Box sx={{ pl: 1, my: 0.5, borderLeft: 2, borderColor: "warning.main" }}>
      <Typography variant="caption" color="text.secondary">
        {label}
      </Typography>
      <Box component="ul" aria-label={label} sx={{ listStyle: "none", m: 0, p: 0 }}>
        {(all ? decisions : decisions.slice(0, SHOWN)).map((d, i) => (
          <Decision key={i} decision={d} />
        ))}
      </Box>
      {!all && decisions.length > SHOWN && (
        <Link component="button" variant="caption" onClick={() => setAll(true)}>
          Show all {decisions.length}
        </Link>
      )}
    </Box>
  );
};

/** For the drawer of a step. */
export const StepDecisions = ({ span }) => {
  const decided = useSessionDetail().decisions.byStep.get(span.span_id);
  if (!decided) return null;
  return (
    <Box sx={{ mt: 2 }}>
      <Typography variant="subtitle2" component="h3">
        Tool rule decisions
      </Typography>
      <Typography variant="body2" color="text.secondary">
        As the developer&apos;s machine reported them, without the command, the path or the arguments. What was captured of
        this step comes from the agent&apos;s traffic.
      </Typography>
      <DecisionList key={span.span_id} decisions={decided} label="Tool rule decisions about this step" />
    </Box>
  );
};

const DecisionLog = () => (
  <Link component={RouterLink} variant="caption" to="/admin/tool-decisions">
    Tool decisions
  </Link>
);

/** All decisions of the trace, also those that have no place in the views. */
export const ToolDecisionSummary = () => {
  const { decisions, index, dispatch } = useSessionDetail();
  const [open, setOpen] = useState(false);
  const { all, hasMore, missing, failed } = decisions;
  if (failed) {
    return (
      <Alert severity="warning" sx={{ mb: 1 }}>
        Could not load the decisions of tool rules.
      </Alert>
    );
  }
  if (!all.length) {
    return (
      Object.hasOwn(MISSING_TEXT, missing) && (
        <Typography variant="caption" color="text.secondary" component="p" sx={{ mt: 0, mb: 1 }}>
          {MISSING_TEXT[missing]} There can be some under <DecisionLog />.
        </Typography>
      )
    );
  }
  const count = (match) => all.filter((d) => d.match === match).length;
  const places = [
    [count("step"), "at a step"],
    [count("turn"), "in a turn, step not known"],
    [count("session"), "in the coding session only"],
  ];
  return (
    <Box component="section" aria-label="Tool rule decisions" sx={{ mb: 1, px: 1, py: 0.5, border: 1, borderColor: "divider", borderRadius: 1 }}>
      <Stack direction="row" spacing={1} alignItems="center" flexWrap="wrap" useFlexGap>
        <Typography variant="body2">
          Tool rule decisions{hasMore && ` (the latest ${all.length})`}:{" "}
          {places
            .filter(([n]) => n)
            .map(([n, where]) => `${n} ${where}`)
            .join(" · ")}
        </Typography>
        <Button size="small" aria-expanded={open} onClick={() => setOpen(!open)}>
          {open ? "Hide" : "Show"}
        </Button>
      </Stack>
      <Typography variant="caption" color="text.secondary" component="p" sx={{ m: 0 }}>
        There can be more than are matched here: see <DecisionLog />.
      </Typography>
      <Collapse in={open} unmountOnExit>
        <Typography variant="caption" color="text.secondary" component="p" sx={{ m: 0 }}>
          What tool rules denied or asked about, or would have. Decisions are placed by the IDs that the developer&apos;s
          machine reported, never by time. These IDs are no proof. If several people share a computer account,
          a decision does not say for certain who worked there. A decision placed only in the coding session can belong to
          another trace of that session.
        </Typography>
        <Box component="ul" aria-label="All tool rule decisions" tabIndex={0} sx={{ listStyle: "none", m: 0, p: 0, maxHeight: 280, overflow: "auto" }}>
          {all.map((d, i) => (
            <Decision key={i} decision={d}>
              {d.match === "step" && index.byId.has(d.span_id) && (
                <Link component="button" variant="caption" onClick={() => dispatch({ type: "open", id: d.span_id })}>
                  Open step
                </Link>
              )}
            </Decision>
          ))}
        </Box>
      </Collapse>
    </Box>
  );
};
