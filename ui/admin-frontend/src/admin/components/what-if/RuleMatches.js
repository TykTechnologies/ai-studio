import React, { useState } from "react";
import { Link as RouterLink } from "react-router-dom";
import { Alert, Button, Link, Table, TableBody, TableContainer, TableHead, TableRow, Typography } from "@mui/material";
import { formatTime } from "../coding-agents/format";
import { formatTokens } from "../agent-tracing/sessionFilters";
import { StyledTableCell, StyledTableHeaderCell, StyledTableRow } from "../../styles/sharedStyles";
import { aboutFiles, reasonText, uncheckedText } from "./levers";

const Calls = ({ session, name }) => {
  const all = session.matched + session.not_evaluable;
  return (
    <>
      <Table size="small" aria-label={`Calls of ${name}`}>
        <TableHead>
          <TableRow>
            <StyledTableHeaderCell>Time</StyledTableHeaderCell>
            <StyledTableHeaderCell>Tool</StyledTableHeaderCell>
            <StyledTableHeaderCell>Model call</StyledTableHeaderCell>
            <StyledTableHeaderCell>Rule</StyledTableHeaderCell>
          </TableRow>
        </TableHead>
        <TableBody>
          {session.calls.map((c, i) => (
            // A model can ask for one tool several times in a call.
            <StyledTableRow key={`${c.call_id}-${i}`}>
              <StyledTableCell sx={{ whiteSpace: "nowrap" }}>{formatTime(c.at)}</StyledTableCell>
              <StyledTableCell>{c.tool}</StyledTableCell>
              <StyledTableCell>{c.call_id}</StyledTableCell>
              <StyledTableCell>{c.not_evaluable ? "Not checked" : "Matches"}</StyledTableCell>
            </StyledTableRow>
          ))}
        </TableBody>
      </Table>
      {all > session.calls.length && (
        <Typography variant="body2" color="text.secondary">
          The last {session.calls.length} of {formatTokens(all)}.
        </Typography>
      )}
    </>
  );
};

const DONE = { deny: "would have been blocked", ask: "would have needed a confirmation" };

const summary = ({ matched, tool_calls: tools, not_evaluable: unchecked, checked_calls: checked }, partial, outcome) => {
  const done = DONE[outcome] || "match the rule";
  // Never "none" or 0 when there are calls for which it is not known.
  if (matched === 0 && unchecked > 0) {
    return unchecked >= tools
      ? `It is not known whether any of the ${formatTokens(tools)} tool calls ${done}.`
      : `Of ${formatTokens(tools)} tool calls, none of the ${formatTokens(tools - unchecked)} that could be checked ${done}. It is not known for the other ${formatTokens(unchecked)}.`;
  }
  if (matched > 0) return `Of ${formatTokens(tools)} tool calls, ${formatTokens(matched)} ${done}.`;
  if (tools === 0 && !partial) return `The ${formatTokens(checked)} model calls asked for no tool calls of this kind.`;
  return partial
    ? `No tool calls in the ${formatTokens(checked)} model calls that were checked ${done}.`
    : `None of the ${formatTokens(tools)} tool calls ${done}.`;
};

/** The calls that the rule may match: how many, why, and what becomes of them. */
const Unchecked = ({ matches, outcome }) => (
  <Alert severity="warning" sx={{ mt: 2 }}>
    <Typography>
      Not checked: {formatTokens(matches.not_evaluable)} of {formatTokens(matches.tool_calls)} tool calls. The rule may match them too.
    </Typography>
    {matches.reasons.length > 0 && (
      <Table size="small" aria-label="Calls that were not checked">
        <TableHead>
          <TableRow>
            <StyledTableHeaderCell>Why</StyledTableHeaderCell>
            <StyledTableHeaderCell align="right">Calls</StyledTableHeaderCell>
            <StyledTableHeaderCell>{outcome === "deny" ? "With a normal rule" : "With the rule"}</StyledTableHeaderCell>
            {outcome === "deny" && <StyledTableHeaderCell>With &quot;Block when a check fails&quot;</StyledTableHeaderCell>}
          </TableRow>
        </TableHead>
        <TableBody>
          {matches.reasons.map(({ reason, calls }) => {
            const text = uncheckedText(reason);
            return (
              <StyledTableRow key={reason}>
                <StyledTableCell>{text.why}</StyledTableCell>
                <StyledTableCell align="right">{formatTokens(calls)}</StyledTableCell>
                <StyledTableCell>{text.normal}</StyledTableCell>
                {outcome === "deny" && <StyledTableCell>{text.closed}</StyledTableCell>}
              </StyledTableRow>
            );
          })}
        </TableBody>
      </Table>
    )}
  </Alert>
);

