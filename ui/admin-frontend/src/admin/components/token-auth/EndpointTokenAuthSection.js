import React, { useCallback, useEffect, useRef, useState } from "react";
import { Link as RouterLink } from "react-router-dom";
import { Alert, Autocomplete, Box, Chip, FormControlLabel, Link, Switch, TextField, Typography } from "@mui/material";
import apiClient from "../../utils/apiClient";
import Section from "../common/Section";
import { FULL_ADMIN } from "../../rbac/permissions";
import { usePermissions } from "../../context/PermissionsContext";
import { apiErrorText } from "./tokenAuthApi";

// Token authentication on a gateway endpoint (TAS-51): an LLM, tool,
// datasource, model router, semantic router or plugin. The API path is
// /{resource}/{id}/token-auth, with resource one of "llms", "tools",
// "datasources", "model-routers", "semantic-routers" or "plugins".

export const EMPTY_TOKEN_AUTH = { enabled: false, issuer_ids: [], allow_app_keys: false };

const SETTINGS_PATH = "/admin/token-authentication";

const normalise = (v) => ({
  enabled: Boolean(v?.enabled),
  issuer_ids: [...(v?.issuer_ids || [])].map(Number).sort((a, b) => a - b),
  allow_app_keys: Boolean(v?.allow_app_keys),
});

const same = (a, b) => JSON.stringify(normalise(a)) === JSON.stringify(normalise(b));

/**
 * The issuer names for the picker (GET /token-auth/issuer-options, open to
 * callers who can write some endpoint). `issuers` is null until loaded and
 * stays null when the caller may not list them (a reader on a detail page),
 * so "no issuers" is only said when there are none.
 */
