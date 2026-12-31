import React, { useState, useEffect, useCallback, useMemo, useRef } from "react";
import apiClient, { appToolAPI } from "../../utils/apiClient"; // Import appToolAPI
import focusFirstInvalid from "../../utils/focusFirstInvalid";
import { formatPrivacyLevel } from "../common/privacy/privacyLevels";
import {
  TextField,
  Box,
  Typography,
  Grid,
  Snackbar,
  Alert,
  AccordionSummary,
  AccordionDetails,
  Select,
  MenuItem,
  FormControl,
  InputLabel,
  Switch,
  FormControlLabel,
  Tooltip,
} from "@mui/material";
import { useNavigate, useParams, Link } from "react-router-dom";
import ArrowBackIcon from "@mui/icons-material/ArrowBack";
import ExpandMoreIcon from "@mui/icons-material/ExpandMore";
import InfoOutlinedIcon from "@mui/icons-material/InfoOutlined";
import {
  SecondaryLinkButton,
  SecondaryOutlineButton,
  TitleBox,
  ContentBox,
  PrimaryButton,
  StyledAccordion,
} from "../../styles/sharedStyles";
import EdgeAvailabilitySection from "../common/EdgeAvailabilitySection";
import RelationshipPicker from "../common/relationship-picker";
import { useEdition } from "../../context/EditionContext";
import {
  useUnsavedForm,
  useConfirmNavigation,
  useUnsavedChangesGuard,
} from "../../../components/unsaved-changes";
import { listAll } from "../../utils/listAll";
import AppTeamField from "./AppTeamField";
import BudgetField from "../common/BudgetField";
import BudgetAlertThresholds, { useBudgetAlerts } from "../common/BudgetAlertThresholds";
import { errorDetail } from "../../services/teamBudgetsService";
import { usePermissions } from "../../context/PermissionsContext";
import { P } from "../../rbac/permissions";
import WorkspaceSelect from "../workspaces/WorkspaceSelect";
import { useCanMove, workspaceFieldError } from "../workspaces/workspaceFields";
import NotFound from "../../pages/NotFound";
import { getGuardrailCapability } from "../../services/guardrailCapabilityService";
import ConfirmationDialog from "../common/ConfirmationDialog";
import { AppTokenClientSection, useAppTokenClient } from "../token-auth/AppTokenClient";
import {
  AppTracingSection,
  appTracingFromResponse,
  appTracingToRequest,
  useTracingSettingsVisible,
  validateAppTracing,
} from "../common/TracingSettingsSection";
import {
  ManagedEditBanner,
  ManagedReadOnlyNotice,
  useManagedForm,
  withoutExternalRef,
} from "../common/ExternallyManaged";
import AgentFields from "../agent-identities/AgentFields";
import { AppProjectField, ManagedByProjectBanner, isMemberApp, useCanPinApp } from "./AppProject";

// The app stores relationships as id arrays (llm_ids, datasource_ids,
// tool_ids, plugin resource instance ids) and the API payload keeps that
// shape. The RelationshipPicker works on full items, so these two helpers
// translate at the edge: ids -> items for `value`, items -> ids on change. An
// id whose object is not in the loaded list (deleted, or the list has not
// arrived yet) is kept as a placeholder so saving never silently drops it.
const itemsForIds = (ids, list, idOf, placeholder) =>
  (ids || []).map((id) => {
    const found = (list || []).find((item) => String(idOf(item)) === String(id));
    return found || placeholder(id);
  });

const jsonApiName = (item) => item?.attributes?.name ?? String(item?.id ?? "");

// resourceKey identifies an app's tools, datasources and plugin resource
// selections, order-free, to tell whether a save changes them.
const resourceKey = (toolIds, datasourceIds, pluginSelections) =>
  JSON.stringify({
    t: [...(toolIds || [])].map(String).sort(),
    d: [...(datasourceIds || [])].map(String).sort(),
    p: Object.keys(pluginSelections || {})
      .sort()
      .map((k) => [k, [...(pluginSelections[k] || [])].map(String).sort()])
      .filter(([, ids]) => ids.length > 0),
  });

/**
 * The create and edit form of an App. With kind "agent" it creates an agent
 * App (/admin/agent-identities/new); an App loaded for editing says itself
 * whether it is one.
 */
