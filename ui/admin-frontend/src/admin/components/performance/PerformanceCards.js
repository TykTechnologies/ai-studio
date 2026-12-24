import React from "react";
import { Box, Grid, Paper, Typography } from "@mui/material";
import { MetricLabel, MetricValue, PerformanceEmpty, PreviousChange, StreamingOnlyChip } from "./PerformanceParts";
import {
  METRICS,
  NO_REQUESTS_TEXT,
  NO_STREAMING_TEXT,
  STREAMING_ONLY_CAPTION,
  formatCount,
  formatRate,
  hasTraffic,
  tooltipFor,
} from "./performanceFormat";

// CARD_METRICS are the latency headline cards, in order.
export const CARD_METRICS = ["ttft", "first_answer", "output_speed", "end_to_end"];

const Card = ({ testId, children }) => (
  <Paper variant="outlined" sx={{ p: 2, height: "100%" }} data-testid={testId}>
    {children}
  </Paper>
);

// PerformanceCards are the headline cards of a summary (GET
// …/performance): Requests, Error rate (429 and timeout rates beneath),
// TTFT, Time to first answer token, Output speed and End-to-end latency,
// at the selected percentile with the change from the previous period.
const PerformanceCards = ({ summary }) => {
  const cur = summary?.current;
  if (!hasTraffic(cur)) {
    return <PerformanceEmpty text={NO_REQUESTS_TEXT} />;
  }
  const prev = summary.previous;
  const pct = summary.window?.percentile;
  const errorDef = METRICS.error_rate;
  return (
    <Grid container spacing={2} data-testid="performance-cards">
      <Grid item xs={12} sm={6} md={4}>
        <Card testId="card-requests">
          <MetricLabel label="Requests" />
          <Box>
            <Typography component="span" variant="h6">
              {formatCount(cur.requests)}
            </Typography>
            <PreviousChange current={cur.requests} previous={prev?.requests} better={null} testId="change-requests" />
          </Box>
        </Card>
      </Grid>
      <Grid item xs={12} sm={6} md={4}>
        <Card testId="card-error_rate">
          <MetricLabel label={errorDef.label} tooltip={tooltipFor("error_rate", summary.window)} />
          <Box>
            <Typography component="span" variant="h6">
              {formatRate(cur.error_rate)}
            </Typography>
            <PreviousChange current={cur.error_rate} previous={prev?.error_rate} better="lower" testId="change-error_rate" />
          </Box>
          <Typography variant="caption" color="text.secondary" display="block" data-testid="error-subrates">
            429: {formatRate(cur.rate_limit_rate)} · Timeouts: {formatRate(cur.timeout_rate)}
          </Typography>
        </Card>
      </Grid>
      {CARD_METRICS.map((key) => {
        const def = METRICS[key];
        const noStreaming = def.streamingOnly && !cur.streaming_requests;
        const noRequests = !cur.requests;
        return (
          <Grid item xs={12} sm={6} md={4} key={key}>
            <Card testId={`card-${key}`}>
              <Box display="flex" alignItems="center" justifyContent="space-between" gap={1}>
                <MetricLabel label={`${def.label}${pct ? ` (p${pct})` : ""}`} tooltip={tooltipFor(key, summary.window)} />
                {def.streamingOnly && <StreamingOnlyChip text={STREAMING_ONLY_CAPTION} />}
              </Box>
              {noRequests || noStreaming ? (
                <Typography variant="body2" color="text.secondary" data-testid={`value-${key}`}>
                  {noRequests ? NO_REQUESTS_TEXT : NO_STREAMING_TEXT}
                </Typography>
              ) : (
                <Box>
                  <MetricValue metric={cur.metrics?.[key]} kind={def.kind} variant="h6" testId={`value-${key}`} />
                  <PreviousChange
                    current={cur.metrics?.[key]?.value}
                    previous={prev?.metrics?.[key]?.value}
                    better={def.better}
                    testId={`change-${key}`}
                  />
                </Box>
              )}
            </Card>
          </Grid>
        );
      })}
    </Grid>
  );
};

export default PerformanceCards;
