import React, { useEffect, useState } from "react";
import { Alert } from "@mui/material";
import { retentionService } from "../../services/retentionService";

const NAMES = { llm_chat_records: "Chat records", proxy_logs: "Proxy logs", compliance_events: "Compliance events" };

/**
 * Says that records of these data sets were removed, when what is shown reaches
 * back to before that. from is where it starts: a UTC day (YYYY-MM-DD) or a time.
 * Children say what that means for the page. Shows nothing when it can't be read:
 * the page works without it.
 */
const RemovedByRetention = ({ datasets, from, children, sx }) => {
  const [removed, setRemoved] = useState(null);
  useEffect(() => {
    let current = true;
    retentionService
      .removed()
      .then((r) => current && setRemoved(r))
      .catch(() => {});
    return () => {
      current = false;
    };
  }, []);

  const affected = datasets.filter((d) => removed?.[d] && Date.parse(from) < Date.parse(removed[d]));
  if (affected.length === 0) return null;
  return (
    <Alert severity="info" sx={sx}>
      {affected.map((d) => `${NAMES[d]} from before ${removed[d].slice(0, 10)} (UTC) were removed by retention. `)}
      {children}
    </Alert>
  );
};

export default RemovedByRetention;
