import React, { useState, useEffect } from "react";
import apiClient from "../../utils/apiClient";
import {
  TextField,
  Box,
  Typography,
  Grid,
  Snackbar,
  Alert,
  Tooltip,
  InputAdornment,
  IconButton,
  Select,
  MenuItem,
  FormControl,
  InputLabel,
  Dialog,
  DialogTitle,
  DialogContent,
  DialogActions,
  DialogContentText,
  Button
} from "@mui/material";
import { useNavigate, useParams, Link } from "react-router-dom";
import ArrowBackIcon from "@mui/icons-material/ArrowBack";
import HelpOutlineIcon from "@mui/icons-material/HelpOutline";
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
import {
  getVendorName,
  getVendorLogo,
  getVendorCodes,
} from "../../utils/vendorLogos";
import { longCacheWriteLabel, longCacheWriteTooltip, longCacheWriteUnset, CACHE_WRITE_UNSET, CACHE_READ_UNSET } from "../../utils/longCacheWrites";
import {
  ManagedEditBanner,
  ManagedReadOnlyNotice,
  useManagedForm,
  withoutExternalRef,
} from "../common/ExternallyManaged";

const TooltipTextField = ({ tooltip, ...props }) => (
  <Tooltip title={tooltip} placement="top-start" arrow>
    <TextField
      {...props}
      InputProps={{
        ...props.InputProps,
        endAdornment: (
          <InputAdornment position="end">
            <IconButton edge="end" size="small">
              <HelpOutlineIcon fontSize="small" />
            </IconButton>
          </InputAdornment>
        ),
      }}
    />
  </Tooltip>
);

