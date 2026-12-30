import React, { useEffect, useState } from "react";
import { Alert, Button, Table, TableBody, TableContainer, TableHead, TableRow, Typography } from "@mui/material";
import Section from "../common/Section";
import { codingSessionService } from "../../services/codingSessionService";
import { StyledTableCell, StyledTableHeaderCell, StyledTableRow } from "../../styles/sharedStyles";
import { formatTokens } from "../agent-tracing/sessionFilters";
import { apiError, formatMoney } from "./format";

const FEW = 10;

// What coding agents cost per repository from start to end (YYYY-MM-DD), in
// both editions (TAS-114). The clients name the repositories.
const RepositoryCosts = ({ start, end }) => {
  const [usage, setUsage] = useState({ rows: null, truncated: false });
  const [error, setError] = useState("");
  const [all, setAll] = useState(false);

  useEffect(() => {
    let current = true;
    setAll(false);
    codingSessionService
      .usageByRepository({ start_date: start, end_date: end })
      .then((res) => {
        if (!current) return;
        setUsage(res);
        setError("");
      })
      .catch((err) => {
        if (!current) return;
        setUsage({ rows: null, truncated: false });
        setError(apiError(err, "Could not load the cost by repository."));
      });
    return () => {
      current = false;
    };
  }, [start, end]);

  const rows = usage.rows || [];
  return (
    <Section title="Cost by repository">
      <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
        All calls of coding agents in the period that name a repository, for every App, user and agent.
      </Typography>
      {error && <Alert severity="error">{error}</Alert>}
      {usage.rows && rows.length === 0 && (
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
      {usage.truncated && (
        <Alert severity="info" sx={{ mt: 1 }}>
          Only the most expensive repositories are here. Choose a shorter period to see others.
        </Alert>
      )}
    </Section>
  );
};

export default RepositoryCosts;
