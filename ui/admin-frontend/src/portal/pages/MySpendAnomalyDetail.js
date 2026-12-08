import React, { useCallback, useEffect, useState } from "react";
import { Link as RouterLink, useParams } from "react-router-dom";
import {
  Alert,
  Box,
  Breadcrumbs,
  Button,
  CircularProgress,
  Container,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  Link,
  Paper,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  TextField,
  Typography,
} from "@mui/material";
import { mySpendAnomalyService } from "../../admin/services/spendAnomalyService";
import useSystemFeatures from "../../admin/hooks/useSystemFeatures";
import {
  DRIVER_LABELS,
  RESOLVE_REASON_LABELS,
  SEVERITY_LABELS,
  STATUS_LABELS,
  TYPE_LABELS,
  formatAmount,
  formatDeviation,
  formatScope,
  label,
} from "../../admin/components/spend-anomalies/format";
import { formatWindow } from "./MySpendAnomalies";

// One anomaly of a scope the user owns (TAS-66, S3-d), the target of the
// owner notification link. Anyone else's anomaly is 404 from the API and
// shows as not found (AC7). The owner can acknowledge an open anomaly.

const formatHour = (hour) =>
  `${new Date(hour).toLocaleString(undefined, { timeZone: "UTC", dateStyle: "short", timeStyle: "short" })} UTC`;

const Fact = ({ name, children }) => (
  <Box sx={{ minWidth: 160 }}>
    <Typography variant="caption" color="text.secondary" component="div">
      {name}
    </Typography>
    <Typography variant="body1" component="div">
      {children}
    </Typography>
  </Box>
);

