import React, { useCallback, useEffect, useState } from "react";
import {
  Alert,
  Box,
  Chip,
  IconButton,
  MenuItem,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  TextField,
  Tooltip,
  Typography,
} from "@mui/material";
import DeleteIcon from "@mui/icons-material/Delete";
import apiClient from "../../utils/apiClient";
import ConfirmationDialog from "../common/ConfirmationDialog";
import { VisibleValue } from "../token-auth/TokenClientIdentity";
import { AssuranceHeading, assuranceLevelsText } from "./AssuranceLevels";
import { PrimaryButton } from "../../styles/sharedStyles";
import {
  BINDING_KIND_LABELS,
  CE_BINDING_KINDS,
  ENTERPRISE_BINDING_KINDS,
  ISSUER_BINDING_KINDS,
  createBinding,
  deleteBinding,
  errorDetail,
  listBindings,
} from "../../services/agentIdentityService";

const VALUE_LABELS = {
  key: "Credential ID",
  oauth_client: "OAuth client ID",
  token_subject: "Subject (sub)",
  entra_agent: "Agent object ID",
  cimd: "Client metadata URL",
  spiffe: "SPIFFE ID",
};

/**
 * The identities that resolve to an agent App (GET /apps/:id/bindings),
 * with add and remove. The Community Edition binds the App's key only; the
 * token client is managed on the App page (PUT /apps/:id/token-binding).
 * onChanged is called after a binding was added or removed.
 */
