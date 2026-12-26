import React, { useEffect, useState } from "react";
import {
  Alert,
  Autocomplete,
  Box,
  CircularProgress,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  TextField,
  Typography,
} from "@mui/material";
import apiClient from "../../utils/apiClient";
import { RESOURCE_KIND_LABELS, errorDetail, getEffectivePermissions } from "../../services/agentIdentityService";

// Effective permissions (TAS-84 znqr.25): what this agent may reach when
// it acts for a user. The gateway allows a resource only when the agent's
// App holds it and the user's groups entitle the user to it; anything else
// is refused with subject_not_entitled. The same rule computes this table.
// An agent that is switched off, or a user the Microgateways do not know, is
// refused whatever the grants.

const REFUSED = {
  user_not_entitled: "the user is not entitled",
  agent_suspended: "the agent is switched off",
  subject_not_provisioned: "the user has no linked token identity",
};

// Why an agent is switched off (agent_off).
const AGENT_OFF = {
  suspended: "This agent is suspended.",
  revoked: "This agent is revoked.",
  app_off: "This agent's App is switched off.",
  key_off: "This agent's key is switched off.",
  owner_disabled: "This agent's owner is disabled.",
};

const effectiveText = (p) => (p.effective ? "Allowed" : `Refused: ${REFUSED[p.reason] || p.reason || REFUSED.user_not_entitled}`);

const AgentEffectivePermissions = ({ app }) => {
  const appId = app.id;
  const [users, setUsers] = useState([]);
  const [user, setUser] = useState(null);
  const [result, setResult] = useState(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    apiClient
      .get("/users", { params: { all: true, account_type: "user" } })
      .then((r) =>
        setUsers((r.data?.data || []).map((u) => ({ id: String(u.id), label: u.attributes?.name || u.attributes?.email || `User ${u.id}` })))
      )
      .catch(() => setUsers([]));
  }, []);

  useEffect(() => {
    if (!user) {
      setResult(null);
      return undefined;
    }
    let cancelled = false;
    setLoading(true);
    setError("");
    getEffectivePermissions(appId, user.id)
      .then((r) => !cancelled && setResult(r))
      .catch((e) => {
        if (cancelled) return;
        setResult(null); // of the user picked before
        setError(errorDetail(e, "Failed to load the effective permissions"));
      })
      .finally(() => !cancelled && setLoading(false));
    return () => {
      cancelled = true;
    };
    // Whether the agent is switched off comes with it: read again when the App changes.
  }, [appId, user, app]);

  const permissions = result?.permissions || [];

  return (
    <Box data-testid="agent-effective-permissions">
      <Typography variant="headingMedium" sx={{ mb: 1 }}>
        Effective permissions
      </Typography>
      <Typography variant="bodyMediumDefault" color="text.defaultSubdued" sx={{ mb: 2 }}>
        When this agent acts for a user, it reaches only what its App is granted and the user is entitled to through their groups.
      </Typography>
      <Autocomplete
        options={users}
        value={user}
        onChange={(_e, v) => setUser(v)}
        isOptionEqualToValue={(o, v) => o.id === v.id}
        renderInput={(params) => <TextField {...params} label="Acting for user" />}
        sx={{ maxWidth: 400, mb: 2 }}
        data-testid="effective-permissions-user"
      />
      {error && <Alert severity="error">{error}</Alert>}
      {loading && <CircularProgress size={24} />}
      {result && !loading && (
        <>
          {result.unrestricted && (
            <Alert severity="info" sx={{ mb: 2 }} data-testid="effective-permissions-unrestricted">
              {result.admin
                ? "Unrestricted (admin): admins are entitled to everything, so the agent reaches what its App is granted."
                : "Group-based access is not enabled, so the user is entitled to everything: the agent reaches what its App is granted."}
            </Alert>
          )}
          {result.agent_off && (
            <Alert severity="warning" sx={{ mb: 2 }} data-testid="effective-permissions-off">
              {AGENT_OFF[result.agent_off] || "This agent is switched off."} Microgateways refuse all its calls (agent_suspended).
            </Alert>
          )}
          {!result.linked && (
            <Alert severity="warning" sx={{ mb: 2 }} data-testid="effective-permissions-unlinked">
              This user has no linked token identity. Microgateways refuse this agent's tokens for them (subject_not_provisioned).
            </Alert>
          )}
          {permissions.length === 0 ? (
            <Typography variant="bodyMediumDefault">This agent's App is granted nothing.</Typography>
          ) : (
            <Table size="small" data-testid="effective-permissions-table">
              <TableHead>
                <TableRow>
                  <TableCell>Resource</TableCell>
                  <TableCell>Type</TableCell>
                  <TableCell>User entitled</TableCell>
                  <TableCell>Effective</TableCell>
                </TableRow>
              </TableHead>
              <TableBody>
                {permissions.map((p) => (
                  <TableRow key={`${p.kind}-${p.id}`} data-testid={`effective-${p.kind}-${p.id}`}>
                    <TableCell>{p.name || `#${p.id}`}</TableCell>
                    <TableCell>{RESOURCE_KIND_LABELS[p.kind] || p.kind}</TableCell>
                    <TableCell>{p.entitled ? "Yes" : "No"}</TableCell>
                    <TableCell>{effectiveText(p)}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
          {permissions.some((p) => p.kind === "mcp_server") && (
            <Typography variant="bodySmallDefault" color="text.defaultSubdued" sx={{ mt: 1, display: "block" }}>
              MCP servers are shown for information: their Tyk MCP proxy enforces its own keys.
            </Typography>
          )}
        </>
      )}
    </Box>
  );
};

export default AgentEffectivePermissions;