/** The recorded tool calls that a rule matches: the matches of a tool_rule lever. */
const RuleMatches = ({ matches, rule = "", outcome }) => {
  const [open, setOpen] = useState([]);
  const partial = matches.incomplete.length > 0 || matches.checked_calls < matches.calls;
  const toggle = (i) => setOpen((old) => (old.includes(i) ? old.filter((o) => o !== i) : [...old, i]));
  return (
    <>
      {partial && (
        <Alert severity="warning" sx={{ mb: 2 }}>
          Not all calls were checked, so there can be more matches. Checked {formatTokens(matches.checked_calls)} of {formatTokens(matches.calls)} model
          calls.
          {matches.incomplete.map((reason) => ` ${reasonText(reason)}`)}
        </Alert>
      )}
      <Typography>{summary(matches, partial, outcome)}</Typography>
      {aboutFiles(rule) && (
        <Typography variant="body2" color="text.secondary" sx={{ mt: 1 }}>
          Paths count as they were written. The records do not show whether a path is a link to another place, so the check on the developer&apos;s machine may
          decide differently.
        </Typography>
      )}
      {matches.not_evaluable > 0 && <Unchecked matches={matches} outcome={outcome} />}
      {matches.sessions.length > 0 && (
        <TableContainer sx={{ mt: 2 }}>
          <Table size="small" aria-label="Sessions with matches">
            <TableHead>
              <TableRow>
                <StyledTableHeaderCell>Session</StyledTableHeaderCell>
                <StyledTableHeaderCell align="right">Matches</StyledTableHeaderCell>
                <StyledTableHeaderCell align="right">Not checked</StyledTableHeaderCell>
                <StyledTableHeaderCell />
              </TableRow>
            </TableHead>
            <TableBody>
              {matches.sessions.map((s, i) => {
                const name = s.session_id ? `session ${s.session_id}` : "a session without a breakdown";
                return (
                  <React.Fragment key={s.session_id || `row-${i}`}>
                    <StyledTableRow>
                      <StyledTableCell>
                        {s.session_id ? (
                          <Link component={RouterLink} to={`/admin/coding-sessions/${s.session_id}`}>
                            Session {s.session_id}
                          </Link>
                        ) : (
                          "No breakdown"
                        )}
                      </StyledTableCell>
                      <StyledTableCell align="right">{formatTokens(s.matched)}</StyledTableCell>
                      <StyledTableCell align="right">{formatTokens(s.not_evaluable)}</StyledTableCell>
                      <StyledTableCell align="right">
                        <Button size="small" onClick={() => toggle(i)} aria-expanded={open.includes(i)} aria-label={`${open.includes(i) ? "Hide" : "Show"} calls of ${name}`}>
                          {open.includes(i) ? "Hide calls" : "Show calls"}
                        </Button>
                      </StyledTableCell>
                    </StyledTableRow>
                    {open.includes(i) && (
                      <StyledTableRow>
                        <StyledTableCell colSpan={4}>
                          <Calls session={s} name={name} />
                        </StyledTableCell>
                      </StyledTableRow>
                    )}
                  </React.Fragment>
                );
              })}
            </TableBody>
          </Table>
        </TableContainer>
      )}
      {matches.session_count > matches.sessions.length && (
        <Typography variant="body2" color="text.secondary">
          The first {matches.sessions.length} of {formatTokens(matches.session_count)} sessions.
        </Typography>
      )}
    </>
  );
};

export default RuleMatches;
