import React, { useState, useEffect } from "react";
import apiClient from "../../utils/apiClient";
import focusFirstInvalid from "../../utils/focusFirstInvalid";
import {
  TextField,
  Box,
  Typography,
  Grid,
  Snackbar,
  Alert,
  FormControlLabel,
  Checkbox,
  FormHelperText,
  ToggleButton,
  ToggleButtonGroup,
} from "@mui/material";
import { useNavigate, useParams, Link } from "react-router-dom";
import ArrowBackIcon from "@mui/icons-material/ArrowBack";
import {
  SecondaryLinkButton,
  SecondaryOutlineButton,
  TitleBox,
  ContentBox,
  PrimaryButton,
} from "../../styles/sharedStyles";
import {
  useUnsavedForm,
  useConfirmNavigation,
} from "../../../components/unsaved-changes";
import EdgeAvailabilitySection from "../common/EdgeAvailabilitySection";
import Editor from "react-simple-code-editor";
import "prismjs/themes/prism-tomorrow.css";
import highlightScript from "./highlightScript";
import ScriptTemplateSelector from "./ScriptTemplateSelector";
import ScriptTestPanel from "./ScriptTestPanel";
import GuardrailConfigForm, { emptyGuardrailConfig, budgetErrors, backstopMinScoreError } from "./GuardrailConfigForm";
import { judgeErrors } from "./GuardrailJudgeSection";
import { P } from "../../rbac/permissions";
import WorkspaceSelect from "../workspaces/WorkspaceSelect";
import { useCanMove, workspaceFieldError } from "../workspaces/workspaceFields";
import {
  ManagedEditBanner,
  ManagedReadOnlyNotice,
  useManagedForm,
  withoutExternalRef,
} from "../common/ExternallyManaged";

import {
  FILTER_MODE_ENFORCE,
  FILTER_MODE_LOG_ONLY,
  LogOnlyOlderEdges,
  isLogOnly,
  olderEdgesText,
  splitOlderEdges,
} from "./filterMode";

export const FILTER_KIND_SCRIPT = "script";
export const FILTER_KIND_GUARDRAIL = "guardrail";

// responseSafeConfig replaces quarantine, which Normalize rejects on response
// filters, with block, both as the filter's action and as the tool-result
// override.
const responseSafeConfig = (config) => {
  const next = { ...config };
  if (next.on_detect === "quarantine") next.on_detect = "block";
  if (next.tool_results && next.tool_results.on_detect === "quarantine") {
    const { on_detect, ...rest } = next.tool_results;
    next.tool_results = Object.keys(rest).length ? rest : undefined;
  }
  return next;
};

// requestOnlyKeysDropped leaves out the settings a response filter ignores
// (tool results, tool definitions, quarantine, budgets, the verdict cache), so they are not
// stored on it. The form keeps them in state in case the box is unticked.
const requestOnlyKeysDropped = (config) => {
  const { tool_results, tool_definitions, quarantine, budget, cache, ...rest } = responseSafeConfig(config);
  return rest;
};