const AppForm = ({ kind = "app" }) => {
  const [app, setApp] = useState({
    kind,
    name: "",
    description: "",
    user_id: "",
    llm_ids: [],
    datasource_ids: [],
    tool_ids: [], // Added for tools
    model_router_ids: [],
    semantic_router_ids: [],
    monthly_budget: null,
    budget_start_date: null,
    budget_period: "", // "" (Default) on a new App: its team's period, else monthly
    team_id: null, // Enterprise team budgets; null = owner's budget team
    namespace: "", // Added for edge availability
    metadata: {}, // Added for custom metadata
    workspace_id: null, // Enterprise: the Workspace it lives in (landing rule when null)
  });
  // The stored Workspace of the App being edited: a different workspace_id
  // on save is a move.
  const [originalWorkspaceId, setOriginalWorkspaceId] = useState(null);
  // Projects (Enterprise): the stored pin ("Charge to project"), sent only
  // when it changes, and whether this is a member App (its managed fields
  // change only through its project).
  const [originalProjectId, setOriginalProjectId] = useState(null);
  const [projectAttrs, setProjectAttrs] = useState({});
  const [workspaceError, setWorkspaceError] = useState("");
  const canMove = useCanMove(P.APPS_WRITE);
  // An App in another Workspace (or deleted) answers 404: the form shows the
  // standard not-found panel instead of an empty form.
  const [notFound, setNotFound] = useState(false);
  const [metadataJSON, setMetadataJSON] = useState("{}"); // JSON string for editor
  // Agent tracing overrides (Enterprise), edited apart from the App and sent
  // only while the section is shown; omitted, the server keeps them.
  const [tracing, setTracing] = useState(() => appTracingFromResponse(null));
  const tracingVisible = useTracingSettingsVisible();
  const [metadataError, setMetadataError] = useState("");
  const [managedBy, setManagedBy] = useState("");
  const { locked: managedLocked } = useManagedForm(managedBy);
  const [credential, setCredential] = useState(null);
  const [users, setUsers] = useState([]);
  const [llms, setLLMs] = useState([]);
  const [datasources, setDatasources] = useState([]);
  const [availableTools, setAvailableTools] = useState([]);
  const [modelRouters, setModelRouters] = useState([]);
  const [semanticRouters, setSemanticRouters] = useState([]);
  const [pluginResourceTypes, setPluginResourceTypes] = useState([]);
  const [pluginResourceInstances, setPluginResourceInstances] = useState({}); // { "pluginId:slug": [...instances] }
  const [pluginResourceSelections, setPluginResourceSelections] = useState({}); // { "pluginId:slug": [...selectedIds] }
  const [loaded, setLoaded] = useState(false);
  // The guardrail capability reset (features/GuardrailExceptions.md): a
  // change to an app's tools, datasources or plugin resources by someone who
  // is not a full administrator clears its attested capability, so its
  // softened guardrail exceptions may block again. Warned about before the
  // save, when the app has one and a guardrail applies to it.
  const { isFullAdmin, can } = usePermissions();
  // Plugins are global: someone with only a Workspace role cannot list plugin
  // resource types, so the calls are skipped and the section stays hidden.
  // The selections loaded with the App are still sent on save, unchanged.
  const canReadPlugins = can(P.PLUGINS_READ);
  const loadedResources = useRef(null);
  const [capability, setCapability] = useState(null);
  const [resetConfirm, setResetConfirm] = useState(null);
  const [errors, setErrors] = useState({});
  const [snackbar, setSnackbar] = useState({
    open: false,
    message: "",
    severity: "success",
  });
  const navigate = useNavigate();
  const { id } = useParams();
  const { isEnterprise } = useEdition(); // Get edition info
  const memberApp = isMemberApp(projectAttrs);
  const isAgent = app.kind === "agent";
  // Creating an agent starts from the Agents page and returns there.
  const listPath = !id && isAgent ? "/admin/agent-identities" : "/admin/apps";
  const [storedAssurance, setStoredAssurance] = useState("");
  const canPin = useCanPinApp(app.workspace_id ?? originalWorkspaceId);

  // The App's OAuth client (Enterprise), saved right after the App.
  const tokenClient = useAppTokenClient({ appId: id, active: isEnterprise });
  // The budget's alert thresholds, saved right after the App. A member App
  // has those of its project membership.
  const alerts = useBudgetAlerts(id && loaded && isEnterprise && !memberApp ? `/apps/${id}` : "");
  const showAlerts = alerts.applied && app.monthly_budget !== null && app.monthly_budget !== undefined;
  const alertsDirty = showAlerts && alerts.dirty;
  // Unsaved-changes tracking over every field the form saves. The credential
  // "Active" switch is deliberately absent: it PATCHes on click and is
  // labelled as such, so it must never make the form look dirty.
  const dirtyValues = useMemo(
    () => ({ app, metadataJSON, pluginResourceSelections, alertsDirty }),
    [app, metadataJSON, pluginResourceSelections, alertsDirty],
  );
  const { markSaved } = useUnsavedForm(dirtyValues, { ready: !id || loaded });
  // The client has its own guard: it stays dirty until the client is saved,
  // even after the App itself was (a refused client on Edit).
  useUnsavedChangesGuard(tokenClient.ready && tokenClient.changed);
  const confirmNavigation = useConfirmNavigation();
  const handleCancel = () => confirmNavigation(() => navigate(listPath));

  const fetchCredential = useCallback(async (credentialId) => {
    try {
      const response = await apiClient.get(`/credentials/${credentialId}`);
      setCredential(response.data.data); // Store the full data object
    } catch (error) {
      console.error("Error fetching credential", error);
    }
  }, []);

  const fetchApp = useCallback(async () => {
    try {
      const response = await apiClient.get(`/apps/${id}`);
      const loaded = response.data.data.attributes;
      // external_id and managed_by stay out of the form state (and so out
      // of the PATCH body).
      const appData = withoutExternalRef(loaded);
      setManagedBy(loaded.managed_by || "");
      // Governance flags are raised by governance plugins and shown on the
      // App details page; the server keeps them whatever the form sends.
      const { governance_flags: _flags, ...metadata } = appData.metadata || {};
      setApp({
        ...appData,
        llm_ids: Array.isArray(appData.llm_ids)
          ? appData.llm_ids.map(String)
          : [],
        datasource_ids: Array.isArray(appData.datasource_ids)
          ? appData.datasource_ids.map(String)
          : [],
        tool_ids: Array.isArray(appData.tool_ids)
          ? appData.tool_ids.map(String)
          : [],
        model_router_ids: Array.isArray(appData.model_router_ids)
          ? appData.model_router_ids.map(String)
          : [],
        semantic_router_ids: Array.isArray(appData.semantic_router_ids)
          ? appData.semantic_router_ids.map(String)
          : [],
        namespace: appData.namespace || "",
        team_id: appData.team_id ?? null,
        metadata: metadata,
        workspace_id: appData.workspace_id ?? null,
      });
      setStoredAssurance(appData.min_assurance || "");
      setOriginalWorkspaceId(appData.workspace_id ?? null);
      setOriginalProjectId(appData.project_id ?? null);
      setProjectAttrs({
        project_id: appData.project_id ?? null,
        budget_code: appData.budget_code || "",
        managed_by_project: appData.managed_by_project === true,
      });
      setMetadataJSON(JSON.stringify(metadata, null, 2));
      setTracing(appTracingFromResponse(appData.tracing));

      // Load plugin resource selections from app response
      const selections = {};
      if (Array.isArray(appData.plugin_resources)) {
        for (const pr of appData.plugin_resources) {
          selections[`${pr.plugin_id}:${pr.resource_type_slug}`] =
            pr.instance_ids || [];
        }
        setPluginResourceSelections(selections);
      }
      loadedResources.current = resourceKey(
        (appData.tool_ids || []).map(String),
        (appData.datasource_ids || []).map(String),
        selections
      );

      if (appData.credential_id) {
        fetchCredential(appData.credential_id);
      }
    } catch (error) {
      console.error("Error fetching app", error);
      if (error?.response?.status === 404) {
        setNotFound(true);
        return;
      }
      setSnackbar({
        open: true,
        message: "Failed to fetch app details",
        severity: "error",
      });
    } finally {
      setLoaded(true);
    }
  }, [id, fetchCredential]);

  const fetchPluginResourceTypes = async () => {
    if (!canReadPlugins) return;
    try {
      const response = await apiClient.get("/plugin-resource-types");
      const types = response.data.data || [];
      setPluginResourceTypes(types);

      // Fetch instances for each type
      for (const rt of types) {
        try {
          const instancesResp = await apiClient.get(
            `/plugin-resource-types/${rt.plugin_id}/${rt.slug}/instances`,
          );
          // TODO: this endpoint needs to be created — for now plugin RPC via the
          // existing Call mechanism will be used by the platform later.
          // Placeholder: store empty until endpoint is wired
          if (instancesResp.data && instancesResp.data.data) {
            setPluginResourceInstances((prev) => ({
              ...prev,
              [`${rt.plugin_id}:${rt.slug}`]: instancesResp.data.data,
            }));
          }
        } catch {
          // Instance fetch may not be available yet
        }
      }
    } catch {
      // Plugin resource types not available — that's fine
    }
  };

  useEffect(() => {
    fetchUsers();
    fetchLLMs();
    fetchDatasources();
    fetchTools();
    fetchModelRouters();
    fetchSemanticRouters();
    fetchPluginResourceTypes();
    if (id) {
      fetchApp();
    }
  }, [id, fetchApp]);

  // fetchApp is now defined using useCallback above

  const handleCredentialActiveToggle = async (event) => {
    const newActiveState = event.target.checked;

    try {
      const credentialInput = {
        data: {
          type: "credentials",
          attributes: {
            active: newActiveState,
          },
        },
      };

      await apiClient.patch(`/credentials/${credential.id}`, credentialInput);

      setCredential((prevState) => ({
        ...prevState,
        attributes: {
          ...prevState.attributes,
          active: newActiveState,
        },
      }));

      setSnackbar({
        open: true,
        message: `Credential ${newActiveState ? "activated" : "deactivated"} successfully`,
        severity: "success",
      });
    } catch (error) {
      console.error("Error updating credential active state", error);
      setSnackbar({
        open: true,
        message: errorDetail(error, "Failed to update credential state. Please try again."),
        severity: "error",
      });
    }
  };

  const fetchUsers = async () => {
    try {
      const response = await listAll(apiClient, "/users");
      setUsers(response.data.data || []);
    } catch (error) {
      console.error("Error fetching users", error);
    }
  };

  const fetchLLMs = async () => {
    try {
      const response = await listAll(apiClient, "/llms");
      setLLMs(response.data.data || []);
    } catch (error) {
      console.error("Error fetching LLMs", error);
    }
  };

  const fetchDatasources = async () => {
    try {
      const response = await listAll(apiClient, "/datasources");
      setDatasources(response.data.data || []);
    } catch (error) {
      console.error("Error fetching datasources", error);
    }
  };

  const fetchTools = async () => {
    try {
      const response = await appToolAPI.listAvailableTools();
      setAvailableTools(response.data.data || []);
    } catch (error) {
      console.error("Error fetching tools", error);
    }
  };

  // Model routers are Enterprise; the endpoint is absent on Community
  // Edition, so a failure just leaves the list empty.
  const fetchModelRouters = async () => {
    try {
      const response = await listAll(apiClient, "/model-routers");
      setModelRouters(response.data.data || []);
    } catch (error) {
      setModelRouters([]);
    }
  };

  // Semantic routers are Enterprise too; same fallback.
  const fetchSemanticRouters = async () => {
    try {
      const response = await listAll(apiClient, "/semantic-routers");
      setSemanticRouters(response.data.data || []);
    } catch (error) {
      setSemanticRouters([]);
    }
  };

  const handleChange = (e) => {
    const { name, value } = e.target;
    setApp({ ...app, [name]: value });
  };

  // null is "no limit" (or, on a new App, the default); 0 is a budget of 0.
  const handleBudgetChange = (value) => {
    setApp(prev => ({
      ...prev,
      monthly_budget: value,
      budget_start_date: value !== null ? prev.budget_start_date || new Date().toISOString() : null
    }));
  };

  const handleBudgetPeriodChange = (value) => {
    setApp(prev => ({ ...prev, budget_period: value }));
  };

  const handleBudgetStartDateChange = (e) => {
    const value = e.target.value ? new Date(e.target.value).toISOString() : null;
    setApp(prev => ({ ...prev, budget_start_date: value }));
  };

  // A RelationshipPicker hands back the full selected items; the form keeps
  // the id array the API expects.
  const handleRelationshipChange = (name) => (items) => {
    setApp((prev) => ({ ...prev, [name]: items.map((item) => String(item.id)) }));
  };

  const selectedLLMs = useMemo(
    () => itemsForIds(app.llm_ids, llms, (l) => l.id, (id) => ({ id, attributes: { name: String(id) } })),
    [app.llm_ids, llms],
  );
  const selectedDatasources = useMemo(
    () => itemsForIds(app.datasource_ids, datasources, (d) => d.id, (id) => ({ id, attributes: { name: String(id) } })),
    [app.datasource_ids, datasources],
  );
  const grantableTools = useMemo(
    () => availableTools.filter((t) => t.attributes?.app_grantable !== false),
    [availableTools],
  );
  const selectedTools = useMemo(
    () => itemsForIds(app.tool_ids, availableTools, (t) => t.id, (id) => ({ id, attributes: { name: String(id) } })),
    [app.tool_ids, availableTools],
  );
  const selectedModelRouters = useMemo(
    () => itemsForIds(app.model_router_ids, modelRouters, (r) => r.id, (id) => ({ id, attributes: { name: String(id) } })),
    [app.model_router_ids, modelRouters],
  );
  const selectedSemanticRouters = useMemo(
    () => itemsForIds(app.semantic_router_ids, semanticRouters, (r) => r.id, (id) => ({ id, attributes: { name: String(id) } })),
    [app.semantic_router_ids, semanticRouters],
  );

  const handleNamespaceChange = (namespaces) => {
    // Convert array to comma-delimited string, or empty string for global
    const namespaceString = Array.isArray(namespaces) ? namespaces.join(', ') : namespaces;
    setApp({ ...app, namespace: namespaceString });
  };

  const validateForm = () => {
    const newErrors = {};
    if (!app.name.trim()) newErrors.name = "Name is required";
    if (!app.user_id) newErrors.user_id = isAgent ? "Owner is required" : "User ID is required";
    if (tracingVisible) Object.assign(newErrors, validateAppTracing(tracing));
    if (showAlerts && alerts.error) newErrors.alert_thresholds = alerts.error;
    setErrors(newErrors);
    return Object.keys(newErrors).length === 0;
  };

  useEffect(() => {
    if (!id || isFullAdmin) return undefined;
    let cancelled = false;
    getGuardrailCapability(id)
      .then((cap) => {
        if (!cancelled) setCapability(cap || null);
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [id, isFullAdmin]);

  // resetsCapability: saving now would clear the app's attested guardrail
  // capability (the server does it; this only warns).
  const resetsCapability = () =>
    Boolean(
      id &&
        !isFullAdmin &&
        capability?.value &&
        capability?.guardrails_apply &&
        loadedResources.current !== null &&
        loadedResources.current !== resourceKey(app.tool_ids, app.datasource_ids, pluginResourceSelections)
    );

  const saveApp = async (appData) => {
    try {
      let response;
      if (id) {
        response = await apiClient.patch(`/apps/${id}`, appData);
      } else {
        response = await apiClient.post("/apps", appData);
      }

      // The OAuth client is saved once the App exists. When it is refused
      // (for example a client another App holds), Edit stays to show why;
      // Create opens the new App, where the client can be bound.
      const appId = id || response?.data?.data?.id;
      const clientError = appId ? await tokenClient.save(appId) : null;
      markSaved();
      if (clientError) {
        const message = `${id ? "App updated" : isAgent ? "Agent created" : "App created"}, but the OAuth client was not saved: ${clientError.text}`;
        if (id) {
          setSnackbar({ open: true, message, severity: "warning" });
        } else {
          // The App page: its token client panel is where to bind it.
          navigate(`/admin/apps/${appId}`, { state: { snackbar: { message, severity: "warning" } } });
        }
        return;
      }
      const alertsError = showAlerts ? await alerts.save() : null;
      if (alertsError) {
        setSnackbar({ open: true, message: `App updated, but the budget's alert thresholds were not saved: ${alertsError}`, severity: "warning" });
        return;
      }
      const reset = Boolean(response?.data?.data?.attributes?.guardrail_capability_reset);
      if (!id && isAgent) {
        // Its page is where identities are bound, which it needs to be called.
        navigate(`/admin/agent-identities/${appId}`, {
          state: { snackbar: { message: "Agent created successfully", severity: "success" } },
        });
        return;
      }
      navigate("/admin/apps", {
        state: {
          snackbar: reset
            ? {
                message:
                  "App updated. Its tools or resources changed, so its guardrail capability was reset to not attested until a full administrator attests it again; guardrail exceptions softened for it may block again.",
                severity: "warning",
              }
            : { message: id ? "App updated successfully" : "App created successfully", severity: "success" },
        },
      });
    } catch (error) {
      console.error("Error saving app", error);
      const wsError = workspaceFieldError(error);
      if (wsError) {
        setWorkspaceError(wsError);
        setSnackbar({ open: true, message: wsError, severity: "error" });
        return;
      }
      setSnackbar({
        open: true,
        // A refused team allocation explains itself (400 with the reason).
        message: errorDetail(error, `Failed to save ${isAgent ? "agent" : "app"}. Please try again.`),
        severity: "error",
        // One that names Microgateways to upgrade (409 with edges) stays
        // until it is closed.
        keepOpen: Array.isArray(error?.response?.data?.edges),
      });
    }
  };

  const handleSubmit = async (e) => {
    e.preventDefault();
    if (!validateForm()) {
      focusFirstInvalid(e.currentTarget);
      return;
    }

    // Parse metadata JSON
    let parsedMetadata = {};
    if (metadataJSON.trim()) {
      try {
        parsedMetadata = JSON.parse(metadataJSON);
      } catch (err) {
        setSnackbar({
          open: true,
          message: "Invalid JSON in metadata field",
          severity: "error",
        });
        return;
      }
    }

    // Build plugin resource selections for API
    const pluginResourcesPayload = Object.entries(pluginResourceSelections)
      .filter(([, ids]) => ids.length > 0)
      .map(([key, ids]) => {
        const [pluginId, slug] = key.split(":");
        return {
          plugin_id: parseInt(pluginId, 10),
          resource_type_slug: slug,
          instance_ids: ids,
        };
      });

    // team_id null keeps the resolved team. workspace_id is sent only to
    // choose one (create) or to move (edit).
    const {
      tracing: _storedTracing,
      workspace_id: workspaceId,
      project_id: projectId,
      budget_code: _budgetCode,
      managed_by_project: _managedByProject,
      kind: appKind,
      agent_type: agentType,
      min_assurance: minAssurance,
      // Changed on the agent's own page only.
      may_assert_subject: _mayAssertSubject,
      assert_subject_pattern: _assertSubjectPattern,
      ...appFields
    } = app;
    // Only an agent App may carry the agent fields. kind is set on create.
    const agentAttrs = isAgent
      ? {
          ...(!id && { kind: appKind }),
          agent_type: (agentType || "").trim(),
          ...((isEnterprise || storedAssurance) && { min_assurance: minAssurance || "" }),
        }
      : {};
    // project_id is sent only to pin, re-pin or unpin (null): never for a
    // member App, whose project cannot change.
    const projectAttr =
      canPin && !memberApp && (projectId ?? null) !== (originalProjectId ?? null)
        ? { project_id: projectId ?? null }
        : {};
    const workspaceAttr =
      workspaceId !== null && workspaceId !== undefined && (!id || Number(workspaceId) !== Number(originalWorkspaceId))
        ? { workspace_id: Number(workspaceId) }
        : {};
    const appPayload = {
      ...appFields,
      ...agentAttrs,
      ...workspaceAttr,
      ...projectAttr,
      user_id: parseInt(app.user_id, 10),
      llm_ids: app.llm_ids.map((id) => parseInt(id, 10)),
      datasource_ids: app.datasource_ids.map((id) => parseInt(id, 10)),
      tool_ids: app.tool_ids.map((id) => parseInt(id, 10)),
      model_router_ids: app.model_router_ids.map((id) => parseInt(id, 10)),
      semantic_router_ids: (app.semantic_router_ids || []).map((id) => parseInt(id, 10)),
      metadata: parsedMetadata,
      ...(pluginResourcesPayload.length > 0 && {
        plugin_resources: pluginResourcesPayload,
      }),
      ...(tracingVisible && { tracing: appTracingToRequest(tracing) }),
    };

    const appData = {
      data: {
        type: "apps",
        attributes: appPayload,
      },
    };

    if (resetsCapability()) {
      setResetConfirm(appData);
      return;
    }
    await saveApp(appData);
  };

  const handleCloseSnackbar = (event, reason) => {
    if (reason === "clickaway") {
      return;
    }
    setSnackbar({ ...snackbar, open: false });
  };

  if (notFound) return <NotFound />;
  if (managedLocked) {
    return <ManagedReadOnlyNotice managedBy={managedBy} backTo={`/admin/apps/${id}`} />;
  }

  return (
    <>
      <TitleBox top="var(--studio-header-height)">
        <Typography variant="headingXLarge">{id ? "Edit app" : isAgent ? "Add agent" : "Add app"}</Typography>
        <SecondaryLinkButton
          startIcon={<ArrowBackIcon />}
          component={Link}
          to={listPath}
          color="inherit"
        >
          {!id && isAgent ? "Back to agent identities" : "Back to apps"}
        </SecondaryLinkButton>
      </TitleBox>
      <Box sx={{ p: 3 }}>
        <Typography variant="bodyLargeDefault" color="text.defaultSubdued">
          {!id && isAgent
            ? "An agent is an automated client with its own identity, access and budget. Its owner is the user responsible for it. Once it is created, bind the identities it calls with (keys, tokens, workload IDs) on its page."
            : "Apps are used to grant developers direct access to model providers and data sources in the AI Portal. With active credentials, an app can use the gateway API to work directly with model providers or access the data source API to search through data. You can create apps for specific developers or set up catalogs so they can request access and customize their setup."}
        </Typography>  
      </Box>
      <ContentBox>
        <Box component="form" onSubmit={handleSubmit}>
          <ManagedEditBanner managedBy={managedBy} />
          <ManagedByProjectBanner attributes={projectAttrs} />
          <Grid container spacing={3}>
            <Grid item xs={12}>
              <TextField
                fullWidth
                label="Name"
                name="name"
                value={app.name}
                onChange={handleChange}
                error={!!errors.name}
                helperText={errors.name}
                disabled={memberApp}
                required
              />
            </Grid>
            <Grid item xs={12}>
              <TextField
                fullWidth
                label="Description"
                name="description"
                value={app.description}
                onChange={handleChange}
                multiline
                rows={4}
              />
            </Grid>
            <Grid item xs={12}>
              <FormControl fullWidth required error={!!errors.user_id}>
                <InputLabel id="appform-user-label">{isAgent ? "Owner" : "User"}</InputLabel>
                <Select
                  labelId="appform-user-label"
                  name="user_id"
                  value={app.user_id}
                  onChange={handleChange}
                  disabled={memberApp}
                >
                  {users.map((user) => (
                    <MenuItem key={user.id} value={user.id}>
                      {user.attributes.name}
                    </MenuItem>
                  ))}
                </Select>
                {errors.user_id && (
                  <Typography color="error">{errors.user_id}</Typography>
                )}
              </FormControl>
            </Grid>
            {isAgent && (
              <Grid item xs={12}>
                <AgentFields
                  agentType={app.agent_type}
                  minAssurance={app.min_assurance}
                  storedAssurance={storedAssurance}
                  onChange={(change) => setApp((prev) => ({ ...prev, ...change }))}
                  isEnterprise={isEnterprise}
                  disabled={memberApp}
                  sx={{ "&:not(:last-of-type)": { mb: 3 } }}
                />
              </Grid>
            )}
            {/* Workspace (Enterprise): where it is created; on edit, the move control. */}
            <Grid item xs={12}>
              <WorkspaceSelect
                permission={P.APPS_WRITE}
                value={app.workspace_id}
                onChange={(ws) => {
                  setApp((prev) => ({ ...prev, workspace_id: ws }));
                  setWorkspaceError("");
                }}
                disabled={(Boolean(id) && !canMove) || memberApp}
                error={workspaceError}
                helperText={id ? "Moving it to another Workspace needs write in both." : "The Workspace it is created in."}
              />
            </Grid>
            {canPin && !memberApp && (
              <Grid item xs={12}>
                <AppProjectField
                  workspaceId={app.workspace_id ?? originalWorkspaceId}
                  value={app.project_id ?? null}
                  onChange={(pid) => setApp((prev) => ({ ...prev, project_id: pid }))}
                />
              </Grid>
            )}
            {isEnterprise && (
              <Grid item xs={12}>
                <AppTeamField
                  value={app.team_id}
                  onChange={(teamId) => setApp((prev) => ({ ...prev, team_id: teamId }))}
                />
              </Grid>
            )}
            <Grid item xs={12}>
              <RelationshipPicker
                label="Model providers"
                itemLabel="model provider"
                value={selectedLLMs}
                onChange={handleRelationshipChange("llm_ids")}
                options={llms}
                getOptionLabel={jsonApiName}
                disabled={memberApp}
              />
            </Grid>
            {/* Model routers (Enterprise). A router grant lets the app reach
                the router's model providers only through the router, as
                "<router-slug>/<model>" on the unified endpoint. Hidden when
                there are none and the app holds none. */}
            {(modelRouters.length > 0 || app.model_router_ids.length > 0) && (
              <Grid item xs={12}>
                <RelationshipPicker
                  label="Model routers"
                  itemLabel="model router"
                  value={selectedModelRouters}
                  onChange={handleRelationshipChange("model_router_ids")}
                  options={modelRouters}
                  getOptionLabel={jsonApiName}
                  disabled={memberApp}
                  helperText="Called on the unified endpoint as <router-slug>/<model>."
                />
              </Grid>
            )}
            {/* Semantic routers (Enterprise), granted the same way; called
                as "<router-slug>/auto". */}
            {(semanticRouters.length > 0 || (app.semantic_router_ids || []).length > 0) && (
              <Grid item xs={12}>
                <RelationshipPicker
                  label="Semantic routers"
                  itemLabel="semantic router"
                  value={selectedSemanticRouters}
                  onChange={handleRelationshipChange("semantic_router_ids")}
                  options={semanticRouters}
                  getOptionLabel={jsonApiName}
                  disabled={memberApp}
                  helperText="Called on the unified endpoint as <router-slug>/auto."
                />
              </Grid>
            )}
            <Grid item xs={12}>
              <Grid container spacing={2}>
                <Grid item xs={12} md={6}>
                  <Box sx={{ display: "flex", alignItems: "center", gap: 1 }}>
                    <Box sx={{ flex: 1, opacity: isEnterprise ? 1 : 0.6 }}>
                      <BudgetField
                        value={app.monthly_budget}
                        onChange={handleBudgetChange}
                        period={app.budget_period}
                        onPeriodChange={handleBudgetPeriodChange}
                        periodEmptyLabel={id ? undefined : "Default"}
                        disabled={!isEnterprise || memberApp}
                        testIdPrefix="app-budget"
                        // On a new App "empty" is whatever default applies:
                        // the team's allocation when its team has a budget
                        // pool, else the platform default, else no limit.
                        emptyLabel={id ? "No limit" : "Default"}
                        emptyHelp={
                          !isEnterprise
                            ? "Budget enforcement is an Enterprise feature"
                            : id
                              ? "Spending is not capped (the team's budget still applies)."
                              : "The team's default allocation when its team has a budget pool; otherwise no limit."
                        }
                      />
                    </Box>
                    {!isEnterprise && (
                      <Tooltip
                        title="Budget enforcement is an Enterprise feature"
                        arrow
                        placement="right"
                      >
                        <InfoOutlinedIcon sx={{ color: "text.secondary", cursor: "help" }} />
                      </Tooltip>
                    )}
                  </Box>
                </Grid>
                <Grid item xs={12} md={6}>
                  <Box sx={{ display: "flex", alignItems: "center", gap: 1 }}>
                    <TextField
                      fullWidth
                      label="Budget Start Date"
                      name="budget_start_date"
                      type="date"
                      value={app.budget_start_date ? app.budget_start_date.split('T')[0] : ''}
                      onChange={handleBudgetStartDateChange}
                      disabled={!isEnterprise || memberApp || app.monthly_budget === null || app.monthly_budget === undefined}
                      sx={{ opacity: isEnterprise ? 1 : 0.6 }}
                      InputLabelProps={{
                        shrink: true,
                      }}
                      helperText={isEnterprise ? "Budget cycle start date" : "Budget enforcement is an Enterprise feature"}
                    />
                    {!isEnterprise && (
                      <Tooltip
                        title="Budget enforcement is an Enterprise feature"
                        arrow
                        placement="right"
                      >
                        <InfoOutlinedIcon sx={{ color: "text.secondary", cursor: "help" }} />
                      </Tooltip>
                    )}
                  </Box>
                </Grid>
                {showAlerts && (
                  <Grid item xs={12} md={6}>
                    <BudgetAlertThresholds alerts={alerts} testId="app-alert-thresholds" />
                  </Grid>
                )}
              </Grid>
            </Grid>
            <Grid item xs={12}>
              <RelationshipPicker
                label="Data sources"
                itemLabel="data source"
                value={selectedDatasources}
                onChange={handleRelationshipChange("datasource_ids")}
                options={datasources}
                getOptionLabel={jsonApiName}
                disabled={memberApp}
              />
            </Grid>
            <Grid item xs={12}>
              {/* Only tools an App credential can reach are offered: a tool
                  with REST and MCP access both off is chat only. One that was
                  bound before it was switched off still shows as a chip (the
                  selection is resolved against the full list) and is sent
                  back unchanged, which the server accepts. */}
              <RelationshipPicker
                label="Tools"
                itemLabel="tool"
                value={selectedTools}
                onChange={handleRelationshipChange("tool_ids")}
                options={grantableTools}
                getOptionLabel={jsonApiName}
                disabled={memberApp}
                helperText="Tools with REST API or MCP access on. Chat-only tools cannot be added to an App."
              />
            </Grid>

            {/* Dynamic Plugin Resource Type Sections: one picker per resource
                type, keyed "pluginId:slug". Selections stay as instance-id
                arrays so the plugin_resources payload is unchanged. */}
            {pluginResourceTypes.map((rt) => {
              const key = `${rt.plugin_id}:${rt.slug}`;
              // Only instances an App credential grants access to are offered.
              // An existing selection of anything else (bound before the type
              // was classified) still shows as a chip so it can be removed,
              // and is sent back unchanged, which the server accepts.
              const instances = (pluginResourceInstances[key] || []).filter(
                (inst) => inst.access_granted_via_app !== false,
              );
              const selected = itemsForIds(
                pluginResourceSelections[key],
                instances,
                (inst) => inst.id,
                (instId) => ({ id: instId, name: String(instId) }),
              );

              if (instances.length === 0 && selected.length === 0) return null;

              return (
                <Grid item xs={12} key={key}>
                  <RelationshipPicker
                    label={rt.name}
                    itemLabel={rt.name.toLowerCase()}
                    value={selected}
                    onChange={(items) => {
                      setPluginResourceSelections((prev) => ({
                        ...prev,
                        [key]: items.map((inst) => inst.id),
                      }));
                    }}
                    options={instances}
                    disabled={memberApp}
                    getOptionLabel={(inst) => inst?.name ?? String(inst?.id ?? "")}
                    getOptionSecondary={(inst) =>
                      rt.has_privacy_score && inst.privacy_score > 0
                        ? `Privacy: ${formatPrivacyLevel(inst.privacy_score)}`
                        : undefined
                    }
                  />
                </Grid>
              );
            })}
          </Grid>

          {/* Edge Availability Section */}
          <EdgeAvailabilitySection
            value={app.namespace}
            onChange={handleNamespaceChange}
            defaultExpanded={false}
          />

          {credential && (
            <StyledAccordion>
              <AccordionSummary expandIcon={<ExpandMoreIcon />}>
                <Typography>Credential Information</Typography>
              </AccordionSummary>
              <AccordionDetails>
                <Grid container spacing={3}>
                  <Grid item xs={12}>
                    <TextField
                      fullWidth
                      label="Key ID"
                      value={credential.attributes.key_id}
                      InputProps={{
                        readOnly: true,
                      }}
                    />
                  </Grid>
                  <Grid item xs={12}>
                    <TextField
                      fullWidth
                      label="Secret"
                      value={credential.attributes.secret}
                      InputProps={{
                        readOnly: true,
                      }}
                      type="password"
                    />
                  </Grid>
                  <Grid item xs={12}>
                    <FormControlLabel
                      control={
                        <Switch
                          checked={credential.attributes.active}
                          onChange={handleCredentialActiveToggle}
                          name="active"
                          color="primary"
                        />
                      }
                      label="Credentials active (approved)"
                    />
                    {/* This switch PATCHes the credential on click, unlike
                        the rest of the form which waits for Update (UX
                        review F-03). Say so where the control is. */}
                    <Typography
                      variant="bodySmallDefault"
                      color="text.defaultSubdued"
                      component="div"
                      data-testid="credential-active-caption"
                    >
                      Applies immediately
                    </Typography>
                  </Grid>
                </Grid>
              </AccordionDetails>
            </StyledAccordion>
          )}

          {/* Metadata JSON Editor */}
          <StyledAccordion>
            <AccordionSummary expandIcon={<ExpandMoreIcon />}>
              <Typography>Custom Metadata (JSON)</Typography>
            </AccordionSummary>
            <AccordionDetails>
              <Grid container spacing={2}>
                <Grid item xs={12}>
                  <Typography variant="body2" color="textSecondary" gutterBottom>
                    Add custom metadata as JSON. This data will be synced to edge instances and available to plugins.
                  </Typography>
                  <TextField
                    fullWidth
                    multiline
                    rows={8}
                    label="Metadata (JSON)"
                    value={metadataJSON}
                    onChange={(e) => {
                      setMetadataJSON(e.target.value);
                      // Validate JSON on change
                      try {
                        JSON.parse(e.target.value || "{}");
                        setMetadataError("");
                      } catch (err) {
                        setMetadataError("Invalid JSON: " + err.message);
                      }
                    }}
                    error={!!metadataError}
                    helperText={metadataError || "Example: {\"environment\": \"production\", \"region\": \"us-east-1\"}"}
                    placeholder='{"key": "value"}'
                    sx={{
                      fontFamily: 'Monaco, "Courier New", monospace',
                      "& textarea": {
                        fontFamily: 'Monaco, "Courier New", monospace',
                        fontSize: "0.875rem",
                      },
                    }}
                  />
                </Grid>
              </Grid>
            </AccordionDetails>
          </StyledAccordion>

          <AppTracingSection value={tracing} onChange={setTracing} errors={errors} />

          {isEnterprise && <AppTokenClientSection client={tokenClient} appId={id} />}

          <Box mt={4} display="flex" gap={2}>
            <SecondaryOutlineButton onClick={handleCancel}>
              Cancel
            </SecondaryOutlineButton>
            <PrimaryButton variant="contained" type="submit">
              {id ? "Update app" : isAgent ? "Add agent" : "Add app"}
            </PrimaryButton>
          </Box>
        </Box>
      </ContentBox>
      <ConfirmationDialog
        open={Boolean(resetConfirm)}
        title="Reset the guardrail capability?"
        message="You changed this app's tools, datasources or plugin resources. Its attested guardrail capability will be reset to not attested (the strictest) until a full administrator attests it again, so guardrail exceptions softened for it may block again."
        buttonLabel="Save anyway"
        onConfirm={() => {
          const data = resetConfirm;
          setResetConfirm(null);
          saveApp(data);
        }}
        onCancel={() => setResetConfirm(null)}
      />
      <Snackbar
        open={snackbar.open}
        autoHideDuration={snackbar.keepOpen ? null : 6000}
        onClose={handleCloseSnackbar}
        anchorOrigin={{ vertical: "bottom", horizontal: "center" }}
      >
        <Alert
          onClose={handleCloseSnackbar}
          severity={snackbar.severity}
          sx={{ width: "100%" }}
        >
          {snackbar.message}
        </Alert>
      </Snackbar>
    </>
  );
};

export default AppForm;
