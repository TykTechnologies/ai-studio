import React, { useCallback, useEffect, useRef, useState } from "react";
import {
  Alert,
  Box,
  Button,
  Chip,
  CircularProgress,
  Dialog,
  DialogActions,
  DialogContent,
  DialogContentText,
  DialogTitle,
  Stack,
  Table,
  TableBody,
  TableCell,
  TableContainer,
  TableHead,
  TablePagination,
  TableRow,
  ToggleButton,
  ToggleButtonGroup,
  Typography,
} from "@mui/material";
import { spendAnomalyService } from "../../services/spendAnomalyService";
import Can from "../rbac/Can";
import { P } from "../../rbac/permissions";
import MuteDialog from "./MuteDialog";
import { formatScope } from "./format";

// The Mutes tab: upcoming and active mutes (or every mute, paged), create,
// edit and cancel.

export const MUTE_STATUS_LABELS = {
  scheduled: "Scheduled",
  active: "Active",
  ended: "Ended",
  cancelled: "Cancelled",
};

const formatTime = (iso) =>
  new Date(iso).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });

const PAGE_SIZE = 25;

const MutesTab = ({ teamScope }) => {
  const [view, setView] = useState("current");
  const [page, setPage] = useState(0);
  const [rows, setRows] = useState([]);
  const [total, setTotal] = useState(0);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [editing, setEditing] = useState(undefined); // undefined: closed; null: create
  const [cancelling, setCancelling] = useState(null);
  const [cancelError, setCancelError] = useState("");

  // Only the latest request may set state: a slower response for an earlier
  // view or page, or one arriving after unmount, is dropped.
  const loadSeq = useRef(0);
  useEffect(() => () => {
    loadSeq.current += 1;
  }, []);

  const load = useCallback(async () => {
    const seq = ++loadSeq.current;
    const latest = () => seq === loadSeq.current;
    setLoading(true);
    setError("");
    try {
      if (view === "current") {
        const [active, scheduled] = await Promise.all([
          spendAnomalyService.listMutes({ status: "active", all: true }),
          spendAnomalyService.listMutes({ status: "scheduled", all: true }),
        ]);
        if (!latest()) return;
        setRows([...active.data, ...scheduled.data]);
        setTotal(active.data.length + scheduled.data.length);
      } else {
        const { data, meta } = await spendAnomalyService.listMutes({ page: page + 1, page_size: PAGE_SIZE });
        if (!latest()) return;
        setRows(data);
        setTotal(meta.total_count || 0);
      }
    } catch (err) {
      if (!latest()) return;
      setRows([]);
      setError(err.response?.data?.errors?.[0]?.detail || "Could not load the mutes.");
    } finally {
      if (latest()) setLoading(false);
    }
  }, [view, page]);

  useEffect(() => {
    load();
  }, [load]);

  const save = async (attrs) => {
    if (editing) await spendAnomalyService.updateMute(editing.id, attrs);
    else await spendAnomalyService.createMute(attrs);
    setEditing(undefined);
    load();
  };

  const cancelMute = async () => {
    setCancelError("");
    try {
      await spendAnomalyService.cancelMute(cancelling.id);
      setCancelling(null);
      load();
    } catch (err) {
      setCancelError(err.response?.data?.errors?.[0]?.detail || "Could not cancel the mute.");
    }
  };

  return (
    <Box>
      <Stack direction={{ xs: "column", sm: "row" }} spacing={2} sx={{ mb: 2, justifyContent: "space-between" }}>
        <ToggleButtonGroup
          exclusive
          size="small"
          value={view}
          onChange={(_, v) => {
            if (v) {
              setView(v);
              setPage(0);
            }
          }}
          aria-label="Which mutes"
        >
          <ToggleButton value="current">Upcoming and active</ToggleButton>
          <ToggleButton value="all">All mutes</ToggleButton>
        </ToggleButtonGroup>
        <Can permission={P.SPEND_ANOMALIES_WRITE}>
          <Button variant="contained" onClick={() => setEditing(null)}>
            Mute a scope
          </Button>
        </Can>
      </Stack>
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
        <Typography color="text.secondary" sx={{ textAlign: "center", mt: 4 }}>
          {view === "current" ? "No upcoming or active mutes." : "No mutes yet."}
        </Typography>
      ) : (
        <TableContainer>
          <Table size="small" aria-label="Mutes">
            <TableHead>
              <TableRow>
                <TableCell>Scope</TableCell>
                <TableCell>Starts</TableCell>
                <TableCell>Ends</TableCell>
                <TableCell>Status</TableCell>
                <TableCell>Reason</TableCell>
                <TableCell align="right">Actions</TableCell>
              </TableRow>
            </TableHead>
            <TableBody>
              {rows.map((m) => {
                const a = m.attributes;
                const changeable = a.status === "scheduled" || a.status === "active";
                return (
                  <TableRow key={m.id}>
                    <TableCell>{formatScope(a)}</TableCell>
                    <TableCell>{formatTime(a.starts_at)}</TableCell>
                    <TableCell>{formatTime(a.ends_at)}</TableCell>
                    <TableCell>
                      <Chip size="small" label={MUTE_STATUS_LABELS[a.status] || a.status} variant={a.status === "active" ? "filled" : "outlined"} />
                    </TableCell>
                    <TableCell sx={{ maxWidth: 320, overflowWrap: "anywhere" }}>{a.reason}</TableCell>
                    <TableCell align="right">
                      {changeable && (
                        <Can permission={P.SPEND_ANOMALIES_WRITE}>
                          <Stack direction="row" spacing={1} sx={{ justifyContent: "flex-end" }}>
                            <Button size="small" onClick={() => setEditing(m)} aria-label={`Edit the mute of ${formatScope(a)}`}>
                              Edit
                            </Button>
                            <Button
                              size="small"
                              color="error"
                              onClick={() => {
                                setCancelError("");
                                setCancelling(m);
                              }}
                              aria-label={`Cancel the mute of ${formatScope(a)}`}
                            >
                              Cancel
                            </Button>
                          </Stack>
                        </Can>
                      )}
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
          {view === "all" && (
            <TablePagination
              component="div"
              count={total}
              page={page}
              rowsPerPage={PAGE_SIZE}
              rowsPerPageOptions={[PAGE_SIZE]}
              onPageChange={(_, p) => setPage(p)}
            />
          )}
        </TableContainer>
      )}

      <MuteDialog
        open={editing !== undefined}
        mute={editing || null}
        teamScope={teamScope}
        onClose={() => setEditing(undefined)}
        onSave={save}
      />

      <Dialog open={Boolean(cancelling)} onClose={() => setCancelling(null)} aria-labelledby="cancel-mute-title">
        <DialogTitle id="cancel-mute-title">Cancel this mute?</DialogTitle>
        <DialogContent>
          {cancelError && (
            <Alert severity="error" sx={{ mb: 2 }}>
              {cancelError}
            </Alert>
          )}
          <DialogContentText>
            {cancelling && formatScope(cancelling.attributes)} is evaluated again from the next window. The mute stays in
            the list as cancelled.
          </DialogContentText>
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setCancelling(null)}>Keep the mute</Button>
          <Button color="error" variant="contained" onClick={cancelMute}>
            Cancel the mute
          </Button>
        </DialogActions>
      </Dialog>
    </Box>
  );
};

export default MutesTab;