const MySpendAnomalyDetail = () => {
  const { id } = useParams();
  const { features, loading: featuresLoading } = useSystemFeatures();
  const enabled = Boolean(features?.feature_spend_anomalies);
  const [anomaly, setAnomaly] = useState(null);
  const [state, setState] = useState("loading"); // loading | ready | not_found | error
  const [ackOpen, setAckOpen] = useState(false);
  const [reason, setReason] = useState("");
  const [saving, setSaving] = useState(false);
  const [ackError, setAckError] = useState("");

  const load = useCallback(async () => {
    setState("loading");
    try {
      setAnomaly(await mySpendAnomalyService.get(id));
      setState("ready");
    } catch (err) {
      setState(err.response?.status === 404 ? "not_found" : "error");
    }
  }, [id]);

  useEffect(() => {
    if (enabled) load();
  }, [enabled, load]);

  const acknowledge = async () => {
    setSaving(true);
    setAckError("");
    try {
      const updated = await mySpendAnomalyService.acknowledge(id, reason.trim());
      setAnomaly((prev) => ({ ...prev, attributes: updated.attributes }));
      setAckOpen(false);
      setReason("");
    } catch (err) {
      setAckError(err.response?.data?.errors?.[0]?.detail || "Could not acknowledge the anomaly.");
    } finally {
      setSaving(false);
    }
  };

  const crumbs = (
    <Breadcrumbs sx={{ mb: 2 }}>
      <Link component={RouterLink} to="/portal/spend-anomalies">
        Spend anomalies
      </Link>
      <Typography color="text.primary">Anomaly {id}</Typography>
    </Breadcrumbs>
  );

  if (featuresLoading || (enabled && state === "loading")) {
    return (
      <Box sx={{ display: "flex", justifyContent: "center", mt: 4 }}>
        <CircularProgress aria-label="Loading" />
      </Box>
    );
  }
  if (!enabled) {
    return (
      <Container maxWidth={false} sx={{ px: 3, py: 3 }}>
        <Alert severity="info">Spend anomaly detection is not enabled.</Alert>
      </Container>
    );
  }
  if (state !== "ready") {
    return (
      <Container maxWidth={false} sx={{ px: 3, py: 3 }}>
        {crumbs}
        <Alert severity={state === "not_found" ? "warning" : "error"}>
          {state === "not_found"
            ? "Anomaly not found. It may belong to an App or team you do not own."
            : "Could not load the anomaly."}
        </Alert>
      </Container>
    );
  }

  const a = anomaly.attributes;
  const amount = (v) => formatAmount(a.metric, a.currency, v);
  const series = anomaly.series || [];

  return (
    <Container maxWidth={false} sx={{ px: 3, py: 3, width: "100%" }}>
      {crumbs}
      <Box sx={{ display: "flex", justifyContent: "space-between", alignItems: "center", mb: 2, gap: 2 }}>
        <Typography variant="h4" component="h1">
          {formatScope(a)}
        </Typography>
        {a.status === "open" && (
          <Button variant="contained" onClick={() => setAckOpen(true)}>
            Acknowledge
          </Button>
        )}
      </Box>

      <Paper variant="outlined" sx={{ p: 2, mb: 3 }}>
        <Box sx={{ display: "flex", flexWrap: "wrap", gap: 3 }}>
          <Fact name="Status">
            {label(STATUS_LABELS, a.status)}
            {a.status === "resolved" && a.resolve_reason ? ` (${label(RESOLVE_REASON_LABELS, a.resolve_reason)})` : ""}
          </Fact>
          <Fact name="Type">{label(TYPE_LABELS, a.type)}</Fact>
          <Fact name="Window">{formatWindow(a)}</Fact>
          <Fact name="Severity">{label(SEVERITY_LABELS, a.severity)}</Fact>
          <Fact name="Actual">{amount(a.actual)}</Fact>
          {a.projected !== null && a.projected !== undefined && <Fact name="Projected day total">{amount(a.projected)}</Fact>}
          <Fact name="Expected">{amount(a.expected)}</Fact>
          <Fact name="Upper bound">{amount(a.band_upper)}</Fact>
          <Fact name="Deviation">{formatDeviation(a)}</Fact>
          <Fact name="Likely cause">{label(DRIVER_LABELS, a.driver)}</Fact>
          <Fact name="Confidence">{a.confidence === "low" ? "Low (short history)" : "Normal"}</Fact>
        </Box>
        {a.action_reason && (
          <Typography variant="body2" color="text.secondary" sx={{ mt: 2 }}>
            Last note: {a.action_reason}
          </Typography>
        )}
      </Paper>

      <Typography variant="h6" component="h2" sx={{ mb: 1 }}>
        Top contributors
      </Typography>
      {a.contributors.length === 0 ? (
        <Typography variant="body2" color="text.secondary" sx={{ mb: 3 }}>
          Contributors were not computed for this anomaly (many scopes changed at once).
        </Typography>
      ) : (
        <Table size="small" aria-label="Top contributors" sx={{ mb: 3 }}>
          <TableHead>
            <TableRow>
              <TableCell>Dimension</TableCell>
              <TableCell>Value</TableCell>
              <TableCell align="right">Actual</TableCell>
              <TableCell align="right">Expected</TableCell>
            </TableRow>
          </TableHead>
          <TableBody>
            {a.contributors.map((c) => (
              <TableRow key={`${c.dimension}:${c.value}`}>
                <TableCell>{c.dimension}</TableCell>
                <TableCell>{c.value}</TableCell>
                <TableCell align="right">{amount(c.actual)}</TableCell>
                <TableCell align="right">{amount(c.expected)}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}

      <Typography variant="h6" component="h2" sx={{ mb: 1 }}>
        Hourly values
      </Typography>
      <Table size="small" aria-label="Hourly values">
        <TableHead>
          <TableRow>
            <TableCell>Hour</TableCell>
            <TableCell align="right">Actual</TableCell>
            <TableCell align="right">Expected</TableCell>
            <TableCell align="right">Upper bound</TableCell>
          </TableRow>
        </TableHead>
        <TableBody>
          {series.map((p) => (
            <TableRow key={p.hour} selected={new Date(p.hour).getTime() === new Date(a.window_start).getTime()}>
              <TableCell>{formatHour(p.hour)}</TableCell>
              <TableCell align="right">{amount(p.actual)}</TableCell>
              <TableCell align="right">{p.expected === null ? "—" : amount(p.expected)}</TableCell>
              <TableCell align="right">{p.band_upper === null ? "—" : amount(p.band_upper)}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>

      <Dialog open={ackOpen} onClose={() => !saving && setAckOpen(false)} aria-labelledby="ack-title">
        <DialogTitle id="ack-title">Acknowledge this anomaly</DialogTitle>
        <DialogContent>
          <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
            Your administrators see that you are looking into it. Detection keeps watching the scope.
          </Typography>
          {ackError && (
            <Alert severity="error" sx={{ mb: 2 }}>
              {ackError}
            </Alert>
          )}
          <TextField
            label="Note (optional)"
            value={reason}
            onChange={(e) => setReason(e.target.value)}
            fullWidth
            multiline
            minRows={2}
            inputProps={{ maxLength: 1000 }}
          />
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setAckOpen(false)} disabled={saving}>
            Cancel
          </Button>
          <Button variant="contained" onClick={acknowledge} disabled={saving}>
            Acknowledge
          </Button>
        </DialogActions>
      </Dialog>
    </Container>
  );
};

export default MySpendAnomalyDetail;
