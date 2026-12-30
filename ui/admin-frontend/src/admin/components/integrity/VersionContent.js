import React, { useCallback, useMemo, useState } from "react";
import { Alert, Button, CircularProgress, Typography } from "@mui/material";
import { useLoaded } from "../agent-policies/useAgentPolicies";
import { DiffView } from "../apps/promptTemplates/PromptTemplateReview";
import { diffParts } from "../apps/promptTemplates/templateDiff";
import VisibleText from "../apps/promptTemplates/VisibleText";
import { apiError } from "../coding-agents/format";
import { integrityService } from "../../services/integrityService";
import { NO_TEXT } from "./integrityText";

const Diff = ({ before, after }) => {
  const diff = useMemo(() => diffParts([{ const: before }], [{ const: after }]), [before, after]);
  if (diff.tooLarge) {
    return (
      <>
        <Alert severity="info" sx={{ mb: 1 }}>
          The versions differ too much to compare. This is the new one.
        </Alert>
        <VisibleText text={after} />
      </>
    );
  }
  return (
    <>
      <Typography variant="caption" color="text.secondary" component="div" sx={{ mb: 0.5 }}>
        Compared with the approved version. Inserted text is underlined; removed text is struck through.
      </Typography>
      <DiffView diff={diff} />
    </>
  );
};

const Loaded = ({ alertId }) => {
  const fetch = useCallback(() => integrityService.content(alertId), [alertId]);
  const { data, error, reload } = useLoaded(fetch);
  if (error) {
    return (
      <Alert severity="error" action={<Button color="inherit" size="small" onClick={reload}>Reload</Button>}>
        {apiError(error, "Could not load the text.")}
      </Alert>
    );
  }
  if (!data) return <CircularProgress size={24} aria-label="Loading the text" />;
  const { current, previous } = data;
  if (current.state !== "shown") return <Alert severity="info">{NO_TEXT[current.state] || "There is no text."}</Alert>;
  if (previous?.state === "shown") return <Diff before={previous.text || ""} after={current.text || ""} />;
  return (
    <>
      {previous && (
        <Alert severity="info" sx={{ mb: 1 }}>
          There is no text of the approved version to compare with. {NO_TEXT[previous.state]}
        </Alert>
      )}
      <VisibleText text={current.text || ""} />
    </>
  );
};

/** The text of an alert's version. It is read when asked for, as that is audited. */
const VersionContent = ({ alertId, compare }) => {
  const [open, setOpen] = useState(false);
  if (open) return <Loaded alertId={alertId} />;
  return (
    <>
      <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
        The text comes from a request that agent tracing captured. Reading it is recorded in the audit log.
      </Typography>
      <Button variant="outlined" onClick={() => setOpen(true)}>
        {compare ? "Show what changed" : "Show the text"}
      </Button>
    </>
  );
};

export default VersionContent;
