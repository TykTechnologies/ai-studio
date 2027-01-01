import React, { useEffect, useRef, useState } from "react";
import { Alert, Box, CircularProgress, Tab, Tabs, Typography } from "@mui/material";
import { agentPolicyService } from "../../services/agentPolicyService";
import { agentTypeName } from "../coding-agents/format";
import ChangeList from "./ChangeList";
import WarningList, { exposures } from "./WarningList";
import { parse } from "./policyDocument";

const DELAY = 500;

/** The problems of a policy that the API refused, one line each. */
export const policyProblems = (err, fallback) => {
  const details = (err?.response?.data?.errors || []).map((e) => e.detail).filter(Boolean);
  return details.length > 0 ? details : [fallback];
};

/**
 * The preview of the policy in text, a moment after the last edit:
 * { preview, problems, loading }. A preview never outlives its text.
 */
export const usePolicyPreview = (id, text) => {
  const [state, setState] = useState({ loading: true });
  useEffect(() => {
    if (text === null) return undefined;
    const { error } = parse(text);
    if (error) {
      setState({ problems: [`Not valid JSON: ${error}`] });
      return undefined;
    }
    let current = true;
    const show = (next) => current && setState(next);
    setState({ loading: true });
    const timer = setTimeout(() => {
      agentPolicyService
        .preview(id, text)
        .then((preview) => show({ preview }))
        .catch((err) => show({ problems: policyProblems(err, "Could not preview the policy.") }));
    }, DELAY);
    return () => {
      current = false;
      clearTimeout(timer);
    };
  }, [id, text]);
  return state;
};

const Heading = ({ children }) => (
  <Typography variant="headingSmall" component="h3" sx={{ mt: 2, mb: 1 }}>
    {children}
  </Typography>
);

const isIn = (list, w) => (list || []).some((o) => o.code === w.code && o.field === w.field && o.message === w.message);

const AgentPreview = ({ agent, currentVersion }) => {
  const rest = (agent.warnings || []).filter((w) => !isIn(agent.not_enforced, w) && !isIn(agent.may_fail, w));
  const exposed = exposures(rest);
  const others = rest.filter((w) => !exposed.includes(w));
  return (
    <Box data-testid={`preview-${agent.agent_type}`}>
      <Typography variant="body2" color="text.secondary">
        {agent.assigned ? "The policy is assigned to this agent type." : "The policy is not assigned to this agent type."}
      </Typography>
      {agent.refused && (
        <Alert severity="error" sx={{ mt: 1 }}>
          It gets no settings: {agent.refused}
        </Alert>
      )}
      {agent.not_enforced?.length > 0 && (
        <Alert severity="warning" sx={{ mt: 1 }}>
          Locked in the policy, but not enforced:
          <WarningList warnings={agent.not_enforced} />
        </Alert>
      )}
      {agent.may_fail?.length > 0 && (
        <Alert severity="warning" sx={{ mt: 1 }}>
          This can stop agents from working:
          <WarningList warnings={agent.may_fail} />
        </Alert>
      )}
      {exposed.length > 0 && (
        <Alert severity="warning" sx={{ mt: 1 }}>
          No policy can lock this:
          <WarningList warnings={exposed} />
        </Alert>
      )}
      {others.length > 0 && (
        <>
          <Heading>Differences from the policy</Heading>
          <WarningList warnings={others} />
        </>
      )}
      <Heading>{currentVersion ? `Changes from version ${currentVersion}` : "Changes"}</Heading>
      <ChangeList changes={agent.changes || []} currentVersion={currentVersion} />
      {(agent.files || []).map((f) => (
        <Box key={f.name}>
          <Heading>{f.name}</Heading>
          {f.unchecked && (
            <Typography variant="body2" color="text.secondary">
              {f.unchecked}
            </Typography>
          )}
          <Box
            component="pre"
            sx={{ m: 0, p: 2, bgcolor: "background.default", borderRadius: 1, overflow: "auto", fontSize: 13, maxHeight: 480, whiteSpace: "pre-wrap", wordBreak: "break-word" }}
          >
            {f.content}
          </Box>
        </Box>
      ))}
    </Box>
  );
};

/** A policy as the settings of each agent type, or what is wrong with it. */
const PolicyPreview = ({ state, catalog }) => {
  const { preview, problems, loading } = state;
  const [tab, setTab] = useState("");
  const last = useRef(null);
  if (problems) {
    return (
      <Alert severity="error" data-testid="policy-problems">
        {problems.map((p) => (
          <div key={p}>{p}</div>
        ))}
      </Alert>
    );
  }
  if (preview) last.current = preview;
  // The tabs stay while the next preview loads.
  const agents = last.current?.agents || [];
  const chosen = agents.find((a) => a.agent_type === tab) || agents[0];
  return (
    <>
      {chosen && (
        <Tabs value={chosen.agent_type} onChange={(_, t) => setTab(t)} variant="scrollable" sx={{ mb: 2 }}>
          {agents.map((a) => (
            <Tab key={a.agent_type} value={a.agent_type} label={agentTypeName(a.agent_type, catalog)} />
          ))}
        </Tabs>
      )}
      {loading && <CircularProgress size={24} aria-label="Loading the preview" />}
      {preview?.note && (
        <Alert severity="info" sx={{ mb: 1 }}>
          {preview.note}
        </Alert>
      )}
      {preview && chosen && <AgentPreview agent={chosen} currentVersion={preview.current_version} />}
    </>
  );
};

export default PolicyPreview;
