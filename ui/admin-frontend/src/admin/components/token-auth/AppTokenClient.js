import React, { useCallback, useEffect, useState } from "react";
import { Link as RouterLink } from "react-router-dom";
import { Alert, Box, Button, Chip, FormControl, InputLabel, Link, MenuItem, Select, Stack, TextField, Typography } from "@mui/material";
import apiClient from "../../utils/apiClient";
import Section from "../common/Section";
import ConfirmationDialog from "../common/ConfirmationDialog";
import { useIssuerOptions } from "./EndpointTokenAuthSection";
import { apiErrorText } from "./tokenAuthApi";
import TokenClientIdentity, { VisibleValue, isWAGClient } from "./TokenClientIdentity";
import { usePermissions } from "../../context/PermissionsContext";
import { listBindings } from "../../services/agentIdentityService";

// An App's OAuth client (TAS-51): the issuer client it is bound to, so the
// client's access tokens authenticate as the App on Microgateways, and the
// approval of an App auto-provisioned for a client. API:
// /apps/:id/token-binding (GET, PUT, DELETE) and .../approve, .../reject.

export const EMPTY_CLIENT = { issuer_id: "", tenant_id: "", client_id: "" };

const PENDING = "pending";

const toDraft = (b) =>
  b ? { issuer_id: b.issuer_id ?? "", tenant_id: b.tenant_id || "", client_id: b.client_id || "" } : EMPTY_CLIENT;

const trimmed = (d) => ({ issuer_id: d.issuer_id === "" ? "" : Number(d.issuer_id), tenant_id: d.tenant_id.trim(), client_id: d.client_id.trim() });

const isEmpty = (d) => {
  const t = trimmed(d);
  return t.issuer_id === "" && !t.tenant_id && !t.client_id;
};

const sameClient = (a, b) => JSON.stringify(trimmed(a)) === JSON.stringify(trimmed(b));

/** A failed write: its text and, for a client another App holds, that App's id (meta.app_id). */
const writeError = (err, fallback) => ({
  text: apiErrorText(err, fallback),
  appId: err?.response?.data?.errors?.[0]?.meta?.app_id ?? null,
});

/**
 * An App's client binding as form state, for editors that save it with the
 * App (Create included) and for the detail page. On an existing App it
 * loads the stored binding (none is a 404); `ready` turns true once that
 * has finished (always on Create or when inactive, e.g. in the Community
 * Edition). When the load fails, `loadError` holds its text and `save`
 * writes nothing, so the stored binding is never overwritten blind.
 *
 * `save(appId)` binds, changes or (with every field empty) removes the
 * client when the draft differs from the stored one (`changed`), and
 * resolves to null or to the error ({ text, appId }), which `saveError`
 * also holds. Issuer, tenant id and client id are all required.
 */
export const useAppTokenClient = ({ appId, active }) => {
  const [binding, setBinding] = useState(null);
  const [draft, setDraft] = useState(EMPTY_CLIENT);
  const [loadedId, setLoadedId] = useState(null);
  const [loadError, setLoadError] = useState("");
  const [saveError, setSaveError] = useState(null);
  const ready = !active || !appId || loadedId === appId;

  const load = useCallback(() => {
    if (!active || !appId) return () => {};
    let live = true;
    setLoadError("");
    apiClient
      .get(`/apps/${appId}/token-binding`)
      .then((res) => {
        if (!live) return;
        setBinding(res.data?.data || null);
        setDraft(toDraft(res.data?.data));
      })
      .catch((err) => {
        if (!live) return;
        if (err?.response?.status === 404) {
          setBinding(null);
          setDraft(EMPTY_CLIENT);
        } else {
          setLoadError(apiErrorText(err, "Could not load the App's OAuth client."));
        }
      })
      .finally(() => live && setLoadedId(appId));
    return () => {
      live = false;
    };
  }, [active, appId]);

  useEffect(() => load(), [load]);

  const save = useCallback(
    async (targetId) => {
      if (!active || loadError) return null;
      const stored = toDraft(binding);
      if (sameClient(draft, stored)) return null;
      let failure = null;
      if (isEmpty(draft)) {
        try {
          await apiClient.delete(`/apps/${targetId}/token-binding`);
          setBinding(null);
        } catch (err) {
          failure = writeError(err, "the client could not be removed");
        }
      } else {
        const t = trimmed(draft);
        if (t.issuer_id === "" || !t.tenant_id || !t.client_id) {
          failure = { text: "Choose the issuer and enter the tenant id and the client id.", appId: null };
        } else {
          try {
            const res = await apiClient.put(`/apps/${targetId}/token-binding`, t);
            setBinding(res.data?.data || null);
          } catch (err) {
            failure = writeError(err, "the server refused the client");
          }
        }
      }
      setSaveError(failure);
      return failure;
    },
    [active, loadError, binding, draft],
  );

  // changed: the draft differs from the stored client (not yet saved).
  const changed = active && !loadError && !sameClient(draft, toDraft(binding));
  return { binding, draft, setDraft, ready, changed, loadError, saveError, save, reload: load };
};

