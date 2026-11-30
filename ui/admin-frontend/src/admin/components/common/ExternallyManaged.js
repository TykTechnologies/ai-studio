import React, { useEffect, useState } from "react";
import { Box, Chip, Tooltip, Typography } from "@mui/material";
import { Link } from "react-router-dom";
import WarningBanner from "./WarningBanner";
import Banner from "./Banner";
import pubClient from "../../utils/pubClient";
import cacheService from "../../utils/cacheService";
import { CACHE_KEYS } from "../../utils/constants";

/**
 * Objects applied by external_id (PUT /<type>/by-external-id/{id}, e.g. by
 * an operator) carry a managed_by. The console marks them, warns in their
 * edit forms that the next reconcile may overwrite a change and, when the
 * deployment sets EXTERNALLY_MANAGED_READ_ONLY (externallyManagedReadOnly
 * in /auth/config), offers no edit or delete for them. The API is the same
 * either way. external_id and managed_by are never sent back by the forms.
 */

/** managed_by of a JSON:API item ({ attributes }) or of a flat object. */
export const managedByOf = (item) => item?.attributes?.managed_by || item?.managed_by || "";

/** external_id of a JSON:API item or of a flat object. */
export const externalIdOf = (item) => item?.attributes?.external_id || item?.external_id || "";

/**
 * A loaded object's attributes without external_id, managed_by and
 * resource_version, for a form's state: a form that spreads its state into
 * the PATCH body then cannot send (or clear) them.
 */
export const withoutExternalRef = ({ external_id, managed_by, resource_version, ...rest } = {}) => rest;

export const managedReadOnlyReason = (managedBy) =>
  `Managed by ${managedBy}: read-only in this console. Change it in ${managedBy}.`;

let configRequest = null;

// The bootstrap config, from the cache useConfig fills or fetched once.
const loadFrontendConfig = () => {
  const cached = cacheService.get(CACHE_KEYS.CONFIG);
  if (cached) return Promise.resolve(cached);
  if (!configRequest) {
    configRequest = pubClient
      .get("/auth/config")
      .then((response) => {
        cacheService.set(CACHE_KEYS.CONFIG, response.data);
        return response.data;
      })
      .finally(() => {
        configRequest = null;
      });
  }
  return configRequest;
};

/**
 * Whether the deployment makes managed objects read-only in the console.
 * Only asks for the config when `enabled` (a managed object is on screen),
 * so pages without one fetch nothing. False until known, and on an error:
 * the banner then still warns, and the API is the authority either way.
 */
export const useManagedReadOnly = (enabled = true) => {
  const [readOnly, setReadOnly] = useState(
    () => Boolean(enabled && cacheService.get(CACHE_KEYS.CONFIG)?.externallyManagedReadOnly),
  );
  useEffect(() => {
    if (!enabled) {
      setReadOnly(false);
      return undefined;
    }
    let live = true;
    loadFrontendConfig()
      .then((config) => {
        if (live) setReadOnly(Boolean(config?.externallyManagedReadOnly));
      })
      .catch(() => {
        if (live) setReadOnly(false);
      });
    return () => {
      live = false;
    };
  }, [enabled]);
  return readOnly;
};

/**
 * For a list page: isLocked(item) is true for a managed row when the
 * read-only setting is on.
 */
export const useManagedListLock = (items) => {
  const anyManaged = Array.isArray(items) && items.some((item) => managedByOf(item) !== "");
  const readOnly = useManagedReadOnly(anyManaged);
  const isLocked = React.useCallback((item) => readOnly && managedByOf(item) !== "", [readOnly]);
  return { readOnly, isLocked };
};

// Row actions that change what an apply owns: edit, delete, activate or
// deactivate, a model price's quick update and a catalogue's members.
const LOCKED_ROW_ACTIONS = ["edit", "delete", "toggle", "activate", "deactivate", "update", "add-llm", "remove-llm"];

/**
 * Disables those row actions on locked rows, with the reason as the
 * tooltip. Others (clone, credential approval, price backfill) stay as they
 * are: they create a new object or touch server-owned state.
 */
export const lockRowActions = (actions, isLocked, keys = LOCKED_ROW_ACTIONS) =>
  (actions || []).map((action) => {
    if (!keys.includes(action.key)) return action;
    const own = action.disabled;
    const ownReason = action.disabledReason;
    return {
      ...action,
      disabled: (item) => isLocked(item) || (typeof own === "function" ? own(item) : Boolean(own)),
      disabledReason: (item) =>
        isLocked(item)
          ? managedReadOnlyReason(managedByOf(item))
          : typeof ownReason === "function"
            ? ownReason(item)
            : ownReason,
    };
  });