const ModelPriceForm = () => {
  const [price, setPrice] = useState({
    model_name: "",
    vendor: "",
    cpit: 0,
    cpt: 0,
    cache_write_pt: 0,
    cache_write_1h_pt: 0,
    cache_read_pt: 0,
    currency: "USD",
  });

  const [displayPrice, setDisplayPrice] = useState({
    cpit_million: 0,
    cpt_million: 0,
    cache_write_pt_million: 0,
    cache_write_1h_pt_million: 0,
    cache_read_pt_million: 0,
  });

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

  // Unsaved-changes tracking over the editable price fields.
  const { markSaved } = useUnsavedForm(
    {
      model_name: price.model_name,
      vendor: price.vendor,
      cpit: price.cpit,
      cpt: price.cpt,
      cache_write_pt: price.cache_write_pt,
      cache_write_1h_pt: price.cache_write_1h_pt,
      cache_read_pt: price.cache_read_pt,
      currency: price.currency,
    },
    { ready: !id || loaded }
  );
  const confirmNavigation = useConfirmNavigation();
  const handleCancel = () => confirmNavigation(() => navigate("/admin/model-prices"));

  useEffect(() => {
    if (id) {
      fetchPrice();
    }
  }, [id]);

  const fetchPrice = async () => {
    try {
      const response = await apiClient.get(`/model-prices/${id}`);
      // external_id and managed_by stay out of the form state, so a save
      // never sends them.
      setPrice(withoutExternalRef(response.data.data.attributes));
      setManagedBy(response.data.data.attributes.managed_by || "");
      // Convert per-token to per-million for display
      setDisplayPrice({
        cpit_million: response.data.data.attributes.cpit * 1000000,
        cpt_million: response.data.data.attributes.cpt * 1000000,
        cache_write_pt_million: response.data.data.attributes.cache_write_pt * 1000000,
        cache_write_1h_pt_million: (response.data.data.attributes.cache_write_1h_pt || 0) * 1000000,
        cache_read_pt_million: response.data.data.attributes.cache_read_pt * 1000000,
      });
      setLoaded(true);
    } catch (error) {
      console.error("Error fetching Model Price", error);
      setSnackbar({
        open: true,
        message: "Failed to fetch Model Price details",
        severity: "error",
      });
    }
  };

  const handleChange = (e) => {
    const { name, value } = e.target;
    if (name.endsWith("_million")) {
      setDisplayPrice((prev) => ({
        ...prev,
        [name]: parseFloat(value) || 0,
      }));
      // Update the actual price state with per-token values
      const perTokenName = name.slice(0, -"_million".length); // cpit_million -> cpit
      setPrice((prev) => ({
        ...prev,
        [perTokenName]: (parseFloat(value) || 0) / 1000000,
      }));
    } else {
      setPrice((prev) => ({
        ...prev,
        [name]: value,
      }));
    }
  };

  const validateForm = () => {
    const newErrors = {};
    if (!price.model_name.trim())
      newErrors.model_name = "Model name is required";
    if (!price.vendor.trim()) newErrors.vendor = "Vendor is required";
    if (!price.currency.trim()) newErrors.currency = "Currency is required";
    setErrors(newErrors);
    return Object.keys(newErrors).length === 0;
  };

  const handleCloseSnackbar = (event, reason) => {
    if (reason === "clickaway") {
      return;
    }
    setSnackbar({ ...snackbar, open: false });
  };

  const [recalculateDialogOpen, setRecalculateDialogOpen] = useState(false);

  const handleSubmit = async (e, shouldRecalculate = false) => {
    e.preventDefault();
    if (!validateForm()) return;

    const priceData = {
      data: {
        type: "ModelPrice",
        attributes: price,
      },
    };

    try {
      if (id) {
        if (shouldRecalculate) {
          await apiClient.patch(`/model-prices/${id}/recalculate`, priceData);
        } else {
          await apiClient.patch(`/model-prices/${id}`, priceData);
        }
      } else {
        await apiClient.post("/model-prices", priceData);
      }

      markSaved();
      navigate("/admin/model-prices", {
        state: {
          snackbar: {
            message: id
              ? shouldRecalculate
                ? "Model Price updated and historical costs recalculated successfully"
                : "Model Price updated successfully"
              : "Model Price created successfully",
            severity: "success",
          },
        },
      });
    } catch (error) {
      console.error("Error saving Model Price", error);
      setSnackbar({
        open: true,
        message: "Failed to save Model Price. Please try again.",
        severity: "error",
      });
    }
  };

  const handleRecalculateConfirm = (e) => {
    setRecalculateDialogOpen(false);
    handleSubmit(e, true);
  };

  const renderVendorMenuItem = (vendorCode) => {
    const name = getVendorName(vendorCode);
    const logo = getVendorLogo(vendorCode);

    return (
      <MenuItem value={vendorCode} key={vendorCode}>
        <Box sx={{ display: "flex", alignItems: "center", width: "100%" }}>
          <img
            src={logo}
            alt={name}
            style={{
              width: 24,
              height: 24,
              marginRight: 8,
              objectFit: "contain",
            }}
          />
          <Typography>{name}</Typography>
        </Box>
      </MenuItem>
    );
  };

  if (managedLocked) {
    return <ManagedReadOnlyNotice managedBy={managedBy} backTo={`/admin/model-prices/${id}`} />;
  }

  return (
    <>
      <TitleBox top="var(--studio-header-height)">
        <Typography variant="headingXLarge">
          {id ? "Edit model price" : "Add model price"}
        </Typography>
        <SecondaryLinkButton
          startIcon={<ArrowBackIcon />}
          component={Link}
          to="/admin/model-prices"
          color="inherit"
        >
          Back to model prices
        </SecondaryLinkButton>
      </TitleBox>
      <Box sx={{ p: 3 }}>
        <Typography variant="bodyLargeDefault" color="text.defaultSubdued">Model Prices define the cost per million tokens for using different language models. You can set the cost per million tokens for input and output, the provider, and the currency. This helps track usage costs, allowing you to manage and optimize expenses when interacting with different models.</Typography>
      </Box>
      <ContentBox>
        <Box component="form" onSubmit={handleSubmit}>
          <ManagedEditBanner managedBy={managedBy} />
          <Grid container spacing={3}>
            <Grid item xs={12}>
              <TooltipTextField
                fullWidth
                label="Model Name"
                name="model_name"
                value={price.model_name}
                onChange={handleChange}
                error={!!errors.model_name}
                helperText={errors.model_name}
                required
                autoComplete="off"
                tooltip="The name of the language model (e.g., 'gpt-3.5-turbo', 'text-davinci-003')"
              />
            </Grid>
            <Grid item xs={12}>
              <FormControl fullWidth error={!!errors.vendor}>
                <InputLabel id="modelpriceform-vendor-label">Vendor</InputLabel>
                <Select
                  labelId="modelpriceform-vendor-label"
                  name="vendor"
                  value={price.vendor}
                  onChange={handleChange}
                  required
                >
                  {getVendorCodes().map(renderVendorMenuItem)}
                </Select>
                {errors.vendor && (
                  <Typography color="error" variant="caption">
                    {errors.vendor}
                  </Typography>
                )}
              </FormControl>
            </Grid>
            <Grid item xs={12}>
              <TooltipTextField
                fullWidth
                label="Cost per Million Input Tokens"
                name="cpit_million"
                type="number"
                inputProps={{ step: 0.01, min: 0, inputMode: "decimal" }}
                value={displayPrice.cpit_million}
                onChange={(e) => handleChange({
                  target: {
                    name: e.target.name,
                    value: e.target.value.replace(',', '.')
                  }
                })}
                required
                tooltip="The cost per million input tokens (e.g., 0.40 for $0.40 per million tokens)"
              />
            </Grid>
            <Grid item xs={12}>
              <TooltipTextField
                fullWidth
                label="Cost per Million Output Tokens"
                name="cpt_million"
                type="number"
                inputProps={{ step: 0.01, min: 0, inputMode: "decimal" }}
                value={displayPrice.cpt_million}
                onChange={(e) => handleChange({
                  target: {
                    name: e.target.name,
                    value: e.target.value.replace(',', '.')
                  }
                })}
                required
                tooltip="The cost per million output tokens (e.g., 0.40 for $0.40 per million tokens)"
              />
            </Grid>
            <Grid item xs={12}>
              <TooltipTextField
                fullWidth
                label="Cost per Million Cache Write Tokens"
                name="cache_write_pt_million"
                type="number"
                inputProps={{ step: 0.01, min: 0, inputMode: "decimal" }}
                value={displayPrice.cache_write_pt_million}
                onChange={(e) => handleChange({
                  target: {
                    name: e.target.name,
                    value: e.target.value.replace(',', '.')
                  }
                })}
                required
                helperText={Number(displayPrice.cache_write_pt_million) ? "" : CACHE_WRITE_UNSET}
                tooltip="The cost per million tokens for writing to the cache (e.g., 0.20 for $0.20 per million tokens). At 0, these tokens are billed at the input price."
              />
            </Grid>
            <Grid item xs={12}>
              <TooltipTextField
                fullWidth
                label={longCacheWriteLabel(price.vendor)}
                name="cache_write_1h_pt_million"
                type="number"
                inputProps={{ step: 0.01, min: 0, inputMode: "decimal" }}
                value={displayPrice.cache_write_1h_pt_million}
                onChange={(e) => handleChange({
                  target: {
                    name: e.target.name,
                    value: e.target.value.replace(',', '.')
                  }
                })}
                helperText={Number(displayPrice.cache_write_1h_pt_million) ? "" : longCacheWriteUnset(price.vendor)}
                tooltip={longCacheWriteTooltip(price.vendor)}
              />
            </Grid>
            <Grid item xs={12}>
              <TooltipTextField
                fullWidth
                label="Cost per Million Cache Read Tokens"
                name="cache_read_pt_million"
                type="number"
                inputProps={{ step: 0.01, min: 0, inputMode: "decimal" }}
                value={displayPrice.cache_read_pt_million}
                onChange={(e) => handleChange({
                  target: {
                    name: e.target.name,
                    value: e.target.value.replace(',', '.')
                  }
                })}
                required
                helperText={Number(displayPrice.cache_read_pt_million) ? "" : CACHE_READ_UNSET}
                tooltip="The cost per million tokens for reading from the cache (e.g., 0.10 for $0.10 per million tokens). At 0, these tokens are billed at the input price."
              />
            </Grid>
            <Grid item xs={12}>
              <TooltipTextField
                fullWidth
                label="Currency"
                name="currency"
                value={price.currency}
                onChange={handleChange}
                error={!!errors.currency}
                helperText={errors.currency}
                required
                autoComplete="off"
                tooltip="The currency for the cost per token (e.g., USD)"
              />
            </Grid>
          </Grid>

          <Box mt={4}>
            <Box display="flex" gap={2}>
              <SecondaryOutlineButton onClick={handleCancel}>
                Cancel
              </SecondaryOutlineButton>
              <PrimaryButton variant="contained" type="submit">
                {id ? "Update Model Price" : "Add Model Price"}
              </PrimaryButton>
              {id && (
                <Button
                  variant="text"
                  sx={{
                    color: 'text.secondary',
                    textDecoration: 'underline',
                    '&:hover': {
                      backgroundColor: 'transparent',
                      textDecoration: 'underline'
                    }
                  }}
                  onClick={() => setRecalculateDialogOpen(true)}
                >
                  update and recalculate
                </Button>
              )}
            </Box>
          </Box>

          <Dialog
            open={recalculateDialogOpen}
            onClose={() => setRecalculateDialogOpen(false)}
          >
            <DialogTitle>confirm recalculation</DialogTitle>
            <DialogContent>
              <DialogContentText>
                this will update the model price and recalculate costs for all historical chat records using this model. this action should only be used if the previous price was incorrect and you want to fix historical records. if the price has changed due to vendor updates, use the standard "update model price" button instead. to price only requests recorded before the model had a price, use "backfill unpriced history" on the model prices list.
              </DialogContentText>
            </DialogContent>
            <DialogActions>
              <Button onClick={() => setRecalculateDialogOpen(false)}>cancel</Button>
              <Button onClick={handleRecalculateConfirm} color="secondary">
                confirm recalculation
              </Button>
            </DialogActions>
          </Dialog>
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

export default ModelPriceForm;