const FilterForm = () => {
  const [filter, setFilter] = useState({
    name: "",
    description: "",
    script: "",
    response_filter: false, // Response filter checkbox
    namespace: "", // Added for edge availability
    kind: FILTER_KIND_SCRIPT,
    mode: FILTER_MODE_ENFORCE,
    config: null,
    workspace_id: null, // Enterprise: the Workspace it lives in (landing rule when null)
  });
  // Microgateways too old for log-only mode; known for a stored filter only.
  const [olderEdges, setOlderEdges] = useState({ some: false, edges: [] });
  // The stored Workspace of the filter being edited: a different
  // workspace_id on save is a move.
  const [originalWorkspaceId, setOriginalWorkspaceId] = useState(null);
  const [workspaceError, setWorkspaceError] = useState("");
  const canMove = useCanMove(P.FILTERS_WRITE);
  const [errors, setErrors] = useState({});
  const [snackbar, setSnackbar] = useState({
    open: false,
    message: "",
    severity: "success",
  });
  const [loaded, setLoaded] = useState(false);
  const navigate = useNavigate();
  const { id } = useParams();
  const [managedBy, setManagedBy] = useState("");
  const { locked: managedLocked } = useManagedForm(managedBy);

  // Unsaved-changes tracking over the editable fields only (the fetched
  // filter also carries ids and timestamps, which never change here).
  const { markSaved } = useUnsavedForm(
    {
      name: filter.name,
      description: filter.description,
      script: filter.script,
      response_filter: filter.response_filter,
      namespace: filter.namespace,
      kind: filter.kind,
      mode: filter.mode,
      config: JSON.stringify(filter.config || null),
      workspace_id: filter.workspace_id ?? null,
    },
    { ready: !id || loaded }
  );
  const confirmNavigation = useConfirmNavigation();
  const handleCancel = () => confirmNavigation(() => navigate("/admin/filters"));

  useEffect(() => {
    if (id) {
      fetchFilter();
    }
  }, [id]);

  const fetchFilter = async () => {
    try {
      const response = await apiClient.get(`/filters/${id}`);
      // external_id and managed_by stay out of the form state, so a save
      // never sends them.
      const { own: filterData, olderEdges: older } = splitOlderEdges(withoutExternalRef(response.data.attributes)); // Remove .data here
      setOlderEdges(older);
      setManagedBy(response.data.attributes.managed_by || "");
      setFilter({
        ...filterData,
        script: filterData.script ? atob(filterData.script) : "", // Decode base64
        response_filter: filterData.response_filter || false, // Response filter flag
        namespace: filterData.namespace || "",
        kind: filterData.kind || FILTER_KIND_SCRIPT,
        mode: filterData.mode || FILTER_MODE_ENFORCE,
        config: filterData.config || null,
        workspace_id: filterData.workspace_id ?? null,
      });
      setOriginalWorkspaceId(filterData.workspace_id ?? null);
      setLoaded(true);
    } catch (error) {
      console.error("Error fetching filter", error);
      setSnackbar({
        open: true,
        message: "Failed to fetch filter details",
        severity: "error",
      });
    }
  };

  const isGuardrail = filter.kind === FILTER_KIND_GUARDRAIL;

  const handleChange = (e) => {
    const { name, value } = e.target;
    setFilter({ ...filter, [name]: value });
  };

  const handleCheckboxChange = (e) => {
    const { name, checked } = e.target;
    const next = { ...filter, [name]: checked };
    // Quarantine applies to requests only, and the response form does not
    // offer it, so a guardrail turned into a response filter blocks instead.
    if (name === "response_filter" && checked && filter.kind === FILTER_KIND_GUARDRAIL && filter.config) {
      next.config = responseSafeConfig(filter.config);
    }
    setFilter(next);
  };

  const handleKindChange = (e, kind) => {
    if (!kind) return;
    setFilter({
      ...filter,
      kind,
      config: kind === FILTER_KIND_GUARDRAIL ? filter.config || emptyGuardrailConfig() : filter.config,
    });
    setErrors({});
  };

  const handleModeChange = (e, mode) => {
    if (mode) setFilter({ ...filter, mode });
  };

  const handleConfigChange = (config) => {
    setFilter({ ...filter, config });
  };

  const handleNamespaceChange = (namespaces) => {
    // Convert array to comma-delimited string, or empty string for global
    const namespaceString = Array.isArray(namespaces) ? namespaces.join(', ') : namespaces;
    setFilter({ ...filter, namespace: namespaceString });
  };

  const handleTemplateSelect = (templateScript) => {
    setFilter({ ...filter, script: templateScript });
  };

  const handleScriptChange = (code) => {
    setFilter({ ...filter, script: code });
  };

  const validateForm = () => {
    const newErrors = {};
    if (!filter.name.trim()) newErrors.name = "Name is required";
    if (isGuardrail) {
      const config = filter.config || {};
      if (!config.provider) newErrors.provider = "Choose a provider";
      if (!config.detectors || config.detectors.length === 0) newErrors.detectors = "Enable at least one detector";
      if (!filter.response_filter && Object.keys(budgetErrors(config)).length > 0) {
        newErrors.budget = "Fix the budget values under Advanced";
      }
      if (!filter.response_filter && backstopMinScoreError(config)) {
        newErrors.template_backstop_min_score = backstopMinScoreError(config);
      }
      if (Object.keys(judgeErrors(config.judge)).length > 0) {
        newErrors.judge = Object.values(judgeErrors(config.judge))[0];
      }
    } else if (!filter.script.trim()) {
      newErrors.script = "Script is required";
    }
    setErrors(newErrors);
    return Object.keys(newErrors).length === 0;
  };

  const handleSubmit = async (e) => {
    e.preventDefault();
    if (!validateForm()) {
      focusFirstInvalid(e.currentTarget);
      return;
    }

    // workspace_id is sent only to choose one (create) or to move (edit).
    const { config, workspace_id: workspaceId, ...rest } = filter;
    const workspaceAttr =
      workspaceId !== null && workspaceId !== undefined && (!id || Number(workspaceId) !== Number(originalWorkspaceId))
        ? { workspace_id: Number(workspaceId) }
        : {};
    const attributes = {
      ...rest,
      ...workspaceAttr,
      kind: filter.kind,
      script: isGuardrail ? "" : btoa(filter.script), // Encode to base64
    };
    if (isGuardrail) {
      attributes.config = filter.response_filter ? requestOnlyKeysDropped(config) : config;
    }
    const filterData = {
      data: {
        type: "filter", // Changed to lowercase "filter"
        attributes,
      },
    };

    try {
      const response = id
        ? await apiClient.patch(`/filters/${id}`, filterData)
        : await apiClient.post("/filters", filterData);
      const saved = splitOlderEdges(response?.data?.attributes || {});
      const withheld = isLogOnly(filter) && saved.olderEdges.some === true;
      const done = id ? "Filter updated successfully" : "Filter created successfully";

      markSaved();
      navigate("/admin/filters", {
        state: {
          snackbar: {
            message: withheld ? `${done}. ${olderEdgesText(saved.olderEdges)}` : done,
            severity: withheld ? "warning" : "success",
          },
        },
      });
    } catch (error) {
      console.error("Error saving filter", error);
      const wsError = workspaceFieldError(error);
      if (wsError) {
        setWorkspaceError(wsError);
        setSnackbar({ open: true, message: wsError, severity: "error" });
        return;
      }
      // The server names what is wrong with a guardrail config; show that
      // rather than a generic failure.
      const detail = error.response?.data?.errors?.[0]?.detail;
      // A refused second opinion (judge LLM, privacy, namespaces) is shown
      // where it is set, too.
      if (isGuardrail && detail && /judge/i.test(detail)) {
        setErrors((prev) => ({ ...prev, judge: detail }));
      }
      setSnackbar({
        open: true,
        message: detail ? `Failed to save filter: ${detail}` : "Failed to save filter. Please try again.",
        severity: "error",
      });
    }
  };

  const handleCloseSnackbar = (event, reason) => {
    if (reason === "clickaway") {
      return;
    }
    setSnackbar({ ...snackbar, open: false });
  };

  if (managedLocked) {
    return <ManagedReadOnlyNotice managedBy={managedBy} backTo={`/admin/filters/${id}`} />;
  }

  return (
    <>
      <TitleBox top="var(--studio-header-height)">
        <Typography variant="headingXLarge">
          {id ? "Edit filter" : "Add filter"}
        </Typography>
        <SecondaryLinkButton
          startIcon={<ArrowBackIcon />}
          component={Link}
          to="/admin/filters"
          color="inherit"
        >
          Back to filters
        </SecondaryLinkButton>
      </TitleBox>
      <Box sx={{ p: 3 }}>
        <Typography variant="bodyLargeDefault" color="text.defaultSubdued">Filters are used as a security layer to process and modify data before it is passed to the LLM. For example, filters can remove personally identifiable information to ensure privacy.</Typography>
      </Box>
      <ContentBox>
        <Box component="form" onSubmit={handleSubmit}>
          <ManagedEditBanner managedBy={managedBy} />
          <Grid container spacing={3}>
            <Grid item xs={12}>
              <TextField
                fullWidth
                label="Name"
                name="name"
                value={filter.name}
                onChange={handleChange}
                error={!!errors.name}
                helperText={errors.name}
                required
              />
            </Grid>
            <Grid item xs={12}>
              <TextField
                fullWidth
                label="Description"
                name="description"
                value={filter.description}
                onChange={handleChange}
                multiline
                rows={3}
              />
            </Grid>
            <Grid item xs={12}>
              <Typography variant="subtitle2" gutterBottom>
                Filter type
              </Typography>
              <ToggleButtonGroup
                exclusive
                value={filter.kind}
                onChange={handleKindChange}
                size="small"
                aria-label="Filter type"
              >
                <ToggleButton value={FILTER_KIND_GUARDRAIL} data-testid="filter-kind-guardrail">
                  Guardrail
                </ToggleButton>
                <ToggleButton value={FILTER_KIND_SCRIPT} data-testid="filter-kind-script">
                  Script
                </ToggleButton>
              </ToggleButtonGroup>
              <FormHelperText sx={{ mt: 1 }}>
                {isGuardrail
                  ? "A guardrail runs a detection provider (the built-in pattern library, or an external classifier or NER service) and blocks, redacts or logs on its verdict. No code."
                  : "A script runs Tengo code you write against the request or response."}
              </FormHelperText>
            </Grid>
            <Grid item xs={12}>
              <Box sx={{ mb: 2 }}>
                <FormControlLabel
                  control={
                    <Checkbox
                      checked={filter.response_filter || false}
                      onChange={handleCheckboxChange}
                      name="response_filter"
                    />
                  }
                  label="Is this a Response Filter?"
                />
                <FormHelperText sx={{ ml: 4, mt: 0 }}>
                  On a model provider, a response filter runs on the model's response and can only block it; a streaming response
                  is interrupted when blocked. On a tool, it runs on the tool's output, which a script may rewrite and a
                  guardrail can block or log. Request filters run on what is sent to the LLM or the tool.
                </FormHelperText>
              </Box>
            </Grid>

            <Grid item xs={12}>
              <Typography variant="subtitle2" gutterBottom>
                Mode
              </Typography>
              <ToggleButtonGroup
                exclusive
                value={filter.mode}
                onChange={handleModeChange}
                size="small"
                aria-label="Mode"
              >
                <ToggleButton value={FILTER_MODE_ENFORCE}>Enforce</ToggleButton>
                <ToggleButton value={FILTER_MODE_LOG_ONLY}>Log-only</ToggleButton>
              </ToggleButtonGroup>
              <FormHelperText sx={{ mt: 1 }}>
                {isLogOnly(filter)
                  ? "The filter runs and records what it would have done, but never blocks or changes a request, a response or a tool call, even when it fails."
                  : "The filter blocks and changes traffic as configured. Choose Log-only to try it on real traffic first."}
              </FormHelperText>
              {isLogOnly(filter) && <LogOnlyOlderEdges olderEdges={olderEdges} />}
            </Grid>

            {isGuardrail ? (
              <Grid item xs={12}>
                <GuardrailConfigForm
                  value={filter.config}
                  onChange={handleConfigChange}
                  responseFilter={!!filter.response_filter}
                  errors={errors}
                  filterName={filter.name}
                  savedFilterName={id ? filter.name : ""}
                />
              </Grid>
            ) : (
              <>
                <Grid item xs={12}>
                  <ScriptTemplateSelector
                    onTemplateSelect={handleTemplateSelect}
                    currentScript={filter.script}
                    filterType={filter.response_filter ? "response" : "request"}
                  />
                </Grid>

                <Grid item xs={12}>
                  <Typography variant="subtitle2" gutterBottom>
                    Script *
                  </Typography>
                  <Box
                    sx={{
                      border: errors.script ? "1px solid #d32f2f" : "1px solid #444",
                      borderRadius: "4px",
                      minHeight: "400px",
                      "& textarea": {
                        outline: "none !important",
                      },
                    }}
                  >
                    <Editor
                      value={filter.script}
                      onValueChange={handleScriptChange}
                      highlight={highlightScript}
                      padding={10}
                      style={{
                        fontFamily: '"Fira code", "Fira Mono", "Monaco", monospace',
                        fontSize: 14,
                        backgroundColor: "#2d2d2d",
                        color: "#ccc",
                        minHeight: "400px",
                      }}
                    />
                  </Box>
                  {errors.script && (
                    <FormHelperText error>{errors.script}</FormHelperText>
                  )}
                </Grid>
              </>
            )}

            <Grid item xs={12}>
              <ScriptTestPanel
                script={filter.script}
                kind={filter.kind}
                config={filter.config}
                filterId={id}
                filterType={filter.response_filter ? "response" : "request"}
              />
            </Grid>
          </Grid>

          {/* Workspace (Enterprise): where it is created; on edit, the move control. */}
          <Box sx={{ mt: 3 }}>
            <WorkspaceSelect
              permission={P.FILTERS_WRITE}
              value={filter.workspace_id}
              onChange={(ws) => {
                setFilter((prev) => ({ ...prev, workspace_id: ws }));
                setWorkspaceError("");
              }}
              disabled={Boolean(id) && !canMove}
              error={workspaceError}
              helperText={id ? "Moving it to another Workspace needs write in both." : "The Workspace it is created in."}
            />
          </Box>

          {/* Edge Availability Section */}
          <EdgeAvailabilitySection
            value={filter.namespace}
            onChange={handleNamespaceChange}
            defaultExpanded={false}
          />

          <Box mt={4} display="flex" gap={2}>
            <SecondaryOutlineButton onClick={handleCancel}>
              Cancel
            </SecondaryOutlineButton>
            <PrimaryButton variant="contained" type="submit">
              {id ? "Update filter" : "Add filter"}
            </PrimaryButton>
          </Box>
        </Box>
      </ContentBox>
      <Snackbar
        open={snackbar.open}
        autoHideDuration={6000}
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

export default FilterForm;
