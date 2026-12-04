import GovernedMetadataSummary from "../metadata/GovernedMetadataSummary";
import Section from "../common/Section";
import AuthPluginsSection from "../common/AuthPluginsSection";
import { EndpointTokenAuthSummary } from "../token-auth/EndpointTokenAuthSection";
import { useIsEnterprise } from "../../context/EditionContext";
import { P } from "../../rbac/permissions";
import Can from "../rbac/Can";
import UsedBySection from "../common/UsedBySection";
import PrivacyLevelChip from "../common/privacy/PrivacyLevelChip";
import React, { useState, useEffect, useCallback } from "react";
import { useParams, useNavigate, Link as RouterLink } from "react-router-dom";
import apiClient from "../../utils/apiClient";
import WorkspacePickDialog from "../workspaces/WorkspacePickDialog";
import useDatasourceClone from "./useDatasourceClone";
import {
  Typography,
  CircularProgress,
  Box,
  Grid,
  IconButton,
  Tooltip,
  Link,
  Chip,
  AccordionSummary,
  AccordionDetails,
} from "@mui/material";
import EditIcon from "@mui/icons-material/Edit";
import ArrowBackIcon from "@mui/icons-material/ArrowBack";
import ContentCopyIcon from "@mui/icons-material/ContentCopy";
import FiberManualRecordIcon from "@mui/icons-material/FiberManualRecord";
import ExpandMoreIcon from "@mui/icons-material/ExpandMore";
import {
  PrimaryOutlineButton,
  TitleBox,
  ContentBox,
  FieldLabel,
  FieldValue,
  PrimaryButton,
  StyledAccordion,
  SecondaryLinkButton
} from "../../styles/sharedStyles";
import {
  getVectorStoreName,
  getVectorStoreLogo,
  getEmbedderName,
  getEmbedderLogo,
} from "../../utils/vendorUtils";
import { ManagedBadge, ManagedLock, ExternalIdField, useManagedDetail } from "../common/ExternallyManaged";

