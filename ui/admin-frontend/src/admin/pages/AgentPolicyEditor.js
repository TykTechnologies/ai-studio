import React, { useCallback, useEffect, useMemo, useState } from "react";
import { useNavigate, useParams } from "react-router-dom";
import { Alert, Box, CircularProgress, Tab, Tabs, TextField, Typography } from "@mui/material";
import PolicyForm from "../components/agent-policies/PolicyForm";
import PolicyPreview, { usePolicyPreview } from "../components/agent-policies/PolicyPreview";
import PublishDialog from "../components/agent-policies/PublishDialog";
import { teamsText } from "../components/agent-policies/assignmentText";
import { inForceMessage } from "../components/agent-policies/inForceMessage";
import { NEW_POLICY, format, isObject, parse } from "../components/agent-policies/policyDocument";
import { useLoaded } from "../components/agent-policies/useAgentPolicies";
import useAgentTypeCatalog from "../components/coding-agents/useAgentTypeCatalog";
import { apiError } from "../components/coding-agents/format";
import { useConfirmNavigation, useUnsavedForm } from "../../components/unsaved-changes";
import { agentPolicyService } from "../services/agentPolicyService";
import { ContentBox, PrimaryButton, SecondaryOutlineButton, TitleBox } from "../styles/sharedStyles";

const fetchDraft = async (id) => {
  const policy = await agentPolicyService.get(id);
  if (!policy.current_version) return { policy, text: NEW_POLICY };
  const version = await agentPolicyService.version(id, policy.current_version);
  return { policy, text: format(version.policy) };
};

// Edits a policy as a form or as JSON, and publishes it as a new version. The
// text of the JSON view is the document; the form edits that text.
const AgentPolicyEditor = () => {
  const { id } = useParams();
  const navigate = useNavigate();
  const confirmNavigation = useConfirmNavigation();
  const catalog = useAgentTypeCatalog();
  const load = useCallback(() => fetchDraft(id), [id]);
  const { data, error } = useLoaded(load);
  const [text, setText] = useState(null);
  const [view, setView] = useState("form");
  const [publishing, setPublishing] = useState(false);
  const { markSaved } = useUnsavedForm({ text }, { ready: text !== null });
  const preview = usePolicyPreview(id, text);

  useEffect(() => {
    if (data) setText(data.text);
  }, [data]);

  const details = `/admin/agent-policies/${encodeURIComponent(id)}`;
  const { doc } = text === null ? {} : parse(text);
  const base = useMemo(() => (data ? parse(data.text).doc : undefined), [data]);

  return (
    <>
      <TitleBox top="64px">
        <Typography variant="headingXLarge" component="h1">
          {data ? `Edit ${data.policy.name}` : "Edit policy"}
        </Typography>
        <Box sx={{ display: "flex", gap: 1 }}>
          <SecondaryOutlineButton onClick={() => confirmNavigation(() => navigate(details))}>Cancel</SecondaryOutlineButton>
          <PrimaryButton onClick={() => setPublishing(true)} disabled={!preview.preview}>
            Publish
          </PrimaryButton>
        </Box>
      </TitleBox>
      <ContentBox>
        {error && <Alert severity="error">{apiError(error, "Could not load the policy.")}</Alert>}
        {!error && text === null && <CircularProgress />}
        {text !== null && (
          <Box sx={{ display: "grid", gap: 3, gridTemplateColumns: { xs: "minmax(0, 1fr)", lg: "repeat(2, minmax(0, 1fr))" } }}>
            <Box>
              <Tabs value={view} onChange={(_, next) => setView(next)} sx={{ mb: 2 }}>
                <Tab value="form" label="Form" />
                <Tab value="json" label="JSON" />
              </Tabs>
              {view === "json" && (
                <TextField
                  multiline
                  fullWidth
                  minRows={20}
                  value={text}
                  onChange={(e) => setText(e.target.value)}
                  slotProps={{
                    htmlInput: { "aria-label": "Policy as JSON", spellCheck: false, style: { fontFamily: "monospace", fontSize: 13 } },
                  }}
                />
              )}
              {view === "form" &&
                (isObject(doc) ? (
                  <PolicyForm doc={doc} base={base} onChange={(next) => setText(format(next))} />
                ) : (
                  <Alert severity="info">The form cannot show this policy. Edit it in the JSON view.</Alert>
                ))}
            </Box>
            <Box>
              <Typography variant="headingMedium" component="h2" sx={{ mb: 1 }}>
                Preview
              </Typography>
              <PolicyPreview state={preview} catalog={catalog} />
            </Box>
          </Box>
        )}
      </ContentBox>
      {publishing && (
        <PublishDialog
          id={id}
          text={text}
          base={data.policy.current_version || ""}
          catalog={catalog}
          onClose={() => setPublishing(false)}
          onPublished={(version) => {
            markSaved();
            navigate(details, { state: { message: inForceMessage(version, catalog) } });
          }}
          onStarted={(rollout, teams) => {
            markSaved();
            const text = `Version ${rollout.version} now goes to ${teamsText(rollout.group_ids, teams)} first.`;
            navigate(details, { state: { message: { severity: "success", lines: [text] } } });
          }}
        />
      )}
    </>
  );
};

export default AgentPolicyEditor;