/** The App holding the client, linked, after a refused binding. */
export const ClientError = ({ error }) =>
  error ? (
    <Alert severity="error" data-testid="token-client-error">
      {error.text}
      {error.appId && (
        <>
          {" "}
          <Link component={RouterLink} to={`/admin/apps/${error.appId}`}>
            Open that App
          </Link>
        </>
      )}
    </Alert>
  ) : null;

const issuerLabel = (i) => (i.enabled ? i.name : `${i.name} (disabled)`);

const DESCRIPTION =
  "Bind an OAuth2 client of an identity provider to this App: Microgateways then accept the client's access tokens as this App on endpoints with token authentication.";

/** The issuer, tenant and client fields. */
const ClientFields = ({ draft, setDraft, disabled, issuers, storedIssuer }) => {
  const options = [...(issuers || [])];
  if (storedIssuer && !options.some((i) => i.id === storedIssuer.id)) options.push(storedIssuer);
  const set = (field) => (e) => setDraft((d) => ({ ...d, [field]: e.target.value }));
  return (
    <Stack spacing={2} sx={{ maxWidth: 560 }}>
      <FormControl fullWidth disabled={disabled}>
        <InputLabel id="token-client-issuer-label">Issuer</InputLabel>
        <Select labelId="token-client-issuer-label" label="Issuer" value={draft.issuer_id} onChange={set("issuer_id")}>
          <MenuItem value="">
            <em>None</em>
          </MenuItem>
          {options.map((i) => (
            <MenuItem key={i.id} value={i.id}>
              {issuerLabel(i)}
            </MenuItem>
          ))}
        </Select>
      </FormControl>
      <TextField
        label="Tenant ID"
        value={draft.tenant_id}
        onChange={set("tenant_id")}
        disabled={disabled}
        helperText="The token's tenant claim (for example Entra's tid). Required."
      />
      <TextField
        label="Client ID"
        value={draft.client_id}
        onChange={set("client_id")}
        disabled={disabled}
        helperText="The token's client id claim (for example azp)."
      />
    </Stack>
  );
};

/**
 * The "OAuth client" section of the App form. `client` is
 * useAppTokenClient's state; the form calls client.save(appId) after the
 * App is saved. Parents render it only in the Enterprise Edition.
 */
export const AppTokenClientSection = ({ client, appId }) => {
  const issuers = useIssuerOptions(!client.loadError);
  const disabled = Boolean(client.loadError) || !client.ready;
  const pending = client.binding?.approval_status === PENDING;
  return (
    <Section title="OAuth client" description={DESCRIPTION} data-testid="token-client-section">
      {client.loadError && (
        <Alert severity="error">{client.loadError} The OAuth client cannot be changed until it loads.</Alert>
      )}
      {pending && (
        <Alert severity="warning" sx={{ mb: 2 }}>
          This App awaits approval for its client.{" "}
          <Link component={RouterLink} to={`/admin/apps/${appId}`}>
            Approve or reject it on the App&apos;s page
          </Link>
          .
        </Alert>
      )}
      <ClientError error={client.saveError} />
      <Box sx={{ mt: 1 }}>
        <ClientFields
          draft={client.draft}
          setDraft={client.setDraft}
          disabled={disabled}
          issuers={issuers}
          storedIssuer={client.binding?.issuer}
        />
        {!isEmpty(client.draft) && (
          <Button sx={{ mt: 1 }} disabled={disabled} onClick={() => client.setDraft(EMPTY_CLIENT)}>
            Remove client
          </Button>
        )}
      </Box>
    </Section>
  );
};

