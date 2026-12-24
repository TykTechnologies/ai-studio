import GovernedMetadataFields, { GOVERNED_METADATA_SECTION_ID } from "../metadata/GovernedMetadataFields";
import { extractGovernedMetadataErrors, governedMetadataSaveWarning } from "../../services/governedMetadataService";
import React, { useState, useEffect, useRef } from "react";
import apiClient from "../../utils/apiClient";
import focusFirstInvalid from "../../utils/focusFirstInvalid";
import {
  TextField,
  Button,
  Box,
  FormControl,
  FormHelperText,
  InputLabel,
  Select,
  MenuItem,
  Typography,
  Grid,
  Snackbar,
  Alert,
  InputAdornment,
  IconButton,
  Tooltip,
  AccordionSummary,
  AccordionDetails,
  Chip,
  Paper,
  List,
  ListItem,
  ListItemText,
  ListItemSecondaryAction,
} from "@mui/material";
import { useNavigate, useParams, Link } from "react-router-dom";
import ArrowBackIcon from "@mui/icons-material/ArrowBack";
import Visibility from "@mui/icons-material/Visibility";
import VisibilityOff from "@mui/icons-material/VisibilityOff";
import HelpOutlineIcon from "@mui/icons-material/HelpOutline";
import ExpandMoreIcon from "@mui/icons-material/ExpandMore";
import InfoIcon from "@mui/icons-material/Info";
import DeleteIcon from "@mui/icons-material/Delete";
import CloudUploadIcon from "@mui/icons-material/CloudUpload";
import AutorenewIcon from "@mui/icons-material/Autorenew";

import {
  PrimaryOutlineButton,
  TitleBox,
  ContentBox,
  PrimaryButton,
  StyledAccordion,
  SecondaryLinkButton,
  SecondaryOutlineButton,
} from "../../styles/sharedStyles";
import {
  useUnsavedForm,
  useConfirmNavigation,
} from "../../../components/unsaved-changes";
import {
  getVendorData,
  getVectorStoreHelpText,
  fetchVendors,
} from "../../utils/vendorUtils";
import EmbedderPicker from "../embedders/EmbedderPicker";
import EdgeAvailabilitySection from "../common/EdgeAvailabilitySection";
import PublishSwitch from "../rbac/PublishSwitch";
import PrivacyLevelInput from "../common/privacy/PrivacyLevelInput";
import { isValidPrivacyScore } from "../common/privacy/privacyLevels";
import { P } from "../../rbac/permissions";
import { useEdition } from "../../context/EditionContext";
import { EndpointTokenAuthSection, useEndpointTokenAuthEditor } from "../token-auth/EndpointTokenAuthSection";
import Can from "../rbac/Can";
import WorkspaceSelect from "../workspaces/WorkspaceSelect";
import { useCanMove, workspaceFieldError } from "../workspaces/workspaceFields";
import { listAll } from "../../utils/listAll";
import { ResourceTracingSection } from "../common/TracingSettingsSection";
import {
  IdentityRequirementsSection,
  emptyIdentityRequirements,
  identityRequirementsFromResponse,
  identityRequirementsToRequest,
  validateIdentityRequirements,
} from "../common/IdentityRequirementsSection";
import AllowInternalHostSwitch from "../common/AllowInternalHostSwitch";
import {
  ManagedEditBanner,
  ManagedReadOnlyNotice,
  useManagedForm,
  withoutExternalRef,
} from "../common/ExternallyManaged";

const SectionTitle = ({ children }) => (
  <Typography variant="h6" gutterBottom sx={{ mt: 3, mb: 2 }}>
    {children}
  </Typography>
);

