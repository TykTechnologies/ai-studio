import React, { useEffect, useState } from "react";
import { Link as RouterLink } from "react-router-dom";
import { Button, Link, Menu, MenuItem, Typography } from "@mui/material";
import ArrowDropDownIcon from "@mui/icons-material/ArrowDropDown";
import agentTracingService from "../../services/agentTracingService";
import { P } from "../../rbac/permissions";
import { usePermissions } from "../../context/PermissionsContext";
import useAgentTypeCatalog from "../coding-agents/useAgentTypeCatalog";
import { agentTypeName, formatTime } from "../coding-agents/format";

// Links from an agent trace to the coding sessions its calls are in (TAS-156),
// for users who may read analytics besides traces. Agents that are not coding
// agents have none, and then nothing shows.

const MENU_ID = "coding-sessions-menu";

const LookupFailed = () => (
  <Typography variant="caption" color="text.secondary">
    Could not look up the coding session.
  </Typography>
);

const Sessions = ({ sessionId }) => {
  const catalog = useAgentTypeCatalog();
  const [list, setList] = useState({ data: [], meta: { total_count: 0 } });
  const [failed, setFailed] = useState(false);
  const [anchor, setAnchor] = useState(null);

  useEffect(() => {
    let current = true;
    agentTracingService
      .codingSessions(sessionId)
      .then((l) => current && setList(l))
      .catch(() => current && setFailed(true));
    return () => {
      current = false;
    };
  }, [sessionId]);

  if (failed) return <LookupFailed />;
  const { data, meta } = list;
  if (data.length === 0) return null;
  if (data.length === 1) {
    return (
      <Button variant="outlined" component={RouterLink} to={`/admin/coding-sessions/${data[0].id}`}>
        Open coding session
      </Button>
    );
  }
  return (
    <>
      <Button
        variant="outlined"
        endIcon={<ArrowDropDownIcon />}
        onClick={(e) => setAnchor(e.currentTarget)}
        aria-haspopup="menu"
        aria-expanded={Boolean(anchor)}
        aria-controls={anchor ? MENU_ID : undefined}
      >
        Open coding session ({meta.total_count})
      </Button>
      <Menu
        id={MENU_ID}
        anchorEl={anchor}
        open={Boolean(anchor)}
        onClose={() => setAnchor(null)}
        slotProps={{ paper: { sx: { maxHeight: 320 } } }}
      >
        {data.map((s) => (
          <MenuItem key={s.id} component={RouterLink} to={`/admin/coding-sessions/${s.id}`}>
            {agentTypeName(s.agent_type, catalog)} · {formatTime(s.started_at)}
          </MenuItem>
        ))}
      </Menu>
      {meta.total_count > data.length && (
        <Typography variant="caption" color="text.secondary">
          Only the latest {data.length} are listed.
        </Typography>
      )}
    </>
  );
};

/** For the header of a trace: its coding session, or a list of several. */
export const OpenCodingSession = ({ sessionId }) => {
  const { can } = usePermissions();
  return can(P.ANALYTICS_READ) ? <Sessions sessionId={sessionId} /> : null;
};

const Call = ({ spanId, appId }) => {
  const [call, setCall] = useState(null);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    let current = true;
    agentTracingService
      .spanCalls(spanId, appId)
      // Failover attempts share a step: the last one is the answer.
      .then(({ data }) => current && setCall(data.find((c) => c.last) || null))
      .catch(() => current && setFailed(true));
    return () => {
      current = false;
    };
  }, [spanId, appId]);

  if (failed) return <LookupFailed />;
  if (!call?.coding_session_id) return null;
  return (
    <Link component={RouterLink} variant="body2" to={`/admin/coding-sessions/${call.coding_session_id}?call=${call.id}`}>
      Open coding session
    </Link>
  );
};

/** For the drawer of a step: the coding session, open at this model call. */
export const OpenCodingCall = ({ span, appId }) => {
  const { can } = usePermissions();
  if (span.kind !== "llm_inference" || !can(P.ANALYTICS_READ)) return null;
  return <Call key={span.span_id} spanId={span.span_id} appId={appId} />;
};