/** Why the App awaits approval. */
const pendingText = (binding, { ids, known }, projectAgent) => {
  if (!binding) {
    // An agent outside a project is here for a client or a SPIFFE ID.
    if (known && !ids.length && !projectAgent)
      return "The identity this agent awaited approval for is no longer pending. Its calls are refused until the agent is approved, which also switches on its key. Review its identity and what it was granted before approving.";
    // Without a client it was registered with one or the other.
    const identity = ids?.length ? `SPIFFE ID ${ids.join(", ")}` : known ? "a generated key" : "a SPIFFE ID or a generated key";
    return `This agent was registered in the portal with ${identity} and awaits approval: its calls are refused until it is approved. Review its identity and what it was granted before approving.`;
  }
  if (!binding.auto_provisioned)
    return `This agent was registered in the portal for the client below and awaits approval: the client authenticates nothing until it is approved. Review what it was granted before approving.`;
  if (isWAGClient(binding))
    return "This agent registered itself with a Workload Authorization Grant and awaits approval: its grants are refused until it is approved. The App's description may hold a name the agent gave itself, which nobody verified: decide by the identity below, and review what it was granted before approving.";
  return `This App was created for the client below from template mappings and awaits approval: the client authenticates nothing until it is approved. Review what it was granted before approving.`;
};

/**
 * The SPIFFE IDs an App awaits approval for: ids is null while they load, []
 * when there are none or they cannot be read (the API decides anyway); known
 * says that they were read.
 */
const usePendingSpiffeIds = (appId, active) => {
  const [state, setState] = useState({ ids: null, known: false });
  useEffect(() => {
    if (!active) {
      setState({ ids: [], known: false });
      return undefined;
    }
    let live = true;
    listBindings(appId)
      .then((list) => live && setState({ ids: list.filter((b) => b.kind === "spiffe" && b.approval_status === PENDING).map((b) => b.value), known: true }))
      .catch(() => live && setState({ ids: [], known: false }));
    return () => {
      live = false;
    };
  }, [appId, active]);
  return state;
};

/** The template Apps' names, each linked; "App N" when it cannot be read. */
const useAppNames = (ids) => {
  const key = (ids || []).join(",");
  const [names, setNames] = useState({});
  useEffect(() => {
    let live = true;
    const list = key ? key.split(",").map(Number) : [];
    Promise.all(
      list.map((id) =>
        apiClient
          .get(`/apps/${id}`)
          .then((res) => [id, res.data?.data?.attributes?.name])
          .catch(() => [id, null]),
      ),
    ).then((pairs) => live && setNames(Object.fromEntries(pairs)));
    return () => {
      live = false;
    };
  }, [key]);
  return names;
};

/**
 * The approval banner of an App awaiting approval: for its client (binding),
 * or an agent registered in the portal with a SPIFFE ID or a generated key
 * (no binding). A project's agent, and one that registered with a Workload
 * Authorization Grant, is kept and revoked when rejected, any other App
 * deleted; onRejected gets whether it was kept. `agent` says that the App is an agent, for the texts.
 * `onAgentPage` leaves out the link to the agent's page.
 */
