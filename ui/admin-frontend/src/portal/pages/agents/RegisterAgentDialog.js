import React, { useEffect, useState } from "react";
import {
  Alert,
  Box,
  Button,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  FormControl,
  FormControlLabel,
  FormHelperText,
  FormLabel,
  IconButton,
  MenuItem,
  Radio,
  RadioGroup,
  TextField,
  Tooltip,
  Typography,
} from "@mui/material";
import ContentCopyIcon from "@mui/icons-material/ContentCopy";
import { errorText, listMyAgentIssuers, registerMyAgent } from "../../services/myAgentsService";
import { listMyProjects } from "../../services/projectsPortalService";

// Register an agent (znqr.70, TAS-132): an agent of the user's own, or one
// in a project they lead, with a generated key (shown once) or an identity
// provider client. Every registration waits for an administrator. A SPIFFE
// ID, and a key for a project's agent, are shown but not available yet.

const STANDALONE = "";

const emptyForm = {
  name: "",
  description: "",
  agent_type: "",
  project: STANDALONE,
  kind: "key",
  issuer_id: "",
  tenant_id: "",
  client_id: "",
};

const RegisterAgentDialog = ({ open, onClose, onRegistered }) => {
  const [form, setForm] = useState(emptyForm);
  const [issuers, setIssuers] = useState([]);
  const [ledProjects, setLedProjects] = useState([]);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState(null);
  // The registration's answer: its key is shown here, once.
  const [done, setDone] = useState(null);
  const [copied, setCopied] = useState(false);

  useEffect(() => {
    if (!open) return undefined;
    let live = true;
    setForm(emptyForm);
    setError(null);
    setDone(null);
    setCopied(false);
    listMyAgentIssuers()
      .then((list) => live && setIssuers(list))
      .catch(() => live && setIssuers([]));
    // The projects the user leads, while their membership is active.
    listMyProjects()
      .then((mine) => {
        if (!live) return;
        setLedProjects(
          (mine || [])
            .filter((mp) => mp.role === "lead" && mp.status === "active")
            .map((mp) => ({ id: mp.project.id, name: mp.project.attributes?.name || `Project ${mp.project.id}` }))
        );
      })
      .catch(() => live && setLedProjects([]));
    return () => {
      live = false;
    };
  }, [open]);

  const set = (key) => (e) => setForm((f) => ({ ...f, [key]: e.target.value }));
  const inProject = form.project !== STANDALONE;
  // What the approvals can accept today (znqr.275 adds the rest).
  const keyAvailable = !inProject;
  const idpAvailable = issuers.length > 0;
  const kindAvailable = form.kind === "key" ? keyAvailable : form.kind === "idp_client" ? idpAvailable : false;
  const idpComplete = form.issuer_id !== "" && form.tenant_id.trim() && form.client_id.trim();
  const canSubmit =
    !saving && form.name.trim() && kindAvailable && (form.kind !== "idp_client" || idpComplete);

  const submit = async () => {
    setSaving(true);
    setError(null);
    const body = {
      name: form.name.trim(),
      description: form.description.trim(),
      agent_type: form.agent_type.trim(),
      identity: { kind: form.kind },
    };
    if (inProject) body.project_id = Number(form.project);
    if (form.kind === "idp_client") {
      body.identity.issuer_id = Number(form.issuer_id);
      body.identity.tenant_id = form.tenant_id.trim();
      body.identity.client_id = form.client_id.trim();
    }
    try {
      const r = await registerMyAgent(body);
      setDone(r);
      onRegistered?.(r);
    } catch (e) {
      setError(errorText(e, "Could not register the agent"));
    } finally {
      setSaving(false);
    }
  };

  const copyKey = async () => {
    try {
      await navigator.clipboard.writeText(done.key.secret);
      setCopied(true);
    } catch {
      setCopied(false);
    }
  };

  if (done) {
    return (
      <Dialog open={open} onClose={onClose} maxWidth="sm" fullWidth>
        <DialogTitle>Agent registered</DialogTitle>
        <DialogContent>
          {done.awaiting_approval && (
            <Alert severity="info" sx={{ mb: 2 }} data-testid="register-agent-awaiting">
              {done.data?.name} awaits an administrator's approval. Its calls are refused until it is approved.
            </Alert>
          )}
          {done.key && (
            <Box data-testid="register-agent-key">
              <Alert severity="warning" sx={{ mb: 2 }}>
                Copy this key now. It is shown only this once and cannot be shown again.
              </Alert>
              <Typography variant="caption" color="text.secondary">
                Key
              </Typography>
              <Box sx={{ display: "flex", alignItems: "center", gap: 1 }}>
                <Typography variant="body2" sx={{ fontFamily: "monospace", wordBreak: "break-all" }}>
                  {done.key.secret}
                </Typography>
                <Tooltip title={copied ? "Copied" : "Copy"}>
                  <IconButton size="small" onClick={copyKey} aria-label="Copy key">
                    <ContentCopyIcon fontSize="small" />
                  </IconButton>
                </Tooltip>
              </Box>
            </Box>
          )}
        </DialogContent>
        <DialogActions>
          <Button onClick={onClose} variant="contained">
            Done
          </Button>
        </DialogActions>
      </Dialog>
    );
  }

  return (
    <Dialog open={open} onClose={saving ? undefined : onClose} maxWidth="sm" fullWidth>
      <DialogTitle>Register an agent</DialogTitle>
      <DialogContent>
        {error && (
          <Alert severity="error" sx={{ mb: 2 }} onClose={() => setError(null)}>
            {error}
          </Alert>
        )}
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
          An administrator approves every agent before it can make calls.
        </Typography>
        <TextField label="Name" value={form.name} onChange={set("name")} fullWidth required margin="dense" />
        <TextField
          label="Description"
          value={form.description}
          onChange={set("description")}
          fullWidth
          margin="dense"
          multiline
          minRows={2}
        />
        <TextField
          label="Agent type"
          value={form.agent_type}
          onChange={set("agent_type")}
          fullWidth
          margin="dense"
          helperText="For example claude_code or support"
        />
        {ledProjects.length > 0 && (
          <TextField
            select
            label="Owner"
            value={form.project}
            onChange={set("project")}
            fullWidth
            margin="dense"
            helperText="An agent of a project you lead gets the project's models and tools, and its allocation."
            inputProps={{ "data-testid": "register-agent-project" }}
          >
            <MenuItem value={STANDALONE}>Me</MenuItem>
            {ledProjects.map((p) => (
              <MenuItem key={p.id} value={String(p.id)}>
                Project {p.name}
              </MenuItem>
            ))}
          </TextField>
        )}
        <FormControl sx={{ mt: 2 }} fullWidth>
          <FormLabel>Identity</FormLabel>
          <RadioGroup value={form.kind} onChange={set("kind")}>
            <FormControlLabel value="key" control={<Radio />} label="Generate a key" disabled={!keyAvailable} />
            {!keyAvailable && (
              <FormHelperText sx={{ mt: -1, ml: 4 }}>
                Not available yet for a project's agent: use an identity provider client.
              </FormHelperText>
            )}
            <FormControlLabel
              value="idp_client"
              control={<Radio />}
              label="Identity provider client"
              disabled={!idpAvailable}
            />
            {!idpAvailable && (
              <FormHelperText sx={{ mt: -1, ml: 4 }}>No identity provider is set up for agents.</FormHelperText>
            )}
            <FormControlLabel value="spiffe" control={<Radio />} label="SPIFFE ID" disabled />
            <FormHelperText sx={{ mt: -1, ml: 4 }}>Not available yet.</FormHelperText>
          </RadioGroup>
        </FormControl>
        {form.kind === "idp_client" && idpAvailable && (
          <Box>
            <TextField
              select
              label="Identity provider"
              value={form.issuer_id}
              onChange={set("issuer_id")}
              fullWidth
              required
              margin="dense"
              inputProps={{ "data-testid": "register-agent-issuer" }}
            >
              {issuers.map((i) => (
                <MenuItem key={i.id} value={String(i.id)}>
                  {i.name}
                </MenuItem>
              ))}
            </TextField>
            <TextField label="Tenant ID" value={form.tenant_id} onChange={set("tenant_id")} fullWidth required margin="dense" />
            <TextField label="Client ID" value={form.client_id} onChange={set("client_id")} fullWidth required margin="dense" />
          </Box>
        )}
      </DialogContent>
      <DialogActions>
        <Button onClick={onClose} disabled={saving}>
          Cancel
        </Button>
        <Button onClick={submit} variant="contained" disabled={!canSubmit}>
          Register
        </Button>
      </DialogActions>
    </Dialog>
  );
};

export default RegisterAgentDialog;
