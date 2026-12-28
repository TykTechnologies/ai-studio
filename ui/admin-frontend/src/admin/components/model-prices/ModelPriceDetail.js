import React, { useState, useEffect} from "react";
import { useParams, useNavigate } from "react-router-dom";
import apiClient from "../../utils/apiClient";
import {
  Typography,
  CircularProgress,
  Box,
  Grid,
} from "@mui/material";
import EditIcon from "@mui/icons-material/Edit";
import ArrowBackIcon from "@mui/icons-material/ArrowBack";
import {
  SecondaryLinkButton,
  TitleBox,
  ContentBox,
  FieldLabel,
  FieldValue,
  PrimaryButton,
} from "../../styles/sharedStyles";
import { getVendorName, getVendorLogo } from "../../utils/vendorLogos";
import { longCacheWriteLabel, longCacheWriteUnset, CACHE_WRITE_UNSET, CACHE_READ_UNSET } from "../../utils/longCacheWrites";
import { ManagedBadge, ManagedLock, ExternalIdField, useManagedDetail } from "../common/ExternallyManaged";

const SectionTitle = ({ children }) => (
  <Typography variant="h6" gutterBottom sx={{ mt: 3, mb: 2 }}>
    {children}
  </Typography>
);

const ModelPriceDetail = () => {
  const [price, setPrice] = useState(null);
  const [loading, setLoading] = useState(true);
  const { id } = useParams();
  const navigate = useNavigate();

  useEffect(() => {
    fetchPriceDetails();
  }, [id]);

  const fetchPriceDetails = async () => {
    try {
      const response = await apiClient.get(`/model-prices/${id}`);
      setPrice(response.data.data);
      setLoading(false);
    } catch (error) {
      console.error("Error fetching Model Price details", error);
      setLoading(false);
    }
  };

  const { managedBy, externalId, locked: managedLocked } = useManagedDetail(price);

  if (loading) return <CircularProgress />;
  if (!price) return <Typography>Model Price not found</Typography>;

  return (
    <>
      <TitleBox top="var(--studio-header-height)">
        <Typography variant="headingXLarge">
          Model price details
          <ManagedBadge managedBy={managedBy} />
        </Typography>
        <SecondaryLinkButton
          startIcon={<ArrowBackIcon />}
          onClick={() => navigate("/admin/model-prices")}
          color="inherit"
        >
          Back to model prices
        </SecondaryLinkButton>
      </TitleBox>
      <ContentBox>
        <ExternalIdField externalId={externalId} />
        <SectionTitle>Basic Information</SectionTitle>
        <Grid container spacing={2}>
          <Grid item xs={4}>
            <FieldLabel>Model Name:</FieldLabel>
          </Grid>
          <Grid item xs={8}>
            <FieldValue>{price.attributes.model_name}</FieldValue>
          </Grid>
          <Grid item xs={4}>
            <FieldLabel>Vendor:</FieldLabel>
          </Grid>
          <Grid item xs={8}>
            <Box display="flex" alignItems="center">
              <img
                src={getVendorLogo(price.attributes.vendor)}
                alt={price.attributes.vendor}
                style={{ width: 24, height: 24, marginRight: 8 }}
              />
              <FieldValue>{getVendorName(price.attributes.vendor)}</FieldValue>
            </Box>
          </Grid>
          <Grid item xs={4}>
            <FieldLabel>Cost per Million Input Tokens:</FieldLabel>
          </Grid>
          <Grid item xs={8}>
            <FieldValue>
              {`${(price.attributes.cpit * 1000000).toFixed(2)} ${price.attributes.currency}`}
            </FieldValue>
          </Grid>
          <Grid item xs={4}>
            <FieldLabel>Cost per Million Output Tokens:</FieldLabel>
          </Grid>
          <Grid item xs={8}>
            <FieldValue>
              {`${(price.attributes.cpt * 1000000).toFixed(2)} ${price.attributes.currency}`}
            </FieldValue>
          </Grid>
          <Grid item xs={4}>
            <FieldLabel>Cost per Million Cache Write Tokens:</FieldLabel>
          </Grid>
          <Grid item xs={8}>
            <FieldValue>
              {price.attributes.cache_write_pt
                ? `${(price.attributes.cache_write_pt * 1000000).toFixed(2)} ${price.attributes.currency}`
                : CACHE_WRITE_UNSET}
            </FieldValue>
          </Grid>
          <Grid item xs={4}>
            <FieldLabel>{longCacheWriteLabel(price.attributes.vendor)}:</FieldLabel>
          </Grid>
          <Grid item xs={8}>
            <FieldValue>
              {price.attributes.cache_write_1h_pt
                ? `${(price.attributes.cache_write_1h_pt * 1000000).toFixed(2)} ${price.attributes.currency}`
                : longCacheWriteUnset(price.attributes.vendor) || "Not set"}
            </FieldValue>
          </Grid>
          <Grid item xs={4}>
            <FieldLabel>Cost per Million Cache Read Tokens:</FieldLabel>
          </Grid>
          <Grid item xs={8}>
            <FieldValue>
              {price.attributes.cache_read_pt
                ? `${(price.attributes.cache_read_pt * 1000000).toFixed(2)} ${price.attributes.currency}`
                : CACHE_READ_UNSET}
            </FieldValue>
          </Grid>
          <Grid item xs={4}>
            <FieldLabel>Currency:</FieldLabel>
          </Grid>
          <Grid item xs={8}>
            <FieldValue>{price.attributes.currency}</FieldValue>
          </Grid>
        </Grid>

        <Box mt={4} display="flex" justifyContent="flex-end">
          <ManagedLock locked={managedLocked} managedBy={managedBy}>
            <PrimaryButton
              variant="contained"
              startIcon={<EditIcon />}
              onClick={() => navigate(`/admin/model-prices/edit/${id}`)}
            >
              Edit model price
            </PrimaryButton>
          </ManagedLock>
        </Box>
      </ContentBox>
    </>
  );
};

export default ModelPriceDetail;
