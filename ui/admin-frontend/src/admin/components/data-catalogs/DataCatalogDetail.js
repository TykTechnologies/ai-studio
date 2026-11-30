import React, { useState, useEffect } from "react";
import { useParams, useNavigate, Link } from "react-router-dom";
import apiClient from "../../utils/apiClient";
import Section from "../common/Section";
import { CatalogueTeamsSection } from "../common/UsedBySection";
import {
  Typography,
  CircularProgress,
  Box,
  Grid,
  List,
  ListItem,
  ListItemText,
  Divider,
  Chip,
} from "@mui/material";
import ArrowBackIcon from "@mui/icons-material/ArrowBack";
import EditIcon from "@mui/icons-material/Edit";
import {
  SecondaryLinkButton,
  TitleBox,
  ContentBox,
  FieldLabel,
  FieldValue,
  PrimaryButton,
} from "../../styles/sharedStyles";
import Can from "../rbac/Can";
import { P } from "../../rbac/permissions";
import NotFound from "../../pages/NotFound";
import { ManagedBadge, ManagedLock, ExternalIdField, useManagedDetail } from "../common/ExternallyManaged";

const DataCatalogDetail = () => {
  const [catalog, setCatalog] = useState(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  // The catalog is gone or in a Workspace the caller cannot see.
  const [notFound, setNotFound] = useState(false);
  const { id } = useParams();
  const navigate = useNavigate();

  useEffect(() => {
    fetchDataCatalogDetails();
  }, [id]);

  const fetchDataCatalogDetails = async () => {
    try {
      const response = await apiClient.get(`/data-catalogues/${id}`);
      setCatalog(response.data.data);
      setLoading(false);
    } catch (error) {
      console.error("Error fetching data catalog details", error);
      if (error.response?.status === 404) setNotFound(true);
      else setError("Failed to load data catalog details");
      setLoading(false);
    }
  };

  const { managedBy, externalId, locked: managedLocked } = useManagedDetail(catalog);

  if (notFound) return <NotFound />;
  if (loading) return <CircularProgress />;
  if (error) return <Typography color="error">{error}</Typography>;
  if (!catalog) return <Typography>Data catalog not found</Typography>;

  return (
    <>
      <TitleBox top="var(--studio-header-height)">
        <Typography variant="headingXLarge">
          Data catalog details
          <ManagedBadge managedBy={managedBy} />
        </Typography>
        <SecondaryLinkButton
          startIcon={<ArrowBackIcon />}
          component={Link}
          to="/admin/catalogs/datasources"
          color="inherit"
        >
          Back to catalogs
        </SecondaryLinkButton>
      </TitleBox>
      <ContentBox>
        <Section title="Catalog Information">
          <ExternalIdField externalId={externalId} />
          <Grid container spacing={2}>
            <Grid item xs={3}>
              <FieldLabel>Name:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <FieldValue>{catalog.attributes.name}</FieldValue>
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Short Description:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <FieldValue>{catalog.attributes.short_description}</FieldValue>
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Long Description:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <FieldValue>{catalog.attributes.long_description}</FieldValue>
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Icon:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <FieldValue>{catalog.attributes.icon}</FieldValue>
            </Grid>
          </Grid>
        </Section>

        <Section title="Data sources">
          <List>
            {catalog.attributes.datasources &&
            catalog.attributes.datasources.length > 0 ? (
              catalog.attributes.datasources.map((datasource) => (
                <React.Fragment key={datasource.id}>
                  <ListItem>
                    <ListItemText
                      primary={datasource.attributes.name}
                      secondary={datasource.attributes.short_description}
                    />
                  </ListItem>
                  <Divider />
                </React.Fragment>
              ))
            ) : (
              <ListItem>
                <ListItemText primary="No data sources in this catalog" />
              </ListItem>
            )}
          </List>
        </Section>

        <Section title="Tags">
          <Box>
            {catalog.attributes.tags && catalog.attributes.tags.length > 0 ? (
              catalog.attributes.tags.map((tag) => (
                <Chip
                  key={tag.id}
                  label={tag.attributes.name}
                  sx={{ mr: 1, mb: 1 }}
                />
              ))
            ) : (
              <Typography>No tags for this catalog</Typography>
            )}
          </Box>
        </Section>

        <CatalogueTeamsSection resourcePath="data-catalogues" id={id} />

        <Box mt={4}>
          <Can permission={P.DATA_CATALOGUES_WRITE} workspaceId={catalog.attributes.workspace_id}>
            <ManagedLock locked={managedLocked} managedBy={managedBy}>
              <PrimaryButton
                variant="contained"
                startIcon={<EditIcon />}
                onClick={() => navigate(`/admin/catalogs/datasources/edit/${id}`)}
              >
                Edit catalog
              </PrimaryButton>
            </ManagedLock>
          </Can>
        </Box>
      </ContentBox>
    </>
  );
};

export default DataCatalogDetail;
