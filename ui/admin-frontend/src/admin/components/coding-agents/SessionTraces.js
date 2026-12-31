import React, { useEffect, useState } from "react";
import { Link as RouterLink } from "react-router-dom";
import { Link, Menu, MenuItem, Typography } from "@mui/material";
import { codingSessionService } from "../../services/codingSessionService";
import { apiError, formatTime } from "./format";
import { sessionReason, tracePath } from "./traceLinks";

const MENU_ID = "session-traces-menu";

// The agent traces with calls of a coding session (TAS-156): a link to the
// only one, a list of several, or why there is none. For users who may read
// traces, in Enterprise. Give it the session's id as its key.
const SessionTraces = ({ id }) => {
  const [traces, setTraces] = useState(null);
  const [error, setError] = useState("");
  const [anchor, setAnchor] = useState(null);

  useEffect(() => {
    let current = true;
    codingSessionService
      .traces(id)
      .then((t) => current && setTraces(t))
      .catch((err) => current && setError(apiError(err, "Could not look up the trace.")));
    return () => {
      current = false;
    };
  }, [id]);

  if (error) return error;
  if (!traces) return "Loading…";
  const { data, meta, missing_reason: reason } = traces;
  if (data.length === 0) return sessionReason(reason);
  if (data.length === 1) {
    return (
      <Link component={RouterLink} to={tracePath(data[0].trace_session_id, data[0].first_span_id)}>
        Open trace
      </Link>
    );
  }
  return (
    <>
      <Link
        component="button"
        type="button"
        onClick={(e) => setAnchor(e.currentTarget)}
        aria-haspopup="menu"
        aria-expanded={Boolean(anchor)}
        aria-controls={anchor ? MENU_ID : undefined}
      >
        Open trace ({meta.total_count})
      </Link>
      <Menu
        id={MENU_ID}
        anchorEl={anchor}
        open={Boolean(anchor)}
        onClose={() => setAnchor(null)}
        slotProps={{ paper: { sx: { maxHeight: 320 } } }}
      >
        {data.map((t) => (
          <MenuItem key={t.trace_session_id} component={RouterLink} to={tracePath(t.trace_session_id, t.first_span_id)}>
            {formatTime(t.started_at)} · {t.calls === 1 ? "1 call" : `${t.calls} calls`}
          </MenuItem>
        ))}
      </Menu>
      {meta.total_count > data.length && (
        <Typography variant="caption" color="text.secondary" component="div">
          Only the latest {data.length} are listed.
        </Typography>
      )}
    </>
  );
};

export default SessionTraces;
