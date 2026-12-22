import React, { useCallback, useEffect, useState } from "react";
import {
  Alert,
  Box,
  Button,
  CircularProgress,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  MenuItem,
  Stack,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  TextField,
  Typography,
} from "@mui/material";
import apiClient from "../utils/apiClient";
import Section from "../components/common/Section";
import { apiErrorText } from "../components/token-auth/tokenAuthApi";
import { ContentBox, PrimaryButton, StyledPaper, TitleBox } from "../styles/sharedStyles";

// Settings > Coding agent sign-in (znqr.32, TAS-122): the public OAuth
// client of each coding agent type (Claude Code, Codex, OpenCode, generic),
// its gateway URL, token lifetime and default project, and the policy packs
// assigned to it, Studio-wide or per project. Full administrators, in the
// Enterprise Edition (api/nav.go, routes.js, AdminRoutes.js).

const projectRows = (res) =>
  (res.data?.data || []).map((p) => ({ id: Number(p.id), name: p.attributes?.name || p.name || `#${p.id}` }));

const projectName = (projects, id) => projects.find((p) => p.id === id)?.name || `Project ${id}`;

/** The pack reference as shown: id@version. */
export const packLabel = (policy) => (policy ? `${policy.pack_id}@${policy.pack_version}` : "None");

/** Where the assignment in force comes from. */
const policySource = (a) => {
  if (!a.agent_type) return "The project, for every agent type";
  return a.project_id ? "This agent type in the project" : "This agent type, Studio-wide";
};

