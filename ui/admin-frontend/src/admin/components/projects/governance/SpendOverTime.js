import React, { useMemo } from 'react';
import { Bar } from 'react-chartjs-2';
import { BarElement, CategoryScale, Chart as ChartJS, Legend, LinearScale, Tooltip } from 'chart.js';
import { Box, Typography } from '@mui/material';
import { OTHER_COLOR, SERIES_COLORS, dailyAmounts, formatSpend, seriesCurrency } from './governanceFormat';

ChartJS.register(CategoryScale, LinearScale, BarElement, Tooltip, Legend);

/** The single currency of several stacks ('' without spend, null when mixed). */
const stacksCurrency = (stacks) => seriesCurrency((stacks || []).flatMap((s) => s.daily || []));

/**
 * Daily spend stacked by model or by member (the top five and "other";
 * DESIGN 13.2). Spend in several currencies is not stacked: the chart
 * says so instead.
 */
const SpendOverTime = ({ stacks, height = 260, testId = 'spend-over-time' }) => {
  const currency = stacksCurrency(stacks);
  const data = useMemo(() => {
    const labels = (stacks?.[0]?.daily || []).map((p) => p.date);
    let color = 0;
    return {
      labels,
      datasets: (stacks || []).map((s) => {
        const c = s.key === 'other' ? OTHER_COLOR : SERIES_COLORS[color++ % SERIES_COLORS.length];
        return {
          label: s.key === 'other' ? 'Other' : s.label || s.key,
          data: dailyAmounts(s.daily, currency),
          backgroundColor: c.replace('rgb', 'rgba').replace(')', ', 0.7)'),
          borderColor: c,
          borderWidth: 1,
        };
      }),
    };
  }, [stacks, currency]);

  if (!stacks || stacks.length === 0) {
    return (
      <Typography variant="bodyLargeDefault" color="text.defaultSubdued" data-testid={`${testId}-empty`}>
        No spend in this range.
      </Typography>
    );
  }
  if (currency === null) {
    const total = {};
    stacks.forEach((s) =>
      (s.daily || []).forEach((p) =>
        Object.entries(p.spent || {}).forEach(([k, v]) => {
          total[k] = (total[k] || 0) + v;
        })
      )
    );
    return (
      <Typography variant="bodyLargeDefault" color="text.defaultSubdued" data-testid={`${testId}-mixed`}>
        Spend in this range is in several currencies ({formatSpend(total)}), so it is not stacked in one chart.
      </Typography>
    );
  }
  const unit = currency && currency !== 'USD' ? currency : '$';
  return (
    <Box sx={{ height }} data-testid={testId}>
      <Bar
        data={data}
        options={{
          responsive: true,
          maintainAspectRatio: false,
          plugins: { legend: { position: 'bottom' }, tooltip: { mode: 'index', intersect: false } },
          scales: {
            x: { stacked: true },
            y: { stacked: true, beginAtZero: true, title: { display: true, text: `Spend (${unit})` } },
          },
        }}
      />
    </Box>
  );
};

export default SpendOverTime;