const DatasourceDetails = () => {
  const isEnterprise = useIsEnterprise();
  const [datasource, setDatasource] = useState(null);
  const [owner, setOwner] = useState(null);
  const [cloneError, setCloneError] = useState("");
  const [loading, setLoading] = useState(true);
  const [copySuccess, setCopySuccess] = useState("");
  const { id } = useParams();
  const navigate = useNavigate();

  useEffect(() => {
    fetchDatasourceDetails();
  }, [id]);

  const fetchDatasourceDetails = async () => {
    try {
      const response = await apiClient.get(`/datasources/${id}`);
      const processedData = {
        ...response.data.data,
        attributes: {
          ...response.data.data.attributes,
          tags: response.data.data.attributes.tags.map((tag) =>
            typeof tag === "object" ? tag.attributes.name : tag,
          ),
        },
      };
      setDatasource(processedData);

      // Fetch owner details
      if (processedData.attributes.user_id) {
        const ownerResponse = await apiClient.get(
          `/users/${processedData.attributes.user_id}`,
        );
        setOwner(ownerResponse.data.data);
      }

      setLoading(false);
    } catch (error) {
      console.error("Error fetching datasource details", error);
      setLoading(false);
    }
  };

  // Server-side clone (keeps API keys); a caller who may write in several
  // Workspaces picks where the copy goes. Then edit the copy.
  const onCloned = useCallback((newDatasourceId) => navigate(`/admin/datasources/edit/${newDatasourceId}`), [navigate]);
  const onCloneError = useCallback((message) => setCloneError(message), []);
  const { startClone, dialogProps: cloneDialogProps } = useDatasourceClone({ onCloned, onError: onCloneError });
  const handleCloneDataSource = () => {
    setCloneError("");
    startClone(id);
  };

  const copyToClipboard = (text, field) => {
    navigator.clipboard.writeText(text).then(
      () => {
        setCopySuccess(`${field} copied!`);
        setTimeout(() => setCopySuccess(""), 2000);
      },
      (err) => {
        console.error("Could not copy text: ", err);
      },
    );
  };

  const { managedBy, externalId, locked: managedLocked } = useManagedDetail(datasource);

  if (loading) return <CircularProgress />;
  if (!datasource) return <Typography>Data source not found</Typography>;

  return (
    <>
      <TitleBox top="var(--studio-header-height)">
        <Typography variant="headingXLarge">
          Data source details
          <ManagedBadge managedBy={managedBy} />
        </Typography>
        <SecondaryLinkButton
          startIcon={<ArrowBackIcon />}
          onClick={() => navigate("/admin/datasources")}
          color="inherit"
        >
          Back to data sources
        </SecondaryLinkButton>
      </TitleBox>
      <ContentBox>
        <Section title="Basic Information">
          <ExternalIdField externalId={externalId} />
          <Grid container spacing={2}>
            <Grid item xs={3}>
              <FieldLabel>Name:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <FieldValue>{datasource.attributes.name}</FieldValue>
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Short Description:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <FieldValue>{datasource.attributes.short_description}</FieldValue>
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Owner:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <FieldValue>{owner ? owner.attributes.name : "Unknown"}</FieldValue>
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Vector Database Type:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <Box sx={{ display: "flex", alignItems: "center" }}>
                <img
                  src={getVectorStoreLogo(datasource.attributes.db_source_type)}
                  alt={getVectorStoreName(datasource.attributes.db_source_type)}
                  style={{
                    width: 24,
                    height: 24,
                    marginRight: 8,
                    objectFit: "contain",
                  }}
                />
                <FieldValue>
                  {getVectorStoreName(datasource.attributes.db_source_type)}
                </FieldValue>
              </Box>
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Embedder:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <Box sx={{ display: "flex", alignItems: "center", gap: 1 }}>
                {datasource.attributes.embed_vendor && (
                  <img
                    src={getEmbedderLogo(datasource.attributes.embed_vendor)}
                    alt={getEmbedderName(datasource.attributes.embed_vendor)}
                    style={{ width: 24, height: 24, objectFit: "contain" }}
                  />
                )}
                <FieldValue>
                  {datasource.attributes.embedder_id ? (
                    <Link
                      component={RouterLink}
                      to={`/admin/embedders/${datasource.attributes.embedder_id}`}
                    >
                      {datasource.attributes.embedder_name ||
                        `Embedder #${datasource.attributes.embedder_id}`}
                    </Link>
                  ) : (
                    "Not set"
                  )}
                  {datasource.attributes.embed_model &&
                    ` · ${datasource.attributes.embed_model} (${getEmbedderName(datasource.attributes.embed_vendor)})`}
                </FieldValue>
              </Box>
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Privacy Level:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <PrivacyLevelChip score={datasource.attributes.privacy_score} />
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Active:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <FieldValue>
                <FiberManualRecordIcon
                  sx={{
                    color: datasource.attributes.active ? "green" : "red",
                    verticalAlign: "middle",
                    marginRight: 1,
                  }}
                />
                {datasource.attributes.active ? "Active" : "Inactive"}
              </FieldValue>
            </Grid>
          </Grid>
        </Section>

        <UsedBySection resourcePath="datasources" id={id} objectLabel="data source" />

        <StyledAccordion>
          <AccordionSummary expandIcon={<ExpandMoreIcon />}>
            <Typography>Vector Database Access Details</Typography>
          </AccordionSummary>
          <AccordionDetails>
            <Grid container spacing={2}>
              <Grid item xs={3}>
                <FieldLabel>Database / Namespace Name:</FieldLabel>
              </Grid>
              <Grid item xs={9}>
                <FieldValue>
                  {datasource.attributes.db_name || "Not set"}
                </FieldValue>
              </Grid>
              <Grid item xs={3}>
                <FieldLabel>Connection String:</FieldLabel>
              </Grid>
              <Grid item xs={9}>
                <Box sx={{ display: "flex", alignItems: "center" }}>
                  <FieldValue>
                    {datasource.attributes.db_conn_string
                      ? "*".repeat(20)
                      : "Not set"}
                  </FieldValue>
                  {datasource.attributes.db_conn_string && (
                    <Tooltip title="Copy to clipboard" placement="top">
                      <IconButton
                        onClick={() =>
                          copyToClipboard(
                            datasource.attributes.db_conn_string,
                            "DB Connection String",
                          )
                        }
                      >
                        <ContentCopyIcon />
                      </IconButton>
                    </Tooltip>
                  )}
                </Box>
              </Grid>
              <Grid item xs={3}>
                <FieldLabel>API Key:</FieldLabel>
              </Grid>
              <Grid item xs={9}>
                <Box sx={{ display: "flex", alignItems: "center" }}>
                  <FieldValue>
                    {datasource.attributes.db_conn_api_key
                      ? "*".repeat(20)
                      : "Not set"}
                  </FieldValue>
                  {datasource.attributes.db_conn_api_key && (
                    <Tooltip title="Copy to clipboard" placement="top">
                      <IconButton
                        onClick={() =>
                          copyToClipboard(
                            datasource.attributes.db_conn_api_key,
                            "DB Connection API Key",
                          )
                        }
                      >
                        <ContentCopyIcon />
                      </IconButton>
                    </Tooltip>
                  )}
                </Box>
              </Grid>
            </Grid>
          </AccordionDetails>
        </StyledAccordion>

        <StyledAccordion>
          <AccordionSummary expandIcon={<ExpandMoreIcon />}>
            <Typography>Additional Information</Typography>
          </AccordionSummary>
          <AccordionDetails>
            <Grid container spacing={2}>
              <Grid item xs={3}>
                <FieldLabel>Long Description:</FieldLabel>
              </Grid>
              <Grid item xs={9}>
                <FieldValue>
                  {datasource.attributes.long_description}
                </FieldValue>
              </Grid>
              <Grid item xs={3}>
                <FieldLabel>Icon:</FieldLabel>
              </Grid>
              <Grid item xs={9}>
                <Box sx={{ display: "flex", alignItems: "center" }}>
                  <img
                    src={datasource.attributes.icon}
                    alt="Data source icon"
                    style={{
                      width: 50,
                      height: 50,
                      marginRight: 8,
                      objectFit: "contain",
                    }}
                  />
                  <Link
                    href={datasource.attributes.icon}
                    target="_blank"
                    rel="noopener noreferrer"
                    sx={{
                      maxWidth: "300px",
                      overflow: "hidden",
                      textOverflow: "ellipsis",
                      whiteSpace: "nowrap",
                    }}
                  >
                    {datasource.attributes.icon}
                  </Link>
                </Box>
              </Grid>
              <Grid item xs={3}>
                <FieldLabel>Tags:</FieldLabel>
              </Grid>
              <Grid item xs={9}>
                <Box>
                  {datasource.attributes.tags.map((tag) => (
                    <Chip
                      key={tag}
                      label={tag}
                      size="small"
                      sx={{ mr: 0.5, mb: 0.5 }}
                    />
                  ))}
                </Box>
              </Grid>
            </Grid>
          </AccordionDetails>
        </StyledAccordion>

        <AuthPluginsSection
          workspaceId={datasource.attributes.workspace_id}
          endpointPath="datasources"
          endpointId={id}
          noun="data source"
          writePermission={P.DATASOURCES_WRITE}
        />

        {isEnterprise && (
          <EndpointTokenAuthSummary
            resource="datasources"
            id={id}
            permission={P.DATASOURCES_WRITE}
            workspaceId={datasource.attributes.workspace_id ?? null}
          />
        )}

        <GovernedMetadataSummary
          objectType="datasource"
          values={datasource.governed_metadata}
          status={datasource.governed_metadata_status}
        />

        <Box
          mt={4}
          display="flex"
          justifyContent="space-between"
          alignItems="center"
        >
          <Box>
            <Typography color="success.main">{copySuccess}</Typography>
            {cloneError && <Typography color="error.main">{cloneError}</Typography>}
          </Box>
          <Box display="flex" gap={2}>
            <Can permission={P.DATASOURCES_WRITE} workspaceId={datasource.attributes.workspace_id}>
              <PrimaryOutlineButton
                variant="contained"
                color="secondary"
                onClick={handleCloneDataSource}
                startIcon={<ContentCopyIcon />}
              >
                Clone this data source
              </PrimaryOutlineButton>
              <ManagedLock locked={managedLocked} managedBy={managedBy}>
                <PrimaryButton
                  variant="contained"
                  startIcon={<EditIcon />}
                  onClick={() => navigate(`/admin/datasources/edit/${id}`)}
                >
                  Edit data source
                </PrimaryButton>
              </ManagedLock>
            </Can>
          </Box>
        </Box>
      </ContentBox>
      <WorkspacePickDialog {...cloneDialogProps} />
    </>
  );
};

export default DatasourceDetails;