const AgentBindings = ({ app, isEnterprise, canWrite, onChanged = () => {} }) => {
  const kinds = isEnterprise ? ENTERPRISE_BINDING_KINDS : CE_BINDING_KINDS;
  const credentialId = app.attributes.credential_id ? String(app.attributes.credential_id) : "";
  const blank = { kind: "key", issuer_id: "", tenant_id: "", value: credentialId };
  const [bindings, setBindings] = useState([]);
  const [issuers, setIssuers] = useState([]);
  const [form, setForm] = useState(blank);
  const [error, setError] = useState("");
  const [removing, setRemoving] = useState(null);

  const load = useCallback(async () => {
    try {
      setBindings(await listBindings(app.id));
    } catch (e) {
      setError(errorDetail(e, "Failed to load the identity bindings"));
    }
  }, [app.id]);

  // Again when the App changes: suspending or reactivating the agent
  // switches its key.
  useEffect(() => {
    load();
  }, [load, app]);

  useEffect(() => {
    if (!isEnterprise || !canWrite) return;
    apiClient
      .get("/token-auth/issuers")
      .then((r) => setIssuers(r.data?.data || []))
      .catch(() => setIssuers([]));
  }, [isEnterprise, canWrite]);

  const setField = (name) => (e) => {
    const value = e.target.value;
    setForm((f) => (name === "kind" ? { ...blank, kind: value, value: value === "key" ? credentialId : "" } : { ...f, [name]: value }));
  };

  const needsIssuer = ISSUER_BINDING_KINDS.includes(form.kind);
  const canAdd = form.value.trim() !== "" && (!needsIssuer || (form.issuer_id !== "" && form.tenant_id.trim() !== ""));

  const add = async () => {
    setError("");
    try {
      await createBinding(app.id, {
        kind: form.kind,
        value: form.value.trim(),
        ...(needsIssuer ? { issuer_id: Number(form.issuer_id), tenant_id: form.tenant_id.trim() } : {}),
      });
      setForm(blank);
      load();
      onChanged();
    } catch (e) {
      setError(errorDetail(e, "Failed to add the binding"));
    }
  };

  const remove = async () => {
    const b = removing;
    setRemoving(null);
    setError("");
    try {
      await deleteBinding(app.id, b.id);
      load();
      onChanged();
    } catch (e) {
      setError(errorDetail(e, "Failed to remove the binding"));
    }
  };

  return (
    <Box data-testid="agent-bindings">
      <Typography variant="headingMedium" sx={{ mb: 1 }}>
        Identity bindings
      </Typography>
      {error && (
        <Alert severity="error" sx={{ mb: 2 }} onClose={() => setError("")}>
          {error}
        </Alert>
      )}
      <Table size="small" aria-label="Identity bindings">
        <TableHead>
          <TableRow>
            <TableCell>Kind</TableCell>
            <TableCell>Identity</TableCell>
            {isEnterprise && (
              <TableCell>
                <AssuranceHeading />
              </TableCell>
            )}
            <TableCell>Status</TableCell>
            <TableCell />
          </TableRow>
        </TableHead>
        <TableBody>
          {bindings.length === 0 && (
            <TableRow>
              <TableCell colSpan={isEnterprise ? 5 : 4}>No identities are bound to this agent.</TableCell>
            </TableRow>
          )}
          {bindings.map((b) => (
            <TableRow key={b.own_key ? "own-key" : b.id} data-testid={`binding-${b.own_key ? "own-key" : b.id}`}>
              <TableCell>{BINDING_KIND_LABELS[b.kind] || b.kind}</TableCell>
              <TableCell>
                {b.own_key ? "The agent's own key" : <VisibleValue value={b.value} />}
                {b.tenant_id && (
                  <>
                    {" "}
                    (tenant <VisibleValue value={b.tenant_id} />)
                  </>
                )}
                {b.switched_off && <Chip size="small" label="Switched off" sx={{ ml: 1 }} />}
                {!b.tenant_id && ISSUER_BINDING_KINDS.includes(b.kind) && " (no tenant ID: remove it and add it again)"}
              </TableCell>
              {isEnterprise && <TableCell>{assuranceLevelsText(b.assurance_levels)}</TableCell>}
              <TableCell>{b.own_key ? "—" : b.approval_status}</TableCell>
              <TableCell align="right">
                {canWrite && !b.own_key && b.kind !== "token_client" && (
                  <IconButton aria-label={`Remove ${b.value}`} size="small" onClick={() => setRemoving(b)}>
                    <DeleteIcon fontSize="small" />
                  </IconButton>
                )}
                {b.kind === "token_client" && (
                  <Tooltip title="Change the token client on the App page">
                    <Typography variant="bodySmallDefault" color="text.defaultSubdued">
                      On the App page
                    </Typography>
                  </Tooltip>
                )}
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>

      {canWrite && (
        <Box sx={{ display: "flex", flexWrap: "wrap", gap: 2, mt: 2, alignItems: "center" }}>
          <TextField select size="small" label="Kind" value={form.kind} onChange={setField("kind")} sx={{ minWidth: 180 }}>
            {kinds.map((k) => (
              <MenuItem key={k} value={k}>
                {BINDING_KIND_LABELS[k]}
              </MenuItem>
            ))}
          </TextField>
          {needsIssuer && (
            <>
              <TextField select size="small" label="Issuer" value={form.issuer_id} onChange={setField("issuer_id")} sx={{ minWidth: 180 }}>
                {issuers.map((i) => (
                  <MenuItem key={i.id} value={String(i.id)}>
                    {i.name}
                  </MenuItem>
                ))}
              </TextField>
              <TextField
                size="small"
                required
                label="Tenant ID"
                value={form.tenant_id}
                onChange={setField("tenant_id")}
                helperText="As in the token's tenant claim. For Microsoft Entra ID, the directory (tenant) ID."
              />
            </>
          )}
          <TextField
            size="small"
            label={VALUE_LABELS[form.kind]}
            value={form.value}
            onChange={setField("value")}
            disabled={form.kind === "key"}
            helperText={form.kind === "key" && !credentialId ? "This agent has no key" : undefined}
            sx={{ minWidth: 260 }}
          />
          <PrimaryButton variant="contained" onClick={add} disabled={!canAdd}>
            Add binding
          </PrimaryButton>
        </Box>
      )}

      <ConfirmationDialog
        open={Boolean(removing)}
        title="Remove identity binding"
        message={
          removing && (
            <>
              Calls made as <VisibleValue value={removing.value} /> will no longer resolve to this agent.
            </>
          )
        }
        buttonLabel="Remove"
        onConfirm={remove}
        onCancel={() => setRemoving(null)}
      />
    </Box>
  );
};

export default AgentBindings;
