import React from 'react';
import { Table, TableBody, TableCell, TableHead, TableRow, Typography } from '@mui/material';
import { formatCount, formatSpend } from './governanceFormat';

/** Spend, tokens and requests by model and LLM, with the average cost per request. */
const ModelsTable = ({ models, testId = 'models-table' }) => {
  if (!models || models.length === 0) {
    return (
      <Typography variant="bodyLargeDefault" color="text.defaultSubdued" data-testid={`${testId}-empty`}>
        No model usage in this range.
      </Typography>
    );
  }
  return (
    <Table size="small" data-testid={testId}>
      <TableHead>
        <TableRow>
          <TableCell>Model</TableCell>
          <TableCell>LLM</TableCell>
          <TableCell align="right">Spend</TableCell>
          <TableCell align="right">Tokens</TableCell>
          <TableCell align="right">Requests</TableCell>
          <TableCell align="right">Average per request</TableCell>
        </TableRow>
      </TableHead>
      <TableBody>
        {models.map((m) => (
          <TableRow key={`${m.llm_id}/${m.model}`}>
            <TableCell>
              <code>{m.model || '—'}</code>
            </TableCell>
            <TableCell>{m.llm_name || `LLM ${m.llm_id}`}</TableCell>
            <TableCell align="right">{formatSpend(m.spent)}</TableCell>
            <TableCell align="right">{formatCount(m.total_tokens)}</TableCell>
            <TableCell align="right">{formatCount(m.requests)}</TableCell>
            <TableCell align="right">{formatSpend(m.avg_cost_per_request)}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
};

export default ModelsTable;
