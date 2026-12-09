import React, { useState } from 'react';
import DownloadIcon from '@mui/icons-material/Download';
import {
  Alert,
  Box,
  Checkbox,
  FormControl,
  FormControlLabel,
  InputLabel,
  MenuItem,
  Paper,
  Select,
  TextField,
  Typography,
} from '@mui/material';
import { SecondaryOutlineButton } from '../../../styles/sharedStyles';
import { downloadChargeback, downloadRecords } from '../../../services/projectGovernanceService';
import { dailyAmounts, seriesCurrency, SERIES_COLORS } from './governanceFormat';

/** One figure with its label and an optional line under it. */
export const StatTile = ({ label, value, sub, tone, testId }) => (
  <Paper variant="outlined" sx={{ p: 2, minWidth: 180, flex: '1 1 180px' }} data-testid={testId}>
    <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="div">
      {label}
    </Typography>
    <Typography
      variant="headingLarge"
      component="div"
      sx={{ my: 0.5, color: tone === 'error' ? 'error.main' : tone === 'warning' ? 'warning.dark' : undefined }}
      data-testid={testId ? `${testId}-value` : undefined}
    >
      {value}
    </Typography>
    {sub && (
      <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="div">
        {sub}
      </Typography>
    )}
  </Paper>
);

export const TileRow = ({ children }) => (
  <Box sx={{ display: 'flex', gap: 2, flexWrap: 'wrap', mb: 3 }}>{children}</Box>
);

/** The warning under a figure whose period mixes currencies. */
export const MixedCurrencyNote = ({ testId = 'mixed-currency' }) => (
  <Alert severity="warning" sx={{ mb: 2 }} data-testid={testId}>
    This range mixes currencies. Amounts are shown per currency and not added together.
  </Alert>
);

/**
 * A 30-day spend line without axes (one currency; days in another currency
 * break the line). Drawn as SVG so a table of many rows stays light.
 */
export const Sparkline = ({ daily, width = 120, height = 28, testId }) => {
  const currency = seriesCurrency(daily);
  // A range in several currencies is not drawn: its zero days would read as no spend.
  if (currency === null) return <span data-testid={testId}>—</span>;
  const values = dailyAmounts(daily, currency);
  if (values.length < 2) return <span data-testid={testId}>—</span>;
  const max = Math.max(...values.filter((v) => v !== null), 0);
  const x = (i) => (i / (values.length - 1)) * (width - 2) + 1;
  const y = (v) => height - 1 - (max > 0 ? (v / max) * (height - 2) : 0);
  const segments = [];
  let current = [];
  values.forEach((v, i) => {
    if (v === null) {
      if (current.length) segments.push(current);
      current = [];
    } else current.push(`${x(i).toFixed(1)},${y(v).toFixed(1)}`);
  });
  if (current.length) segments.push(current);
  return (
    <svg width={width} height={height} role="img" aria-label="Daily spend" data-testid={testId}>
      {segments.map((pts, i) => (
        <polyline key={i} points={pts.join(' ')} fill="none" stroke={SERIES_COLORS[0]} strokeWidth="1.5" />
      ))}
    </svg>
  );
};

/** The range inputs (YYYY-MM-DD, end inclusive). */
export const RangeBar = ({ range, onChange, children }) => (
  <Box sx={{ display: 'flex', gap: 2, alignItems: 'center', flexWrap: 'wrap', mb: 2 }}>
    <TextField
      label="From"
      type="date"
      size="small"
      value={range.start_date}
      onChange={(e) => e.target.value && onChange({ ...range, start_date: e.target.value })}
      InputLabelProps={{ shrink: true }}
      inputProps={{ 'data-testid': 'range-start' }}
    />
    <TextField
      label="To"
      type="date"
      size="small"
      value={range.end_date}
      onChange={(e) => e.target.value && onChange({ ...range, end_date: e.target.value })}
      InputLabelProps={{ shrink: true }}
      inputProps={{ 'data-testid': 'range-end' }}
    />
    {children}
  </Box>
);

/**
 * The chargeback and record CSV exports for the range (DESIGN 13.5),
 * optionally for one project.
 */
export const ExportButtons = ({ range, projectId }) => {
  const [period, setPeriod] = useState('month');
  const [byMember, setByMember] = useState(false);
  const [busy, setBusy] = useState('');
  const [error, setError] = useState('');
  const base = { ...range, ...(projectId ? { project_id: projectId } : {}) };

  const run = async (kind, fn) => {
    setBusy(kind);
    setError('');
    try {
      await fn();
    } catch (err) {
      setError(err.message || 'The export failed');
    } finally {
      setBusy('');
    }
  };

  return (
    <Box sx={{ mt: 3 }} data-testid="governance-exports">
      <Typography variant="headingMedium" component="h3" sx={{ mb: 1 }}>
        Exports
      </Typography>
      <Box sx={{ display: 'flex', gap: 2, alignItems: 'center', flexWrap: 'wrap' }}>
        <FormControl size="small" sx={{ minWidth: 140 }}>
          <InputLabel id="chargeback-period-label">Period</InputLabel>
          <Select
            labelId="chargeback-period-label"
            label="Period"
            value={period}
            onChange={(e) => setPeriod(e.target.value)}
            data-testid="chargeback-period"
          >
            <MenuItem value="month">Month</MenuItem>
            <MenuItem value="week">Week</MenuItem>
            <MenuItem value="day">Day</MenuItem>
          </Select>
        </FormControl>
        <FormControlLabel
          control={<Checkbox checked={byMember} onChange={(e) => setByMember(e.target.checked)} />}
          label="One row per member"
        />
        <SecondaryOutlineButton
          startIcon={<DownloadIcon />}
          disabled={!!busy}
          onClick={() =>
            run('chargeback', () => downloadChargeback({ ...base, period, ...(byMember ? { by: 'member' } : {}) }))
          }
          data-testid="export-chargeback"
        >
          Chargeback CSV
        </SecondaryOutlineButton>
        <SecondaryOutlineButton
          startIcon={<DownloadIcon />}
          disabled={!!busy}
          onClick={() => run('records', () => downloadRecords(base))}
          data-testid="export-records"
        >
          Record CSV
        </SecondaryOutlineButton>
      </Box>
      {error && (
        <Alert severity="error" sx={{ mt: 1 }}>
          {error}
        </Alert>
      )}
    </Box>
  );
};