const DatasourceForm = () => {
  const [datasource, setDatasource] = useState({
    name: "",
    short_description: "",
    long_description: "",
    db_source_type: "",
    embedder_id: "",
    embedder_name: "",
    privacy_score: 0,
    db_conn_string: "",
    db_conn_api_key: "",
    icon: "",
    url: "",
    active: false,
    tags: [],
    db_name: "",
    user_id: "",
    namespace: "",
    tracing_content_mode_max: "", // Agent tracing content cap (Enterprise); "" = no cap
    identity_requirements: emptyIdentityRequirements(), // Enterprise; empty fields require nothing
    allow_internal_host: false, // administrators only (w4e)
    workspace_id: null, // Enterprise: the Workspace it lives in (landing rule when null)
  });
  // The stored Workspace of the data source being edited: a different
  // workspace_id on save is a move.
  const [originalWorkspaceId, setOriginalWorkspaceId] = useState(null);
  const [workspaceError, setWorkspaceError] = useState("");
  const canMove = useCanMove(P.DATASOURCES_WRITE);

  const [users, setUsers] = useState([]);
  const [vectorStores, setVectorStores] = useState([]);
  const [errors, setErrors] = useState({});
  const [snackbar, setSnackbar] = useState({
    open: false,
    message: "",
    severity: "success",
  });
  const [showDbConnApiKey, setShowDbConnApiKey] = useState(false);
  const [newTag, setNewTag] = useState("");
  const [files, setFiles] = useState([]);
  const navigate = useNavigate();
  const { id } = useParams();
  const [managedBy, setManagedBy] = useState("");
  const { locked: managedLocked } = useManagedForm(managedBy);
  const [vectorStoreHelpText, setVectorStoreHelpText] = useState("");
  const [loaded, setLoaded] = useState(false);
  const fileInputRef = useRef(null);

  useEffect(() => {
    const loadVendors = async () => {
      const { vectorStores } = await fetchVendors();
      setVectorStores(vectorStores.map((vs) => vs.code));
    };
    loadVendors();
    fetchUsers();

    if (id) {
      const fetchDatasource = async () => {
        try {
          const response = await apiClient.get(`/datasources/${id}`);
          // external_id and managed_by stay out of the form state, so a
          // save never sends them.
          const datasourceData = withoutExternalRef(response.data.data.attributes);
          setManagedBy(response.data.data.attributes.managed_by || "");
          setDatasource({
            ...datasourceData,
            embedder_id: datasourceData.embedder_id ? String(datasourceData.embedder_id) : "",
            embedder_name: datasourceData.embedder_name || "",
            tags: datasourceData.tags
              ? datasourceData.tags.map((tag) => tag.attributes.name)
              : [],
            user_id: datasourceData.user_id.toString(),
            tracing_content_mode_max: datasourceData.tracing_content_mode_max || "",
            identity_requirements: identityRequirementsFromResponse(datasourceData.identity_requirements),
            workspace_id: datasourceData.workspace_id ?? null,
          });
          setOriginalWorkspaceId(datasourceData.workspace_id ?? null);
          setFiles(datasourceData.files || []);
          setGovernedMetadata(response.data.data.governed_metadata || {});
          setVectorStoreHelpText(
            getVectorStoreHelpText(datasourceData.db_source_type),
          );
          setLoaded(true);
        } catch (error) {
          console.error("Error fetching datasource:", error);
          setSnackbar({
            open: true,
            message: "Failed to fetch data source data. Please try again.",
            severity: "error",
          });
        }
      };
      fetchDatasource();
    }
  }, [id]);

  const handleFileUpload = async (event) => {
    const file = event.target.files[0];
    if (!file) return;

    try {
      const formData = new FormData();
      formData.append("file", file);
      formData.append(
        "description",
        `Documentation for datasource: ${datasource.name}`,
      );

      const fileStoreResponse = await apiClient.post("/filestore", formData, {
        headers: {
          "Content-Type": "multipart/form-data",
        },
      });

      const fileStoreId = fileStoreResponse.data.data.id;

      await apiClient.post(`/datasources/${id}/filestores/${fileStoreId}`);

      const updatedDatasourceResponse = await apiClient.get(
        `/datasources/${id}`,
      );
      setFiles(updatedDatasourceResponse.data.data.attributes.files || []);

      setSnackbar({
        open: true,
        message: "File uploaded successfully",
        severity: "success",
      });
    } catch (error) {
      console.error("Error uploading file", error);
      setSnackbar({
        open: true,
        message: "Failed to upload file",
        severity: "error",
      });
    }

    event.target.value = "";
  };

  const handleDeleteFile = async (fileStoreId) => {
    try {
      await apiClient.delete(`/datasources/${id}/filestores/${fileStoreId}`);

      setFiles(files.filter((file) => file.id !== fileStoreId));

      setSnackbar({
        open: true,
        message: "File removed successfully",
        severity: "success",
      });
    } catch (error) {
      console.error("Error deleting file", error);
      setSnackbar({
        open: true,
        message: "Failed to remove file",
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

  const handleStartProcessing = async () => {
    try {
      await apiClient.post(`/datasources/${id}/process-embeddings`);
      setSnackbar({
        open: true,
        message: "File processing started. This may take a few minutes.",
        severity: "info",
      });
    } catch (error) {
      console.error("Error starting file processing:", error);
      setSnackbar({
        open: true,
        message: "Failed to start file processing. Please try again.",
        severity: "error",
      });
    }
  };

  const handleChange = (e) => {
    const { name, value } = e.target;
    if (name === "privacy_score") {
      const numValue = Math.min(Math.max(parseInt(value) || 0, 0), 100);
      setDatasource((prev) => ({ ...prev, [name]: numValue }));
    } else {
      setDatasource((prev) => ({ ...prev, [name]: value }));
    }

    if (name === "db_source_type") {
      setVectorStoreHelpText(getVectorStoreHelpText(value));
    }
  };

  const handleSwitchChange = (e) => {
    setDatasource((prev) => ({ ...prev, active: e.target.checked }));
  };

  const handleAddTag = () => {
    if (newTag && !datasource.tags.includes(newTag)) {
      setDatasource({ ...datasource, tags: [...datasource.tags, newTag] });
      setNewTag("");
    }
  };

  const handleDeleteTag = (tagToDelete) => {
    setDatasource({
      ...datasource,
      tags: datasource.tags.filter((tag) => tag !== tagToDelete),
    });
  };

  const handleNamespaceChange = (namespaces) => {
    const namespaceString = Array.isArray(namespaces) ? namespaces.join(', ') : namespaces;
    setDatasource({ ...datasource, namespace: namespaceString });
  };

  const validateForm = () => {
    const newErrors = {};
    if (!datasource.name.trim()) newErrors.name = "Name is required";
    if (!datasource.db_source_type.trim())
      newErrors.db_source_type = "Vector Database Type is required";
    if (!datasource.embedder_id)
      newErrors.embedder_id = "Pick the embedder, or create one";
    if (!isValidPrivacyScore(datasource.privacy_score))
      newErrors.privacy_score = "Privacy level must be between 0 and 100";
    if (!datasource.user_id) newErrors.user_id = "User is required";
    const identityErrors = isEnterprise ? validateIdentityRequirements(datasource.identity_requirements) : {};
    if (Object.keys(identityErrors).length > 0) {
      newErrors.identity_requirements = "Fix the identity requirements";
    }
    setErrors(newErrors);
    return newErrors;
  };

  // Governed metadata (Enterprise): values live beside the object and are
  // sent as attributes.governed_metadata; 422 field errors map back here.
  const [governedMetadata, setGovernedMetadata] = useState({});
  const [metadataErrors, setMetadataErrors] = useState({});

  // Token authentication (Enterprise): saved right after the data source.
  const { isEnterprise } = useEdition();
  const tokenAuth = useEndpointTokenAuthEditor({
    resource: "datasources",
    id,
    active: isEnterprise,
    permission: P.DATASOURCES_WRITE,
    storedWorkspaceId: originalWorkspaceId,
    chosenWorkspaceId: datasource.workspace_id ?? null,
  });

  // Unsaved-changes tracking over the editable fields (the fetched record also
  // carries files and timestamps; file uploads commit on their own).
  const { markSaved } = useUnsavedForm(
    {
      name: datasource.name,
      short_description: datasource.short_description,
      long_description: datasource.long_description,
      db_source_type: datasource.db_source_type,
      embedder_id: datasource.embedder_id,
      privacy_score: datasource.privacy_score,
      db_conn_string: datasource.db_conn_string,
      db_conn_api_key: datasource.db_conn_api_key,
      icon: datasource.icon,
      url: datasource.url,
      active: datasource.active,
      tags: datasource.tags,
      db_name: datasource.db_name,
      user_id: datasource.user_id,
      namespace: datasource.namespace,
      allow_internal_host: datasource.allow_internal_host,
      governed_metadata: governedMetadata,
      token_auth: tokenAuth.value,
    },
    { ready: !id || (loaded && tokenAuth.ready) }
  );
  const confirmNavigation = useConfirmNavigation();
  const handleCancel = () => confirmNavigation(() => navigate("/admin/datasources"));

  const handleSubmit = async (e) => {
    e.preventDefault();
    const fieldErrors = validateForm();
    if (Object.keys(fieldErrors).length > 0) {
      focusFirstInvalid(e.currentTarget);
      return;
    }

    // The embedder is sent by id; the legacy embed_* fields (still in the
    // fetched record) are left out so they cannot override it.
    const {
      embed_vendor: _vendor,
      embed_url: _url,
      embed_api_key: _key,
      embed_model: _model,
      has_embed_api_key: _hasKey,
      embedder_name: _embedderName,
      // workspace_id is sent only to choose one (create) or to move (edit).
      workspace_id: workspaceId,
      ...fields
    } = datasource;
    const workspaceAttr =
      workspaceId !== null && workspaceId !== undefined && (!id || Number(workspaceId) !== Number(originalWorkspaceId))
        ? { workspace_id: Number(workspaceId) }
        : {};
    const datasourceData = {
      data: {
        type: "datasources",
        ...(id && { id }),
        attributes: {
          ...fields,
          ...workspaceAttr,
          embedder_id: Number(datasource.embedder_id),
          privacy_score: Number(datasource.privacy_score),
          active: Boolean(datasource.active),
          tags: datasource.tags,
          user_id: parseInt(datasource.user_id, 10),
          governed_metadata: governedMetadata,
          // Enterprise only: the Community Edition sends none, so the stored
          // requirements are kept.
          identity_requirements: isEnterprise ? identityRequirementsToRequest(datasource.identity_requirements) : undefined,
        },
      },
    };

    try {
      let dsResponse;
      if (id) {
        dsResponse = await apiClient.patch(`/datasources/${id}`, datasourceData);
      } else {
        dsResponse = await apiClient.post("/datasources", datasourceData);
      }
      // The data source exists now: a refused token authentication is
      // reported, not retried.
      const datasourceId = id || dsResponse.data?.data?.id;
      const tokenAuthError = datasourceId ? await tokenAuth.save(datasourceId) : null;

      markSaved();
      const warnings = [
        governedMetadataSaveWarning(dsResponse),
        tokenAuthError && `token authentication was not saved: ${tokenAuthError}`,
      ].filter(Boolean);
      navigate("/admin/datasources", {
        state: {
          snackbar: warnings.length
            ? { message: `${id ? "Data source updated" : "Data source created"}, but ${warnings.join("; ")}`, severity: "warning" }
            : {
                message: id
                  ? "Data source updated successfully"
                  : "Data source created and added to the Default data catalog. It is inactive until you activate it.",
                severity: "success",
              },
        },
      });
    } catch (error) {
      const wsError = workspaceFieldError(error);
      if (wsError) {
        setWorkspaceError(wsError);
        setSnackbar({ open: true, message: wsError, severity: "error" });
        return;
      }
      if (error.response?.status === 422) {
        const fieldErrors = extractGovernedMetadataErrors(error);
        setMetadataErrors(fieldErrors);
        setSnackbar({
          open: true,
          message: fieldErrors._ || "Governance metadata failed validation. Fix the highlighted fields.",
          severity: "error",
        });
        document.getElementById(GOVERNED_METADATA_SECTION_ID)?.scrollIntoView({ behavior: "smooth", block: "center" });
        return;
      }
      console.error("Error saving datasource", error);
      setSnackbar({
        open: true,
        message: "Failed to save data source. Please try again.",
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
    return <ManagedReadOnlyNotice managedBy={managedBy} backTo={`/admin/datasources/${id}`} />;
  }

  return (
    <>
      <TitleBox top="var(--studio-header-height)">
        <Typography variant="headingXLarge">
          {id ? "Edit data source" : "Add data source"}
        </Typography>
        <SecondaryLinkButton
          startIcon={<ArrowBackIcon />}
          component={Link}
          to="/admin/datasources"
          color="inherit"
        >
          Back to data sources
        </SecondaryLinkButton>
      </TitleBox>
      <Box sx={{ p: 3 }}>
        <Typography variant="bodyLargeDefault" color="text.defaultSubdued">Data sources let you store and access information to enhance AI conversations using Retrieval Augmented Generation (RAG). By using embedding providers to convert content into searchable vectors, your AI can deliver more accurate, informed, and engaging responses.</Typography>  
      </Box> 
      <ContentBox sx={{ pt: 0 }} >
        <Box component="form" onSubmit={handleSubmit}>
          <ManagedEditBanner managedBy={managedBy} />
          <SectionTitle>Basic Information</SectionTitle>
          <Grid container spacing={3}>
            {!id && (
              <Grid item xs={12}>
                {/* ensureDatasourceInDefaultCatalogue adds any datasource that
                    ends up in no catalogue to Default, which every user on the
                    instance can see. Nothing on this form said so, so creating
                    a sensitive data source put it on everyone's menu at that
                    instant. */}
                <Alert severity="info">
                  A data source that is not assigned to a catalog is added to
                  the <strong>Default</strong> data catalog, which every user on
                  this instance can see. It stays <strong>inactive</strong>
                  until you activate it, so being listed is not the same as
                  being usable. Assign it to a specific catalog if it should not
                  be in Default.
                </Alert>
              </Grid>
            )}
            <Grid item xs={12}>
              <TextField
                id="datasource-field-name"
                fullWidth
                label="Name"
                name="name"
                value={datasource.name}
                onChange={handleChange}
                error={!!errors.name}
                helperText={errors.name}
                required
              />
            </Grid>
            <Grid item xs={12}>
              <TextField
                fullWidth
                label="Short Description"
                name="short_description"
                value={datasource.short_description}
                onChange={handleChange}
                multiline
                rows={2}
              />
            </Grid>
            <Grid item xs={12}>
              {/* `required` belongs on the FormControl: on the Select it
                  validates but renders no asterisk, so this field read as
                  optional while silently blocking every submit. */}
              <FormControl
                id="datasource-field-user_id"
                fullWidth
                required
                error={!!errors.user_id}
              >
                <InputLabel id="datasourceform-user-label">User</InputLabel>
                <Select
                  labelId="datasourceform-user-label"
                  name="user_id"
                  value={datasource.user_id}
                  onChange={handleChange}
                >
                  {users.map((user) => (
                    <MenuItem key={user.id} value={user.id}>
                      {user.attributes.name}
                    </MenuItem>
                  ))}
                </Select>
                {errors.user_id && (
                  <FormHelperText>{errors.user_id}</FormHelperText>
                )}
              </FormControl>
            </Grid>
            <Grid item xs={12}>
              <FormControl
                id="datasource-field-db_source_type"
                fullWidth
                required
                error={!!errors.db_source_type}
              >
                <InputLabel id="datasourceform-vector-database-type-label">
                  Vector Database Type
                </InputLabel>
                <Select
                  labelId="datasourceform-vector-database-type-label"
                  name="db_source_type"
                  value={datasource.db_source_type || ""}
                  onChange={handleChange}
                >
                  {vectorStores.map((code) => {
                    const vendorData = getVendorData(code, "vectorStore");
                    return (
                      <MenuItem key={code} value={code}>
                        <Box sx={{ display: "flex", alignItems: "center" }}>
                          <img
                            src={vendorData.logo}
                            alt={vendorData.name}
                            style={{
                              width: 24,
                              height: 24,
                              marginRight: 8,
                              objectFit: "contain",
                            }}
                          />
                          {vendorData.name}
                        </Box>
                      </MenuItem>
                    );
                  })}
                </Select>
                {errors.db_source_type && (
                  <FormHelperText>{errors.db_source_type}</FormHelperText>
                )}
              </FormControl>
              {vectorStoreHelpText && (
                <Paper
                  elevation={0}
                  sx={{
                    mt: 1,
                    p: 1,
                    bgcolor: "info.light",
                    color: "info.contrastText",
                    display: "flex",
                    alignItems: "center",
                  }}
                >
                  <InfoIcon sx={{ mr: 1 }} />
                  <Typography variant="body2">{vectorStoreHelpText}</Typography>
                </Paper>
              )}
            </Grid>
            <Grid item xs={12}>
              <Box id="datasource-field-embedder_id">
                <EmbedderPicker
                  id="datasourceform-embedder"
                  value={datasource.embedder_id}
                  currentName={datasource.embedder_name}
                  minPrivacy={Number(datasource.privacy_score) || 0}
                  required
                  error={errors.embedder_id}
                  helperText="Turns this data source's documents and queries into vectors. Pick an existing one or create one."
                  onChange={(value, row) =>
                    setDatasource((prev) => ({
                      ...prev,
                      embedder_id: value,
                      embedder_name: row?.attributes?.name || prev.embedder_name,
                    }))
                  }
                />
              </Box>
            </Grid>
            <Grid item xs={12}>
              {/* One privacy control everywhere (UX review M4): a named level
                  with the 0–100 score alongside. */}
              <PrivacyLevelInput
                value={datasource.privacy_score}
                onChange={(score) => setDatasource((prev) => ({ ...prev, privacy_score: score }))}
                error={!!errors.privacy_score}
                helperText={errors.privacy_score}
                checkProviders
              />
            </Grid>
            <Grid item xs={12}>
              <PublishSwitch
                permission={P.DATASOURCES_PUBLISH}
                workspaceId={datasource.workspace_id ?? null}
                checked={datasource.active}
                onChange={handleSwitchChange}
                name="active"
                label="Active"
              />
            </Grid>
          </Grid>

          <StyledAccordion>
            <AccordionSummary expandIcon={<ExpandMoreIcon />}>
              <Typography>Vector Database Access Details</Typography>
            </AccordionSummary>
            <AccordionDetails>
              <Grid container spacing={3}>
                <Grid item xs={12}>
                  <TextField
                    fullWidth
                    label="Database / Namespace Name"
                    name="db_name"
                    value={datasource.db_name}
                    onChange={handleChange}
                  />
                </Grid>
                <Grid item xs={12}>
                  <TextField
                    fullWidth
                    label="Connection String"
                    name="db_conn_string"
                    value={datasource.db_conn_string}
                    onChange={handleChange}
                  />
                </Grid>
                <Grid item xs={12}>
                  <TextField
                    fullWidth
                    label="API Key"
                    name="db_conn_api_key"
                    type={showDbConnApiKey ? "text" : "password"}
                    value={datasource.db_conn_api_key}
                    onChange={handleChange}
                    InputProps={{
                      endAdornment: (
                        <InputAdornment position="end">
                          <IconButton
                            onClick={() =>
                              setShowDbConnApiKey(!showDbConnApiKey)
                            }
                            edge="end"
                          >
                            {showDbConnApiKey ? (
                              <VisibilityOff />
                            ) : (
                              <Visibility />
                            )}
                          </IconButton>
                        </InputAdornment>
                      ),
                    }}
                  />
                </Grid>
                <Grid item xs={12}>
                  <AllowInternalHostSwitch
                    checked={datasource.allow_internal_host}
                    onChange={(v) => setDatasource((prev) => ({ ...prev, allow_internal_host: v }))}
                    target="this data source's vector store host (from its connection string)"
                  />
                </Grid>
              </Grid>
            </AccordionDetails>
          </StyledAccordion>

          <StyledAccordion>
            <AccordionSummary expandIcon={<ExpandMoreIcon />}>
              <Typography>Additional Information</Typography>
            </AccordionSummary>
            <AccordionDetails>
              <Grid container spacing={3}>
                <Grid item xs={12}>
                  <TextField
                    fullWidth
                    label="Long Description"
                    name="long_description"
                    value={datasource.long_description}
                    onChange={handleChange}
                    multiline
                    rows={4}
                  />
                </Grid>
                <Grid item xs={12}>
                  <TextField
                    fullWidth
                    label="Icon URL"
                    name="icon"
                    value={datasource.icon}
                    onChange={handleChange}
                  />
                </Grid>
                <Grid item xs={12}>
                  <TextField
                    fullWidth
                    label="Add Tag"
                    value={newTag}
                    onChange={(e) => setNewTag(e.target.value)}
                    onKeyPress={(e) => {
                      if (e.key === "Enter") {
                        e.preventDefault();
                        handleAddTag();
                      }
                    }}
                    InputProps={{
                      endAdornment: (
                        <InputAdornment position="end">
                          <Button onClick={handleAddTag}>Add</Button>
                        </InputAdornment>
                      ),
                    }}
                  />
                </Grid>
                <Grid item xs={12}>
                  <Box sx={{ display: "flex", flexWrap: "wrap", gap: 0.5 }}>
                    {datasource.tags.map((tag, index) => (
                      <Chip
                        key={index}
                        label={tag}
                        onDelete={() => handleDeleteTag(tag)}
                      />
                    ))}
                  </Box>
                </Grid>
              </Grid>
            </AccordionDetails>
          </StyledAccordion>

          {id && (
            <StyledAccordion>
              <AccordionSummary expandIcon={<ExpandMoreIcon />}>
                <Typography>File Quick Upload</Typography>
              </AccordionSummary>
              <AccordionDetails>
                <Typography variant="body2" color="text.secondary" paragraph>
                  Upload documentation to be processed for this datasource.
                  These files will be processed, chunked, and embedded into your
                  chosen data store.
                </Typography>

                <List>
                  {files.map((file) => (
                    <ListItem key={file.id}>
                      <ListItemText
                        primary={file.attributes.file_name}
                        secondary={
                          <>
                            {`Size: ${file.attributes.length} bytes`}
                            <br />
                            {file.attributes.last_processed_on &&
                            file.attributes.last_processed_on !==
                              "0001-01-01T00:00:00Z"
                              ? `Last processed: ${new Date(
                                  file.attributes.last_processed_on,
                                ).toLocaleString()}`
                              : "Not processed"}
                          </>
                        }
                      />
                      <ListItemSecondaryAction>
                        <IconButton
                          edge="end"
                          aria-label="delete"
                          onClick={() => handleDeleteFile(file.id)}
                        >
                          <DeleteIcon />
                        </IconButton>
                      </ListItemSecondaryAction>
                    </ListItem>
                  ))}
                </List>

                <input
                  type="file"
                  ref={fileInputRef}
                  style={{ display: "none" }}
                  onChange={handleFileUpload}
                />

                <Box sx={{ display: "flex", gap: 2, mt: 2 }}>
                  <PrimaryOutlineButton
                    variant="contained"
                    startIcon={<CloudUploadIcon />}
                    onClick={() => fileInputRef.current.click()}
                  >
                    Upload Additional Datasource Documentation
                  </PrimaryOutlineButton>

                  <Can permission={P.DATASOURCES_EXECUTE} workspaceId={originalWorkspaceId ?? undefined}>
                    <Button
                      variant="contained"
                      color="secondary"
                      onClick={handleStartProcessing}
                      disabled={files.length === 0}
                      startIcon={<AutorenewIcon />}
                    >
                      Start Processing
                    </Button>
                  </Can>
                </Box>
              </AccordionDetails>
            </StyledAccordion>
          )}

          <ResourceTracingSection
            resourceLabel="data source"
            contentModeMax={datasource.tracing_content_mode_max}
            onContentModeMaxChange={(v) => setDatasource((prev) => ({ ...prev, tracing_content_mode_max: v }))}
          />

          <IdentityRequirementsSection
            resourceLabel="data source"
            value={datasource.identity_requirements}
            onChange={(v) => setDatasource((prev) => ({ ...prev, identity_requirements: v }))}
            errors={validateIdentityRequirements(datasource.identity_requirements)}
          />

          {isEnterprise && (
            <Box sx={{ mt: 3 }}>
              <EndpointTokenAuthSection {...tokenAuth.sectionProps} />
            </Box>
          )}

          {/* Governance metadata (Enterprise; hidden when no schema applies) */}
          <GovernedMetadataFields
            objectType="datasource"
            value={governedMetadata}
            onChange={(next) => {
              setGovernedMetadata(next);
              setMetadataErrors({});
            }}
            errors={metadataErrors}
          />

          {/* Workspace (Enterprise): where it is created; on edit, the move control. */}
          <Box sx={{ mt: 3 }}>
            <WorkspaceSelect
              permission={P.DATASOURCES_WRITE}
              value={datasource.workspace_id}
              onChange={(ws) => {
                setDatasource((prev) => ({ ...prev, workspace_id: ws }));
                setWorkspaceError("");
              }}
              disabled={Boolean(id) && !canMove}
              error={workspaceError}
              helperText={id ? "Moving it to another Workspace needs write in both." : "The Workspace it is created in."}
            />
          </Box>

          {/* Edge Availability Section (Enterprise only) */}
          <EdgeAvailabilitySection
            value={datasource.namespace}
            onChange={handleNamespaceChange}
            defaultExpanded={false}
          />

          <Box mt={4} display="flex" gap={2}>
            <SecondaryOutlineButton onClick={handleCancel}>
              Cancel
            </SecondaryOutlineButton>
            <PrimaryButton variant="contained" type="submit">
              {id ? "Update data source" : "Add data source"}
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

export default DatasourceForm;
