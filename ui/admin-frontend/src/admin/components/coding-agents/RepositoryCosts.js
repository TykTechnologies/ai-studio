import React, { useCallback, useEffect, useState } from "react";
import { Alert, Button, Table, TableBody, TableContainer, TableHead, TableRow, Typography } from "@mui/material";
import Section from "../common/Section";
import { codingSessionService } from "../../services/codingSessionService";
import { StyledTableCell, StyledTableHeaderCell, StyledTableRow } from "../../styles/sharedStyles";
import { useLoaded } from "../agent-policies/useAgentPolicies";
import { formatTokens } from "../agent-tracing/sessionFilters";
import { apiError, formatMoney } from "./format";

const FEW = 10;

// What coding agents cost per repository from start to end (YYYY-MM-DD), in
// both editions (TAS-114). The clients name the repositories.
const RepositoryCosts = ({ start, end }) => {
  const { data, error } = useLoaded(
    useCallback(() => codingSessionService.usageByRepository({ start_date: start, end_date: end }), [start, end]),
  );
  const [all, setAll] = useState(false);
  useEffect(() => setAll(false), [start, end]);

  const rows = data?.rows || [];
  return (
    <Section title="Cost by repository">
      <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
        All calls of coding agents in the period that name a repository, for every App, user and agent.
      </Typography>
      {error && <Alert severity="error">{apiError(error, "Could not load the cost by repository.")}</Alert>}
      {data && rows.length === 0 && (
        <Typography variant="body2" color="text.secondary">
          No client named a repository in this period.
        </Typography>
      )}
      {rows.length > 0 && (
        <TableContainer>
          <Table size="small" aria-label="Cost by repository">
            <TableHead>
              <TableRow>
                <StyledTableHeaderCell>Repository</StyledTableHeaderCell>
                <StyledTableHeaderCell align="right">Calls</StyledTableHeaderCell>
                <StyledTableHeaderCell align="right">Tokens</StyledTableHeaderCell>
                <StyledTableHeaderCell align="right">Cost</StyledTableHeaderCell>
              </TableRow>
            </TableHead>
            <TableBody>
              {rows.slice(0, all ? rows.length : FEW).map((r) => (
                <StyledTableRow key={`${r.other ? "" : r.repository}|${r.currency}`}>
                  <StyledTableCell sx={{ overflowWrap: "anywhere" }}>
                    {r.other ? <em>Other repositories, not listed one by one</em> : r.repository}
                  </StyledTableCell>
                  <StyledTableCell align="right">{formatTokens(r.requests)}</StyledTableCell>
                  <StyledTableCell align="right">{formatTokens(r.total_tokens)}</StyledTableCell>
                  <StyledTableCell align="right">{formatMoney(r.cost, r.currency)}</StyledTableCell>
                </StyledTableRow>
              ))}
            </TableBody>
          </Table>
        </TableContainer>
      )}
      {rows.length > FEW && (
        <Button size="small" onClick={() => setAll(!all)} sx={{ mt: 1 }}>
          {all ? "Show fewer" : `Show all ${rows.length}`}
        </Button>
      )}
      {data?.truncated && (
        <Alert severity="info" sx={{ mt: 1 }}>
          Only the most expensive repositories are here. Choose a shorter period to see others.
        </Alert>
      )}
    </Section>
  );
};

export default RepositoryCosts;