const PendingBanner = ({ appId, binding, projectAgent, agent = projectAgent, canApprove, canReject, onApproved, onRejected, onAgentPage = false }) => {
  const templates = binding?.provisioned_template_ids || [];
  const names = useAppNames(templates);
  const { isAdmin } = usePermissions();
  const pendingSpiffe = usePendingSpiffeIds(appId, !binding?.auto_provisioned);
  const spiffeIds = pendingSpiffe.ids;
  const wag = isWAGClient(binding);
  // Approving a SPIFFE ID takes an administrator, as adding one does; so does
  // an agent that registered with a Workload Authorization Grant. The server
  // also refuses anyone else an agent whose issuer accepts grants, however it
  // was registered; that is not known here, so its answer is shown.
  const needsAdmin = !isAdmin && (wag || spiffeIds?.length > 0);
  const keptRevoked = projectAgent || wag;
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [confirming, setConfirming] = useState(false);
  const what = agent ? "agent" : "App";

  const act = async (action) => {
    setBusy(true);
    setError("");
    try {
      await apiClient.post(`/apps/${appId}/token-binding/${action}`);
      if (action === "approve") onApproved();
      else onRejected(keptRevoked);
    } catch (err) {
      setError(apiErrorText(err, `The ${what} could not be ${action === "approve" ? "approved" : "rejected"}.`));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Alert severity="warning" data-testid="token-client-pending" sx={{ mb: 2 }}>
      <Typography variant="body2" sx={{ mb: 1 }}>
        {pendingText(binding, pendingSpiffe, projectAgent)}
      </Typography>
      {binding && <TokenClientIdentity client={binding} />}
      {binding?.auto_provisioned ? (
        <>
          <Box sx={{ display: "flex", gap: 1, flexWrap: "wrap", alignItems: "center", mb: 1 }}>
            <Typography variant="body2">Permissions:</Typography>
            {(binding.provisioned_permissions || []).map((p) => (
              <Chip key={p} label={p} size="small" />
            ))}
          </Box>
          <Box sx={{ display: "flex", gap: 1, flexWrap: "wrap", alignItems: "center", mb: 1 }}>
            <Typography variant="body2">Templates:</Typography>
            {templates.map((id) => (
              <Link key={id} component={RouterLink} to={`/admin/apps/${id}`}>
                {names[id] || `App ${id}`}
              </Link>
            ))}
          </Box>
        </>
      ) : (
        !onAgentPage && (
          <Typography variant="body2" sx={{ mb: 1 }}>
            <Link component={RouterLink} to={`/admin/agent-identities/${appId}`}>
              See the agent&apos;s identity
            </Link>
          </Typography>
        )
      )}
      {error && <Typography color="error" variant="body2">{error}</Typography>}
      {canApprove && needsAdmin && (
        <Typography variant="body2" sx={{ mb: 1 }}>
          {wag ? "An administrator must approve an agent that uses Workload Authorization Grants." : "An administrator must approve a SPIFFE ID."}
        </Typography>
      )}
      {(canApprove || canReject) && (
        <Box sx={{ display: "flex", gap: 1 }}>
          {canApprove && (
            <Button variant="contained" size="small" disabled={busy || spiffeIds === null || needsAdmin} onClick={() => act("approve")}>
              Approve
            </Button>
          )}
          {canReject && (
            <Button variant="outlined" color="error" size="small" disabled={busy} onClick={() => setConfirming(true)}>
              Reject
            </Button>
          )}
        </Box>
      )}
      <ConfirmationDialog
        open={confirming}
        title={`Reject this ${what}?`}
        message={
          projectAgent
            ? "Rejecting revokes the agent permanently; its history stays with the project. Its key or client stays refused."
            : wag
            ? "Rejecting revokes the agent permanently. Its client stays refused until the client or the App is removed; the agent can then register again."
            : `Rejecting deletes the ${what}. Its key or client stays refused.`
        }
        buttonLabel={keptRevoked ? "Reject and revoke" : "Reject and delete"}
        onConfirm={() => {
          setConfirming(false);
          act("reject");
        }}
        onCancel={() => setConfirming(false)}
        primaryButtonComponent="danger"
      />
    </Alert>
  );
};

/**
 * The approval banner alone, for the agent's page: of an agent in the token
 * approvals (awaitsTokenApproval). Permissions and callbacks as
 * AppTokenClientPanel's.
 */
export const AgentTokenApproval = ({ appId, ...props }) => {
  const { binding, ready, loadError } = useAppTokenClient({ appId, active: true });
  if (!ready) return null;
  // What awaits approval is not known, so nothing is offered to decide.
  if (loadError)
    return (
      <Alert severity="error" sx={{ mb: 2 }} data-testid="token-client-load-error">
        {loadError}
      </Alert>
    );
  return <PendingBanner appId={appId} binding={binding?.approval_status === PENDING ? binding : null} agent onAgentPage {...props} />;
};

/**
 * The "OAuth client" section of the App detail page: the approval banner of
 * a pending App, and the client, editable in place by App writers. Loads its
 * own data; parents render it only in the Enterprise Edition. Approving needs
 * `canApprove` (apps:publish, as activating an App) and rejecting `canReject`
 * (apps:delete, as the App is deleted). `onApproved` reloads the App (it is
 * now active); `onRejected(kept)` leaves the page (the App is gone), or
 * reloads an agent that was kept (revoked, not deleted).
 * `agent` says that the App is an agent, for the texts.
 * `awaitingPortalApproval` shows the banner for an agent registered in the
 * portal whose SPIFFE ID or generated key awaits approval, or whose pending
 * client is gone. `onApprovalShown(shown)` says whether the banner is there,
 * once that is known.
 */
export const AppTokenClientPanel = ({
  appId,
  canWrite,
  canApprove,
  canReject,
  awaitingPortalApproval = false,
  projectAgent = false,
  agent = projectAgent,
  onApproved,
  onRejected,
  onApprovalShown,
}) => {
  const client = useAppTokenClient({ appId, active: true });
  const issuers = useIssuerOptions(canWrite && !client.loadError);
  const [saved, setSaved] = useState(false);
  const { binding } = client;
  const changed = !sameClient(client.draft, toDraft(binding));
  const pendingClient = binding?.approval_status === PENDING;
  const known = client.ready && !client.loadError;
  const approvalShown = pendingClient || (awaitingPortalApproval && client.ready);
  useEffect(() => {
    if (known) onApprovalShown?.(approvalShown);
  }, [known, approvalShown, onApprovalShown]);

  const save = async () => {
    setSaved(false);
    const failure = await client.save(appId);
    if (!failure) {
      setSaved(true);
      client.reload();
    }
  };

  return (
    <Section title="OAuth client" description={DESCRIPTION} data-testid="token-client-panel">
      {client.loadError && <Alert severity="error">{client.loadError}</Alert>}
      {approvalShown && (
        <PendingBanner
          appId={appId}
          binding={pendingClient ? binding : null}
          projectAgent={projectAgent}
          agent={agent}
          canApprove={canApprove}
          canReject={canReject}
          onApproved={() => {
            client.reload();
            onApproved();
          }}
          onRejected={(kept) => {
            if (kept) client.reload();
            onRejected(kept);
          }}
        />
      )}
      {!canWrite &&
        client.ready &&
        !client.loadError &&
        (binding ? (
          <Typography variant="body2">
            {binding.issuer ? issuerLabel(binding.issuer) : `Issuer ${binding.issuer_id}`}
            {binding.tenant_id && (
              <>
                , tenant <VisibleValue value={binding.tenant_id} />
              </>
            )}
            , client <VisibleValue value={binding.client_id} />
          </Typography>
        ) : (
          <Typography variant="body2" color="text.secondary">
            No OAuth client is bound to this App.
          </Typography>
        ))}
      {canWrite && !client.loadError && (
        <>
          <ClientError error={client.saveError} />
          {saved && !changed && (
            <Alert severity="success" sx={{ mb: 1 }}>
              Saved. Connected edge gateways get it within seconds; no push is needed.
            </Alert>
          )}
          <Box sx={{ mt: 1 }}>
            <ClientFields
              draft={client.draft}
              setDraft={(fn) => {
                setSaved(false);
                client.setDraft(fn);
              }}
              disabled={!client.ready}
              issuers={issuers}
              storedIssuer={binding?.issuer}
            />
            <Box sx={{ display: "flex", gap: 1, mt: 1 }}>
              <Button variant="contained" disabled={!client.ready || !changed} onClick={save}>
                Save client
              </Button>
              {binding && (
                <Button
                  disabled={!client.ready}
                  onClick={() => {
                    setSaved(false);
                    client.setDraft(EMPTY_CLIENT);
                  }}
                >
                  Remove client
                </Button>
              )}
            </Box>
          </Box>
        </>
      )}
    </Section>
  );
};
