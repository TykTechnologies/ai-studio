import React, { useEffect, useState } from "react";
import { Link as RouterLink } from "react-router-dom";
import { Alert, AlertTitle, Box, Link, Typography } from "@mui/material";
import agentTracingService from "../../services/agentTracingService";
import { usePermissions } from "../../context/PermissionsContext";
import { P } from "../../rbac/permissions";
import { reasons, subjectName } from "../integrity/integrityText";

const describe = (alert) =>
  [alert.display_server && `server ${alert.display_server}`, ...reasons(alert), alert.status === "approved" && "Approved"].filter(Boolean).join(" · ");

const Alerts = ({ spanId, appId }) => {
  const [list, setList] = useState(null);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    let current = true;
    agentTracingService
      .spanIntegrityAlerts(spanId, appId)
      .then((l) => current && setList(l))
      .catch(() => current && setFailed(true));
    return () => {
      current = false;
    };
  }, [spanId, appId]);

  if (failed) {
    return (
      <Typography variant="caption" color="text.secondary" component="div">
        Could not look up alerts about changed tools or instruction files.
      </Typography>
    );
  }
  if (!list?.data.length) return null;
  const { data, total_count: total } = list;
  return (
    <Alert severity={data.some((a) => a.status === "open") ? "warning" : "info"} sx={{ mb: 2 }}>
      <AlertTitle>Changed tool or instruction file</AlertTitle>
      <Box sx={{ maxHeight: 240, overflowY: "auto" }}>
        {data.map((a) => (
          <Box key={a.id} sx={{ mb: 1, wordBreak: "break-word" }}>
            <Link component={RouterLink} to={`/admin/integrity-alerts/${a.id}`}>
              {subjectName(a)}
            </Link>
            <Typography variant="caption" component="div">
              {describe(a)}
            </Typography>
          </Box>
        ))}
      </Box>
      <Typography variant="caption" component="div">
        {total > data.length && `Only the latest ${data.length} of ${total} are listed. `}
        An alert records one call of a session. Other calls can have had the same version.
      </Typography>
    </Alert>
  );
};

/**
 * The integrity alerts that have this model call recorded (TAS-156). Nothing
 * without one, for other steps, or without the permission to read the alerts.
 */
const StepIntegrityAlerts = ({ span, appId }) => {
  const { can } = usePermissions();
  if (span.kind !== "llm_inference" || !appId || !can(P.AGENT_INTEGRITY_READ)) return null;
  return <Alerts key={span.span_id} spanId={span.span_id} appId={appId} />;
};

export default StepIntegrityAlerts;