export const useIssuerOptions = (active = true) => {
  const [issuers, setIssuers] = useState(null);
  useEffect(() => {
    if (!active) return undefined;
    let live = true;
    apiClient
      .get("/token-auth/issuer-options")
      .then((res) => live && setIssuers(res.data?.data || []))
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [active]);
  return issuers;
};

/**
 * Form state for an endpoint's token authentication, for editors that save
 * it with the endpoint (Create included). On Edit it loads the stored value;
 * `ready` turns true once the load has finished (always true on Create or
 * when inactive, e.g. in the Community Edition). When the load fails,
 * `error` holds its text: the section shows it and stays disabled, and
 * `save` writes nothing, so the stored value is never overwritten blind.
 * `issuers` holds the accepted issuers' names from the stored value, for
 * callers who may not list issuers.
 *
 * `save(objectId)` writes the value when it differs from the stored one
 * (from the default on Create) and resolves to null, or to the error text
 * when the write failed.
 */
export const useEndpointTokenAuth = ({ resource, id, active }) => {
  const [value, setValue] = useState(EMPTY_TOKEN_AUTH);
  // The endpoint whose load finished; ready is derived from it, so turning
  // active on (e.g. once a plugin's hooks are known) is not ready at once.
  const [loadedKey, setLoadedKey] = useState(null);
  const [error, setError] = useState("");
  const [issuers, setIssuers] = useState([]);
  const stored = useRef(EMPTY_TOKEN_AUTH);
  const key = `${resource}/${id}`;
  const ready = !active || !id || loadedKey === key;

  useEffect(() => {
    if (!active || !id) return undefined;
    let live = true;
    setError("");
    apiClient
      .get(`/${resource}/${id}/token-auth`)
      .then((res) => {
        if (!live) return;
        const v = normalise(res.data?.data);
        stored.current = v;
        setValue(v);
        setIssuers(res.data?.data?.issuers || []);
      })
      .catch((err) => live && setError(apiErrorText(err, "Could not load token authentication.")))
      .finally(() => live && setLoadedKey(`${resource}/${id}`));
    return () => {
      live = false;
    };
  }, [resource, id, active]);

  const save = useCallback(
    async (objectId) => {
      if (!active || error || same(value, stored.current)) return null;
      try {
        await apiClient.put(`/${resource}/${objectId}/token-auth`, normalise(value));
        stored.current = normalise(value);
        return null;
      } catch (err) {
        return apiErrorText(err, "the server refused it");
      }
    },
    [active, error, resource, value],
  );

  return { value, setValue, ready, error, issuers, save };
};

/**
 * Whether the caller may write an endpoint's token authentication, which
 * follows write on the endpoint in its Workspace: on Edit the stored one
 * (globally for an endpoint without one, e.g. a plugin), on Create the
 * chosen one; with none chosen, whoever may create the endpoint may write
 * it (the landing rule places it where they hold write).
 */
export const useCanWriteEndpointTokenAuth = (permission, { id, storedWorkspaceId = null, chosenWorkspaceId = null }) => {
  const { can, canIn, canAnywhere } = usePermissions();
  const workspaceId = id ? storedWorkspaceId : chosenWorkspaceId;
  if (!canIn) return can(permission);
  if (workspaceId !== null && workspaceId !== undefined) return canIn(workspaceId, permission);
  if (id || !canAnywhere) return can(permission);
  return canAnywhere(permission);
};

/**
 * Everything an endpoint editor needs for its Token authentication section:
 * the form state (useEndpointTokenAuth), the write gate and the section's
 * props. `active` is the Enterprise Edition. Render
 * <EndpointTokenAuthSection {...editor.sectionProps} /> when it is active,
 * include editor.value and editor.ready in the unsaved-changes tracking, and
 * call editor.save(objectId) after the endpoint is saved.
 */
export const useEndpointTokenAuthEditor = ({ resource, id, active, permission, storedWorkspaceId, chosenWorkspaceId }) => {
  const state = useEndpointTokenAuth({ resource, id, active });
  const canWrite = useCanWriteEndpointTokenAuth(permission, { id, storedWorkspaceId, chosenWorkspaceId });
  return {
    ...state,
    sectionProps: {
      value: state.value,
      onChange: state.setValue,
      error: state.error,
      issuers: state.issuers,
      readOnly: !canWrite,
    },
  };
};

const issuerLabel = (i) => (i.enabled ? i.name : `${i.name} (disabled)`);

const NoIssuers = () => {
  const { can } = usePermissions();
  return (
    <Alert severity="info" data-testid="token-auth-no-issuers">
      No token issuers are configured yet.{" "}
      {can(FULL_ADMIN) ? (
        <Link component={RouterLink} to={SETTINGS_PATH}>
          Add one in Settings &gt; Token authentication
        </Link>
      ) : (
        "An administrator adds them in Settings > Token authentication."
      )}
    </Alert>
  );
};

const DESCRIPTION =
  "Microgateways accept access tokens (OAuth2 client credentials) from the chosen identity providers on this endpoint. Each client is bound to an App.";

/**
 * The "Token authentication" section of an endpoint editor. Controlled:
 * the parent holds `value` (useEndpointTokenAuth) and saves it with the
 * endpoint; pass the hook's `error` and `issuers` too. Parents render it
 * only in the Enterprise Edition. Read-only callers do not list issuers:
 * they see the accepted ones named by the stored value.
 */
export const EndpointTokenAuthSection = ({ value, onChange, readOnly = false, error = "", issuers: named = [] }) => {
  const listed = useIssuerOptions(!readOnly && !error);
  const issuers = listed || (readOnly ? named : null);
  const disabled = readOnly || Boolean(error);

  const v = normalise(value);
  const set = (patch) => onChange({ ...v, ...patch });
  const selected = (issuers || []).filter((i) => v.issuer_ids.includes(i.id));

  return (
    <Section title="Token authentication" description={DESCRIPTION} data-testid="token-auth-section">
      {error && (
        <Alert severity="error" data-testid="token-auth-load-error">
          {error} The setting cannot be changed until it loads.
        </Alert>
      )}
      {!error && listed !== null && listed.length === 0 && <NoIssuers />}
      <Box sx={{ display: "flex", flexDirection: "column", gap: 2, mt: 1 }}>
        <FormControlLabel
          control={
            <Switch
              checked={v.enabled}
              disabled={disabled}
              onChange={(e) => set({ enabled: e.target.checked })}
            />
          }
          label="Accept access tokens"
        />
        {v.enabled && (
          <>
            <Autocomplete
              multiple
              disabled={disabled}
              options={issuers || []}
              loading={issuers === null}
              value={selected}
              getOptionLabel={issuerLabel}
              isOptionEqualToValue={(a, b) => a.id === b.id}
              onChange={(_, next) => set({ issuer_ids: next.map((i) => i.id) })}
              renderInput={(params) => (
                <TextField
                  {...params}
                  label="Accepted issuers"
                  helperText="Leave empty to accept every enabled issuer and SPIFFE trust domain. With issuers chosen, only their tokens are accepted, and JWT-SVIDs are refused."
                />
              )}
              sx={{ maxWidth: 560 }}
            />
            <FormControlLabel
              control={
                <Switch
                  checked={v.allow_app_keys}
                  disabled={disabled}
                  onChange={(e) => set({ allow_app_keys: e.target.checked })}
                />
              }
              label="Accept App keys too"
            />
          </>
        )}
      </Box>
    </Section>
  );
};

/**
 * Read-only summary for an endpoint's detail page. Loads its own data;
 * parents render it only in the Enterprise Edition. Callers with
 * `permission` (write on the endpoint) in `workspaceId` (omitted for a
 * global endpoint such as a plugin) are told when no issuer is configured
 * yet; readers skip that call.
 */
export const EndpointTokenAuthSummary = ({ resource, id, permission, workspaceId }) => {
  const { can, canIn } = usePermissions();
  const canEdit = workspaceId !== undefined && canIn ? canIn(workspaceId, permission) : can(permission);
  const issuers = useIssuerOptions(canEdit);
  const [value, setValue] = useState(null);
  const [error, setError] = useState("");

  useEffect(() => {
    if (!id) return undefined;
    let live = true;
    apiClient
      .get(`/${resource}/${id}/token-auth`)
      .then((res) => live && setValue({ ...normalise(res.data?.data), issuers: res.data?.data?.issuers || [] }))
      .catch((err) => live && setError(apiErrorText(err, "Could not load token authentication.")));
    return () => {
      live = false;
    };
  }, [resource, id]);

  // The GET names the accepted issuers, so readers who cannot list issuers
  // still see them.
  const names = (value?.issuer_ids || []).map((iid) => {
    const i = value.issuers.find((x) => x.id === iid);
    return i ? issuerLabel(i) : `Issuer ${iid}`;
  });

  return (
    <Section title="Token authentication" description={DESCRIPTION} data-testid="token-auth-summary">
      {error && <Alert severity="error">{error}</Alert>}
      {issuers !== null && issuers.length === 0 && <NoIssuers />}
      {value && !value.enabled && (
        <Typography variant="body2" color="text.secondary">
          Off: this endpoint does not accept access tokens.
        </Typography>
      )}
      {value?.enabled && (
        <Box sx={{ display: "flex", flexDirection: "column", gap: 1 }}>
          <Typography variant="body2">On: accepts access tokens.</Typography>
          <Box sx={{ display: "flex", alignItems: "center", gap: 1, flexWrap: "wrap" }}>
            <Typography variant="body2" color="text.secondary">
              Accepted issuers:
            </Typography>
            {names.length === 0 ? (
              <Typography variant="body2">Every enabled issuer</Typography>
            ) : (
              names.map((n) => <Chip key={n} label={n} size="small" />)
            )}
          </Box>
          <Typography variant="body2" color="text.secondary">
            App keys: {value.allow_app_keys ? "accepted too" : "refused"}
          </Typography>
        </Box>
      )}
    </Section>
  );
};

export default EndpointTokenAuthSection;
