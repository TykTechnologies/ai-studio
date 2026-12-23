import React, { useCallback, useEffect, useRef, useState } from "react";
import {
  Accordion,
  AccordionDetails,
  AccordionSummary,
  Alert,
  Box,
  FormControl,
  InputLabel,
  MenuItem,
  Select,
  Tab,
  Tabs,
  Typography,
} from "@mui/material";
import ExpandMoreIcon from "@mui/icons-material/ExpandMore";
import CopyableCode, { CopyableBlock } from "./CopyableCode";
import { errorText } from "../../services/projectsPortalService";

// What users call the sections of a policy.
const SECTIONS = {
  gateway: "gateway address",
  credential: "sign-in",
  models: "models",
  mcp: "MCP servers",
  permissions: "permissions",
  hooks: "hooks",
  client_version: "version",
  telemetry: "telemetry",
  sandbox: "sandbox",
  headers: "request headers",
};

// Warnings that the user should read before using the setup. The others only
// say how the agent differs from the policy.
const IMPORTANT = ["requires", "recommended", "not_enforced"];

const Step = ({ number, title, children }) => (
  <Box sx={{ mt: 2 }}>
    <Typography variant="subtitle2" gutterBottom>
      {number}. {title}
    </Typography>
    {children}
  </Box>
);

const AgentSteps = ({ setup, keyName }) => {
  const important = setup.warnings.filter((w) => IMPORTANT.includes(w.code));
  const differences = setup.warnings.filter((w) => !IMPORTANT.includes(w.code));
  return (
    <>
      {important.map((w) => (
        <Alert key={`${w.field}-${w.message}`} severity="info" sx={{ mt: 1 }}>
          {w.message}
        </Alert>
      ))}
      <Step number={1} title="Add these settings">
        {setup.files.map((f) => (
          <Box key={f.path} sx={{ mb: 1 }}>
            <Typography variant="body2" color="text.secondary" sx={{ mb: 0.5 }}>
              Save as <code>{f.path}</code>. If the file exists, add these settings to it.
            </Typography>
            <CopyableBlock value={f.content} label={f.path} testId="agent-setup-file" />
          </Box>
        ))}
      </Step>
      {setup.sign_in_command && (
        <Step number={2} title="Sign in">
          <Typography variant="body2" color="text.secondary" sx={{ mb: 0.5 }}>
            Run this command once, and choose this project if you are asked.
          </Typography>
          <CopyableCode value={setup.sign_in_command} label="sign-in command" testId="agent-setup-sign-in" />
        </Step>
      )}
      {setup.key_env && (
        <Step number={2} title="Set your key">
          <Typography variant="body2" color="text.secondary">
            Start {setup.name} with <code>{setup.key_env}</code> set to {keyName}. Keep the key in your operating
            system&apos;s keychain or a password manager, never in a repository, a .env file or a shell startup file.
          </Typography>
        </Step>
      )}
      {differences.length > 0 && (
        <Accordion variant="outlined" disableGutters sx={{ mt: 2 }}>
          <AccordionSummary expandIcon={<ExpandMoreIcon />}>
            <Typography variant="body2">About these settings ({differences.length})</Typography>
          </AccordionSummary>
          <AccordionDetails>
            {differences.map((w) => (
              <Typography key={`${w.field}-${w.message}`} variant="body2" sx={{ mb: 1 }}>
                {w.message}
              </Typography>
            ))}
          </AccordionDetails>
        </Accordion>
      )}
    </>
  );
};

/**
 * How to set up each coding agent. load(providerId) returns the setups
 * (services.AgentSetup), and keyName is the key to use where an agent does not
 * sign in, such as "your project key".
 */
const AgentSetup = ({ load, keyName }) => {
  const [setups, setSetups] = useState(null);
  const [error, setError] = useState(null);
  const [agentType, setAgentType] = useState(null);
  const latest = useRef(0);

  // fetchSetups passes what load returns to use, unless a newer call was made.
  const fetchSetups = useCallback(
    async (providerId, use) => {
      latest.current += 1;
      const call = latest.current;
      setError(null);
      try {
        const list = await load(providerId);
        if (call === latest.current) use(list);
      } catch (e) {
        if (call === latest.current) setError(errorText(e, "Could not load the setup"));
      }
    },
    [load]
  );

  useEffect(() => {
    setSetups(null);
    fetchSetups(undefined, (list) => {
      setSetups(list);
      setAgentType(list[0]?.agent_type || null);
    });
    return () => {
      latest.current += 1;
    };
  }, [fetchSetups]);

  // The pick is for this agent only; the others keep theirs.
  const pickProvider = (providerId) =>
    fetchSetups(providerId, (list) => {
      const updated = list.find((s) => s.agent_type === agentType);
      if (updated) setSetups((old) => old.map((s) => (s.agent_type === agentType ? updated : s)));
    });

  if (error && !setups) return <Alert severity="error">{error}</Alert>;
  const setup = setups?.find((s) => s.agent_type === agentType);
  if (!setup) return null;

  const locked = setup.policy?.locked || [];
  return (
    <>
      <Tabs value={agentType} onChange={(_, v) => setAgentType(v)}>
        {setups.map((s) => (
          <Tab key={s.agent_type} value={s.agent_type} label={s.name} />
        ))}
      </Tabs>
      <Alert severity="warning" sx={{ mt: 2 }} data-testid="agent-setup-notice">
        {setup.notice}
      </Alert>
      {setup.policy && (
        <Typography variant="body2" sx={{ mt: 2 }} data-testid="agent-setup-policy">
          These settings follow your organization&apos;s policy {setup.policy.pack_id}, version{" "}
          {setup.policy.pack_version}.
          {locked.length > 0 && ` Do not change: ${locked.map((s) => SECTIONS[s] || s).join(", ")}.`}
        </Typography>
      )}
      {error && (
        <Alert severity="error" sx={{ mt: 2 }}>
          {error}
        </Alert>
      )}
      {setup.unavailable && (
        <Alert severity="info" sx={{ mt: 2 }}>
          {setup.unavailable}
        </Alert>
      )}
      {setup.providers.length > 1 && (
        <FormControl size="small" sx={{ minWidth: 240, mt: 2 }}>
          <InputLabel id="agent-setup-provider">Model provider</InputLabel>
          <Select
            labelId="agent-setup-provider"
            label="Model provider"
            value={setup.provider_id || ""}
            onChange={(e) => pickProvider(e.target.value)}
          >
            {setup.providers.map((p) => (
              <MenuItem key={p.id} value={p.id}>
                {p.name}
              </MenuItem>
            ))}
          </Select>
        </FormControl>
      )}
      {setup.files.length > 0 && <AgentSteps setup={setup} keyName={keyName} />}
    </>
  );
};

export default AgentSetup;