const ClientDialog = ({ client, projects, onClose, onSaved }) => {
  const [name, setName] = useState(client.client_name);
  const [uris, setUris] = useState(client.redirect_uris.join("\n"));
  const [ttl, setTtl] = useState(client.token_ttl_seconds);
  const [projectId, setProjectId] = useState(client.default_project_id || 0);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  const save = async () => {
    setBusy(true);
    setError("");
    try {
      await apiClient.put(`/sign-in-clients/${client.agent_type}`, {
        client_name: name,
        redirect_uris: uris.split("\n").map((u) => u.trim()).filter(Boolean),
        token_ttl_seconds: Number(ttl),
        default_project_id: Number(projectId) || 0,
      });
      onSaved();
    } catch (err) {
      setError(apiErrorText(err, "The client could not be saved."));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog open onClose={onClose} fullWidth maxWidth="sm">
      <DialogTitle>Edit {client.client_name}</DialogTitle>
      <DialogContent>
        <Stack spacing={2} sx={{ mt: 1 }}>
          {error && <Alert severity="error">{error}</Alert>}
          <TextField label="Name" value={name} onChange={(e) => setName(e.target.value)} helperText="Shown on the sign-in pages." />
          <TextField
            label="Redirect URIs"
            value={uris}
            onChange={(e) => setUris(e.target.value)}
            multiline
            minRows={3}
            helperText="One per line. Loopback http URIs only; any port matches."
            inputProps={{ "data-testid": "sign-in-client-uris" }}
          />
          <TextField
            type="number"
            label="Access token lifetime (seconds)"
            value={ttl}
            onChange={(e) => setTtl(e.target.value)}
            helperText="300 to 86400. Agents refresh it; a revoked token stays usable on an edge until it expires."
          />
          <TextField
            select
            label="Default project"
            value={projectId}
            onChange={(e) => setProjectId(e.target.value)}
            helperText="Used when the user is a member. Otherwise their only project, or they choose."
          >
            <MenuItem value={0}>None</MenuItem>
            {projects.map((p) => (
              <MenuItem key={p.id} value={p.id}>
                {p.name}
              </MenuItem>
            ))}
          </TextField>
        </Stack>
      </DialogContent>
      <DialogActions>
        <Button onClick={onClose}>Cancel</Button>
        <PrimaryButton onClick={save} disabled={busy}>
          Save
        </PrimaryButton>
      </DialogActions>
    </Dialog>
  );
};

const PolicyDialog = ({ client, projects, onClose, onSaved }) => {
  const [projectId, setProjectId] = useState(0);
  const [packId, setPackId] = useState("");
  const [packs, setPacks] = useState(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  // Read when the dialog opens: the assignment needs the current version.
  useEffect(() => {
    let current = true;
    apiClient
      .get("/policy-packs")
      .then((res) => current && setPacks((res.data?.data || []).filter((p) => p.current_version)))
      .catch((err) => current && setError(apiErrorText(err, "The policy packs could not be loaded.")));
    return () => {
      current = false;
    };
  }, []);
  const pack = (packs || []).find((p) => p.id === packId);

  const save = async () => {
    setBusy(true);
    setError("");
    try {
      const body = { pack_id: pack.id, pack_version: pack.current_version };
      if (Number(projectId)) body.project_id = Number(projectId);
      await apiClient.put(`/sign-in-clients/${client.agent_type}/policies`, body);
      onSaved();
    } catch (err) {
      setError(apiErrorText(err, "The policy pack could not be assigned."));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog open onClose={onClose} fullWidth maxWidth="sm">
      <DialogTitle>Assign a policy pack to {client.client_name}</DialogTitle>
      <DialogContent>
        <Stack spacing={2} sx={{ mt: 1 }}>
          {error && <Alert severity="error">{error}</Alert>}
          <TextField select label="Scope" value={projectId} onChange={(e) => setProjectId(e.target.value)}>
            <MenuItem value={0}>All projects (Studio-wide)</MenuItem>
            {projects.map((p) => (
              <MenuItem key={p.id} value={p.id}>
                {p.name}
              </MenuItem>
            ))}
          </TextField>
          <TextField
            select
            id="sign-in-policy-pack"
            label="Policy pack"
            value={packId}
            onChange={(e) => setPackId(e.target.value)}
            disabled={!packs?.length}
            helperText={packs?.length === 0 ? "No policy pack has a published version yet." : "Published packs, at their current version."}
          >
            {(packs || []).map((p) => (
              <MenuItem key={p.id} value={p.id}>
                {`${p.name} (${p.id}@${p.current_version})`}
              </MenuItem>
            ))}
          </TextField>
          <Typography variant="body2" color="text.secondary">
            Replaces the pack already assigned to the same scope, and follows the pack when a new version is published.
            Tokens issued from now on, refreshes included, carry it.
          </Typography>
        </Stack>
      </DialogContent>
      <DialogActions>
        <Button onClick={onClose}>Cancel</Button>
        <PrimaryButton onClick={save} disabled={busy || !pack}>
          Assign
        </PrimaryButton>
      </DialogActions>
    </Dialog>
  );
};

const SignInClientsSettings = () => {
  const [clients, setClients] = useState(null);
  const [projects, setProjects] = useState([]);
  const [loadError, setLoadError] = useState(null);
  const [message, setMessage] = useState(null);
  const [editing, setEditing] = useState(null);
  const [assigning, setAssigning] = useState(null);

  const load = useCallback(async () => {
    const res = await apiClient.get("/sign-in-clients");
    setClients(res.data?.data || []);
  }, []);

  useEffect(() => {
    load().catch((err) => setLoadError(apiErrorText(err, "Failed to load the sign-in clients.")));
    apiClient
      .get("/projects", { params: { page_size: 100 } })
      .then((res) => setProjects(projectRows(res)))
      .catch(() => setProjects([]));
  }, [load]);

  const removePolicy = async (client, policy) => {
    setMessage(null);
    try {
      const q = policy.project_id ? `?project_id=${policy.project_id}` : "";
      await apiClient.delete(`/sign-in-clients/${client.agent_type}/policies${q}`);
      await load();
    } catch (err) {
      setMessage({ severity: "error", text: apiErrorText(err, "The assignment could not be removed.") });
    }
  };

  const saved = (text) => async () => {
    setEditing(null);
    setAssigning(null);
    await load();
    setMessage({ severity: "success", text });
  };

  if (loadError) return <Alert severity="error">{loadError}</Alert>;
  if (!clients) return <CircularProgress />;

  return (
    <StyledPaper>
      <TitleBox>
        <Typography variant="headingXLarge">Coding agent sign-in</Typography>
      </TitleBox>
      <ContentBox>
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
          Coding agents sign users in with their own login against these clients, one per agent type. Point the agent
          at its gateway URL (for Claude Code, forceLoginGatewayUrl). The tokens are bound to the agent type, the
          project the user picks and the policy pack assigned below.
        </Typography>
        {message && (
          <Alert severity={message.severity} sx={{ mb: 2 }} onClose={() => setMessage(null)}>
            {message.text}
          </Alert>
        )}
        {clients.map((client) => (
          <Section
            key={client.agent_type}
            title={client.client_name}
            description={`Agent type ${client.agent_type}`}
            sx={{ mb: 2 }}
            data-testid={`sign-in-client-${client.slug}`}
            actions={
              <Stack direction="row" spacing={1}>
                <Button onClick={() => setAssigning(client)}>Assign policy pack</Button>
                <Button onClick={() => setEditing(client)}>Edit</Button>
              </Stack>
            }
          >
            <Table size="small">
              <TableBody>
                <TableRow>
                  <TableCell sx={{ width: 220 }}>Gateway URL</TableCell>
                  <TableCell sx={{ wordBreak: "break-all" }} data-testid="sign-in-client-gateway-url">
                    {client.gateway_url}
                  </TableCell>
                </TableRow>
                <TableRow>
                  <TableCell>Client ID</TableCell>
                  <TableCell>{client.client_id}</TableCell>
                </TableRow>
                <TableRow>
                  <TableCell>Access token lifetime</TableCell>
                  <TableCell>{client.token_ttl_seconds} seconds</TableCell>
                </TableRow>
                <TableRow>
                  <TableCell>Default project</TableCell>
                  <TableCell>{client.default_project_id ? projectName(projects, client.default_project_id) : "None"}</TableCell>
                </TableRow>
                <TableRow>
                  <TableCell>Redirect URIs</TableCell>
                  <TableCell sx={{ wordBreak: "break-all" }}>{client.redirect_uris.join(", ")}</TableCell>
                </TableRow>
              </TableBody>
            </Table>
            <Box sx={{ mt: 2 }}>
              <Typography variant="headingSmall" component="h3" sx={{ mb: 1 }}>
                Policy packs
              </Typography>
              {client.effective_policies.length === 0 ? (
                <Typography variant="body2" color="text.secondary" data-testid="sign-in-client-no-policy">
                  None assigned. Tokens carry no managed policy.
                </Typography>
              ) : (
                <Table size="small">
                  <TableHead>
                    <TableRow>
                      <TableCell>Project</TableCell>
                      <TableCell>Pack in force</TableCell>
                      <TableCell>Assigned to</TableCell>
                      <TableCell />
                    </TableRow>
                  </TableHead>
                  <TableBody>
                    {client.effective_policies.map(({ project_id: projectId, assignment }) => (
                      <TableRow key={projectId || 0}>
                        <TableCell>{projectId ? projectName(projects, projectId) : "All other projects"}</TableCell>
                        <TableCell>
                          {packLabel(assignment)}
                          {assignment.invalid && (
                            <Alert severity="warning" sx={{ mt: 1 }}>
                              Invalid: this pack does not exist or has no published version. No policy is in force here.
                              Assign a published pack or remove this one.
                            </Alert>
                          )}
                        </TableCell>
                        <TableCell>{policySource(assignment)}</TableCell>
                        <TableCell align="right">
                          {assignment.agent_type && (
                            <Button size="small" color="error" onClick={() => removePolicy(client, assignment)}>
                              Remove
                            </Button>
                          )}
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              )}
            </Box>
          </Section>
        ))}
      </ContentBox>
      {editing && (
        <ClientDialog client={editing} projects={projects} onClose={() => setEditing(null)} onSaved={saved("Saved.")} />
      )}
      {assigning && (
        <PolicyDialog
          client={assigning}
          projects={projects}
          onClose={() => setAssigning(null)}
          onSaved={saved("Policy pack assigned.")}
        />
      )}
    </StyledPaper>
  );
};

export default SignInClientsSettings;
