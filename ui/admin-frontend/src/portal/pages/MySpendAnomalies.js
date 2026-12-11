import React, { useEffect, useState } from "react";
import { useNavigate } from "react-router-dom";
import {
  Alert,
  Box,
  CircularProgress,
  Container,
  Tab,
  Table,
  TableBody,
  TableCell,
  TableContainer,
  TableHead,
  TablePagination,
  TableRow,
  Tabs,
  Typography,
} from "@mui/material";
import { mySpendAnomalyService } from "../../admin/services/spendAnomalyService";
import useSystemFeatures from "../../admin/hooks/useSystemFeatures";
import {
  STATUS_LABELS,
  TYPE_LABELS,
  formatAmount,
  formatDeviation,
  formatScope,
  label,
} from "../../admin/components/spend-anomalies/format";
import { SeverityChip, StatusChip } from "../../admin/components/spend-anomalies/SpendAnomalyChips";

// Spend anomalies of the Apps and Teams the user owns (TAS-66, S3-d): the
// owners' list, newest first. Detail and acknowledge are on
// /portal/spend-anomalies/:id; resolving, muting and settings are for
// administrators.

export const STATUS_TABS = [
  { label: "All", value: "" },
  { label: STATUS_LABELS.open, value: "open" },
  { label: STATUS_LABELS.acknowledged, value: "acknowledged" },
  { label: STATUS_LABELS.resolved, value: "resolved" },
  { label: STATUS_LABELS.expected, value: "expected" },
];

export const formatWindow = (attrs) => {
  const start = new Date(attrs.window_start);
  if (Number.isNaN(start.getTime())) return "—";
  return attrs.granularity === "day"
    ? start.toLocaleDateString(undefined, { timeZone: "UTC", dateStyle: "medium" })
    : `${start.toLocaleString(undefined, { timeZone: "UTC", dateStyle: "medium", timeStyle: "short" })} UTC`;
};

const MySpendAnomalies = () => {
  const navigate = useNavigate();
  const { features, loading: featuresLoading } = useSystemFeatures();
  const enabled = Boolean(features?.feature_spend_anomalies);
  const [tab, setTab] = useState(0);
  const [page, setPage] = useState(0);
  const [pageSize, setPageSize] = useState(25);
  const [rows, setRows] = useState([]);
  const [total, setTotal] = useState(0);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  useEffect(() => {
    if (!enabled) return undefined;
    // Only the latest request may set state: a slower response for an
    // earlier tab or page, or one arriving after unmount, is dropped.
    let ignore = false;
    const load = async () => {
      setLoading(true);
      setError("");
      try {
        const params = { page: page + 1, page_size: pageSize };
        if (STATUS_TABS[tab].value) params.status = STATUS_TABS[tab].value;
        const { data, meta } = await mySpendAnomalyService.list(params);
        if (ignore) return;
        setRows(data);
        setTotal(meta.total_count || 0);
      } catch (err) {
        if (ignore) return;
        setRows([]);
        setTotal(0);
        setError(err.response?.data?.errors?.[0]?.detail || "Could not load spend anomalies.");
      } finally {
        if (!ignore) setLoading(false);
      }
    };
    load();
    return () => {
      ignore = true;
    };
  }, [enabled, tab, page, pageSize]);

  if (featuresLoading) {
    return (
      <Box sx={{ display: "flex", justifyContent: "center", mt: 4 }}>
        <CircularProgress aria-label="Loading" />
      </Box>
    );
  }

  return (
    <Container maxWidth={false} sx={{ px: 3, py: 3, width: "100%" }}>
      <Typography variant="h4" component="h1" sx={{ mb: 1 }}>
        Spend anomalies
      </Typography>
      {!enabled ? (
        <Alert severity="info">Spend anomaly detection is not enabled.</Alert>
      ) : (
        <>
          <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
            Unusual spend on the Apps and teams you own. Acknowledge an anomaly to let your administrators know you are
            looking into it.
          </Typography>
          <Tabs
            value={tab}
            onChange={(_, v) => {
              setTab(v);
              setPage(0);
            }}
            aria-label="Filter by status"
            sx={{ mb: 2, borderBottom: 1, borderColor: "divider" }}
          >
            {STATUS_TABS.map((t) => (
              <Tab key={t.value || "all"} label={t.label} />
            ))}
          </Tabs>
          {error && (
            <Alert severity="error" sx={{ mb: 2 }}>
              {error}
            </Alert>
          )}
          {loading ? (
            <Box sx={{ display: "flex", justifyContent: "center", mt: 4 }}>
              <CircularProgress aria-label="Loading" />
            </Box>
          ) : rows.length === 0 && !error ? (
            <Box sx={{ textAlign: "center", mt: 4 }}>
              <Typography variant="h6" color="text.secondary" gutterBottom>
                No spend anomalies
              </Typography>
              <Typography variant="body2" color="text.secondary">
                Anomalies on the Apps and teams you own appear here.
              </Typography>
            </Box>
          ) : (
            <TableContainer>
              <Table size="small" aria-label="Spend anomalies">
                <TableHead>
                  <TableRow>
                    <TableCell>Scope</TableCell>
                    <TableCell>Type</TableCell>
                    <TableCell>Window</TableCell>
                    <TableCell align="right">Actual</TableCell>
                    <TableCell align="right">Expected</TableCell>
                    <TableCell align="right">Deviation</TableCell>
                    <TableCell>Severity</TableCell>
                    <TableCell>Status</TableCell>
                  </TableRow>
                </TableHead>
                <TableBody>
                  {rows.map(({ id, attributes: a }) => (
                    <TableRow
                      key={id}
                      hover
                      tabIndex={0}
                      sx={{ cursor: "pointer" }}
                      onClick={() => navigate(`/portal/spend-anomalies/${id}`)}
                      onKeyDown={(e) => {
                        if (e.key === "Enter" || e.key === " ") {
                          e.preventDefault();
                          navigate(`/portal/spend-anomalies/${id}`);
                        }
                      }}
                    >
                      <TableCell>{formatScope(a)}</TableCell>
                      <TableCell>{label(TYPE_LABELS, a.type)}</TableCell>
                      <TableCell>{formatWindow(a)}</TableCell>
                      <TableCell align="right">{formatAmount(a.metric, a.currency, a.actual)}</TableCell>
                      <TableCell align="right">{formatAmount(a.metric, a.currency, a.expected)}</TableCell>
                      <TableCell align="right">{formatDeviation(a)}</TableCell>
                      <TableCell>
                        <SeverityChip severity={a.severity} />
                      </TableCell>
                      <TableCell>
                        <StatusChip status={a.status} />
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
              <TablePagination
                component="div"
                count={total}
                page={page}
                rowsPerPage={pageSize}
                rowsPerPageOptions={[10, 25, 50]}
                onPageChange={(_, p) => setPage(p)}
                onRowsPerPageChange={(e) => {
                  setPageSize(parseInt(e.target.value, 10));
                  setPage(0);
                }}
              />
            </TableContainer>
          )}
        </>
      )}
    </Container>
  );
};

export default MySpendAnomalies;
