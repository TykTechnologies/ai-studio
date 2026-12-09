import React from 'react';
import { Box, Stack, Typography } from '@mui/material';
import { SERIES_COLORS, formatCount } from './governanceFormat';

const PARTS = [
  ['prompt_tokens', 'Prompt'],
  ['response_tokens', 'Response'],
  ['cache_read_tokens', 'Cache read'],
  ['cache_write_tokens', 'Cache write'],
];

/** The token mix of a range: prompt, response, cache read and cache write, as one bar with a legend. */
const TokenMix = ({ usage }) => {
  const values = PARTS.map(([k]) => Number(usage?.[k] || 0));
  const total = values.reduce((a, b) => a + b, 0);
  if (total === 0) {
    return (
      <Typography variant="bodyLargeDefault" color="text.defaultSubdued" data-testid="token-mix-empty">
        No tokens in this range.
      </Typography>
    );
  }
  return (
    <Box data-testid="token-mix">
      <Box sx={{ display: 'flex', height: 16, borderRadius: 1, overflow: 'hidden', mb: 1 }}>
        {values.map((v, i) =>
          v > 0 ? <Box key={PARTS[i][0]} sx={{ width: `${(v / total) * 100}%`, bgcolor: SERIES_COLORS[i] }} /> : null
        )}
      </Box>
      <Stack direction="row" spacing={3} flexWrap="wrap" useFlexGap>
        {PARTS.map(([k, label], i) => (
          <Stack key={k} direction="row" spacing={1} alignItems="center" data-testid={`token-mix-${k}`}>
            <Box sx={{ width: 10, height: 10, bgcolor: SERIES_COLORS[i], borderRadius: '2px' }} />
            <Typography variant="bodySmallDefault">
              {label}: {formatCount(values[i])} ({((values[i] / total) * 100).toFixed(1)}%)
            </Typography>
          </Stack>
        ))}
      </Stack>
    </Box>
  );
};

export default TokenMix;
