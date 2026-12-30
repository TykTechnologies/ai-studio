import React, { useState } from "react";
import { Link as RouterLink } from "react-router-dom";
import { Alert, Button, Link, Table, TableBody, TableContainer, TableHead, TableRow, Typography } from "@mui/material";
import { formatTime } from "../coding-agents/format";
import { formatTokens } from "../agent-tracing/sessionFilters";
import { StyledTableCell, StyledTableHeaderCell, StyledTableRow } from "../../styles/sharedStyles";
import { reasonText } from "./levers";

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
              <StyledTableCell>{c.not_evaluable ? "Not evaluable" : "Matches"}</StyledTableCell>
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

const summary = ({ matched, tool_calls: tools, checked_calls: checked }, partial) => {
  if (matched > 0) return `The rule matches ${formatTokens(matched)} of ${formatTokens(tools)} calls of MCP tools.`;
  return partial
    ? `No matches in the ${formatTokens(checked)} calls that were checked.`
    : `The rule matches none of the ${formatTokens(tools)} calls of MCP tools.`;
};

/** The recorded tool calls that a rule matches: the matches of a tool_rule lever. */
const RuleMatches = ({ matches }) => {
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
      <Typography>{summary(matches, partial)}</Typography>
      {matches.not_evaluable > 0 && (
        <Typography variant="body2" color="text.secondary">
          For {formatTokens(matches.not_evaluable)} more, the records do not tell whether it matches.
        </Typography>
      )}
      {matches.sessions.length > 0 && (
        <TableContainer sx={{ mt: 2 }}>
          <Table size="small" aria-label="Sessions with matches">
            <TableHead>
              <TableRow>
                <StyledTableHeaderCell>Session</StyledTableHeaderCell>
                <StyledTableHeaderCell align="right">Matches</StyledTableHeaderCell>
                <StyledTableHeaderCell align="right">Not evaluable</StyledTableHeaderCell>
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