/** Disables every bulk action while a locked row is selected. */
export const lockBulkActions = (actions, isLocked) =>
  (actions || []).map((action) => {
    const own = action.disabled;
    const ownReason = action.disabledReason;
    const locked = (items) => (items || []).find((item) => isLocked(item));
    return {
      ...action,
      disabled: (items) => Boolean(locked(items)) || (typeof own === "function" ? own(items) : Boolean(own)),
      disabledReason: (items) => {
        const first = locked(items);
        if (first) return `The selection includes externally managed objects (${managedByOf(first)}), which are read-only in this console.`;
        return typeof ownReason === "function" ? ownReason(items) : ownReason;
      },
    };
  });

/** "Externally managed (<managed_by>)"; nothing for an unmanaged object. */
export const ManagedBadge = ({ managedBy, sx = {} }) => {
  if (!managedBy) return null;
  return (
    <Tooltip title="Applied by external_id. Changes made here may be overwritten by the next reconcile.">
      <Chip
        component="span"
        size="small"
        variant="outlined"
        label={`Externally managed (${managedBy})`}
        data-testid="managed-badge"
        sx={{ ml: 1, verticalAlign: "middle", ...sx }}
      />
    </Tooltip>
  );
};

/**
 * Wraps a detail page's edit, delete or activate button: when locked the
 * button is disabled and the tooltip says why. Unlocked, it renders the
 * child unchanged.
 */
export const ManagedLock = ({ locked, managedBy, children }) => {
  if (!locked) return children;
  return (
    <Tooltip title={managedReadOnlyReason(managedBy)}>
      <span data-testid="managed-locked-action">{React.cloneElement(children, { disabled: true })}</span>
    </Tooltip>
  );
};

/**
 * For a detail page: the object's managed_by and external_id, and whether
 * its edit and delete are locked (read-only setting on).
 */
export const useManagedDetail = (item) => {
  const managedBy = managedByOf(item);
  const readOnly = useManagedReadOnly(Boolean(managedBy));
  return { managedBy, externalId: externalIdOf(item), locked: Boolean(managedBy) && readOnly };
};

/** The external_id, read-only, for a detail page; nothing when unset. */
export const ExternalIdField = ({ externalId, label = "External ID" }) => {
  if (!externalId) return null;
  return (
    <Box data-testid="external-id-field" sx={{ display: "flex", gap: 2, alignItems: "baseline", mb: 2 }}>
      <Typography variant="bodyLargeBold" color="text.primary">
        {label}:
      </Typography>
      <Typography
        variant="bodyLargeDefault"
        color="text.primary"
        component="code"
        sx={{ fontFamily: "monospace", wordBreak: "break-all" }}
      >
        {externalId}
      </Typography>
    </Box>
  );
};

/** The warning an edit form shows for a managed object. */
export const ManagedEditBanner = ({ managedBy }) => {
  if (!managedBy) return null;
  return (
    <Box data-testid="managed-edit-banner">
      <WarningBanner
        title={`Externally managed (${managedBy})`}
        message={`This object is managed by ${managedBy}. Changes made here may be overwritten by the next reconcile from ${managedBy}.`}
        showCloseButton={false}
      />
    </Box>
  );
};

/**
 * What an edit route shows instead of the form for a managed object in
 * read-only mode.
 */
export const ManagedReadOnlyNotice = ({ managedBy, backTo, backLabel = "Back to details" }) => (
  <Box sx={{ p: 3 }} data-testid="managed-read-only">
    <Banner
      title={`Externally managed (${managedBy})`}
      message={`This object is managed by ${managedBy} and is read-only in this console. Change it in ${managedBy}.`}
      showCloseButton={false}
      iconName="circle-info"
      iconColor="text.linkDefault"
      borderColor="border.informativeDefaultSubdued"
      backgroundColor="background.surfaceInformativeDefault"
      titleColor="text.default"
    />
    {backTo && (
      <Link to={backTo} data-testid="managed-read-only-back">
        {backLabel}
      </Link>
    )}
  </Box>
);

/**
 * For an edit form: managedBy is the loaded object's managed_by (kept out
 * of the payload). locked means the form must not be offered.
 */
export const useManagedForm = (managedBy) => {
  const readOnly = useManagedReadOnly(Boolean(managedBy));
  return { readOnly, locked: Boolean(managedBy) && readOnly };
};
