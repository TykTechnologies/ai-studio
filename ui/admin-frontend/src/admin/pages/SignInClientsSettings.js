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
  Link,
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
import { Link as RouterLink } from "react-router-dom";
import apiClient from "../utils/apiClient";
import Section from "../components/common/Section";
import { apiErrorText } from "../components/token-auth/tokenAuthApi";
import { teamText } from "../components/agent-policies/assignmentText";
import { fetchTeams } from "../components/agent-policies/useAgentPolicies";
import { ContentBox, PrimaryButton, StyledPaper, TitleBox } from "../styles/sharedStyles";

// Settings > Coding agent sign-in (znqr.32, TAS-122): the public OAuth
// client of each coding agent type (Claude Code, Codex, OpenCode, Grok Build,
// generic),
// its gateway URL, token lifetime and default project, and the policies in
// force for it, which are assigned on the policy's page. Full administrators, in the
// Enterprise Edition (api/nav.go, routes.js, AdminRoutes.js).

const projectRows = (res) =>
  (res.data?.data || []).map((p) => ({ id: Number(p.id), name: p.attributes?.name || p.name || `#${p.id}` }));

const projectName = (projects, id) => projects.find((p) => p.id === id)?.name || `Project ${id}`;

/** The pack reference as shown: id@version. */
export const packLabel = (policy) => (policy ? `${policy.pack_id}@${policy.pack_version}` : "None");

/** Where the assignment in force comes from. */
const policySource = (a) => {
  if (a.group_id) return `The team, priority ${a.priority}`;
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
            helperText="300 to 86400. Agents refresh it. A Microgateway that has lost its connection to AI Studio accepts a revoked token until it expires."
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

const SignInClientsSettings = () => {
  const [clients, setClients] = useState(null);
  const [projects, setProjects] = useState([]);
  const [teams, setTeams] = useState([]);
  const [loadError, setLoadError] = useState(null);
  const [message, setMessage] = useState(null);
  const [editing, setEditing] = useState(null);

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

  const namesTeams = Boolean(clients?.some((c) => c.effective_policies.some((p) => p.assignment.group_id)));
  useEffect(() => {
    if (namesTeams) fetchTeams().then(setTeams, () => {});
  }, [namesTeams]);

  const saved = (text) => async () => {
    setEditing(null);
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
          project the user picks and the policy in force below. Assign policies on{" "}
          <Link component={RouterLink} to="/admin/agent-policies">
            Agent policies
          </Link>
          .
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
              <Button onClick={() => setEditing(client)}>Edit</Button>
            }
          >
            {client.agent_type === "grok_build" && (
              <Alert severity="info" sx={{ mb: 2 }}>
                Used by the tyk-ai command to sign a user in for Grok Build. It does not send Grok Build&apos;s model
                traffic through the gateway.
              </Alert>
            )}
            {["copilot", "gemini_cli"].includes(client.agent_type) && (
              <Alert severity="info" sx={{ mb: 2 }}>
                Used by the tyk-ai command to sign a user in for {client.client_name}, which has no sign-in of its own for
                AI Studio.
              </Alert>
            )}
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
                Policies
              </Typography>
              {client.effective_policies.length === 0 ? (
                <Typography variant="body2" color="text.secondary" data-testid="sign-in-client-no-policy">
                  None assigned. Tokens carry no managed policy.
                </Typography>
              ) : (
                <Table size="small">
                  <TableHead>
                    <TableRow>
                      <TableCell>For</TableCell>
                      <TableCell>Policy in force</TableCell>
                      <TableCell>Assigned to</TableCell>
                    </TableRow>
                  </TableHead>
                  <TableBody>
                    {client.effective_policies.map(({ project_id: projectId, assignment }) => (
                      <TableRow key={assignment.group_id ? `team-${assignment.group_id}` : projectId || 0}>
                        <TableCell>
                          {assignment.group_id && `Members of ${teamText(assignment.group_id, teams)}`}
                          {!assignment.group_id && (projectId ? projectName(projects, projectId) : "All other projects")}
                        </TableCell>
                        <TableCell>
                          <Link component={RouterLink} to={`/admin/agent-policies/${encodeURIComponent(assignment.pack_id)}?tab=assignments`}>
                            {packLabel(assignment)}
                          </Link>
                          {assignment.invalid && (
                            <Alert severity="warning" sx={{ mt: 1 }}>
                              Invalid: this policy does not exist or has no published version. No policy is in force here.
                              Assign a published one instead.
                            </Alert>
                          )}
                        </TableCell>
                        <TableCell>{policySource(assignment)}</TableCell>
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
    </StyledPaper>
  );
};

export default SignInClientsSettings;
