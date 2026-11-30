import React, { useState, useEffect, useCallback, memo, useMemo } from "react";
import { useNavigate } from "react-router-dom";
import apiClient from "../utils/apiClient";
import {
  Typography,
  Alert,
  Box,
  Dialog,
  DialogTitle,
  DialogContent,
  DialogActions,
  Button,
  Select,
  FormControl,
  InputLabel,
  MenuItem,
  Chip,
} from "@mui/material";
import AddIcon from "@mui/icons-material/Add";
import DataTable from "../components/common/DataTable";
import EmptyStateWidget from "../components/common/EmptyStateWidget";
import BulkDeleteConfirmationDialog from "../components/common/BulkDeleteConfirmationDialog";
import BulkResultAlert from "../components/common/BulkResultAlert";
import FeedbackSnackbar, { useFeedbackSnackbar } from "../components/common/FeedbackSnackbar";
import {
  TitleBox,
  ContentBox,
  PrimaryButton,
} from "../styles/sharedStyles";
import useListQuery from "../hooks/useListQuery";
import useBulkActions, { standardBulkActions } from "../hooks/useBulkActions";
import Can from "../components/rbac/Can";
import { P } from "../rbac/permissions";
import { listAll } from "../utils/listAll";
import {
  useWorkspaceColumn,
  useWorkspaceFilter,
  useWorkspaceAccess,
  WorkspaceFilter,
} from "../components/workspaces/workspaceFields";
import {
  ManagedBadge,
  managedByOf,
  useManagedListLock,
  lockRowActions,
  lockBulkActions,
} from "../components/common/ExternallyManaged";

const CatalogueList = memo(() => {
  const navigate = useNavigate();
  const { canOn, canAnywhere } = useWorkspaceAccess();
  const workspaceColumn = useWorkspaceColumn();
  const { workspaceId, setWorkspaceId, params: workspaceParams } = useWorkspaceFilter();
  const [catalogues, setCatalogues] = useState([]);
  const { isLocked } = useManagedListLock(catalogues);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [selectedCatalogue, setSelectedCatalogue] = useState(null);
  const { notify, snackbarProps } = useFeedbackSnackbar();
  const [modalOpen, setModalOpen] = useState(false);
  const [modalType, setModalType] = useState("");
  const [availableLLMs, setAvailableLLMs] = useState([]);
  const [catalogueLLMs, setCatalogueLLMs] = useState([]);
  const [selectedLLM, setSelectedLLM] = useState("");

  const { queryParams, updatePaginationData, searchTerm, tableProps } = useListQuery();

  const fetchCatalogues = useCallback(async () => {
    try {
      setLoading(true);
      const response = await apiClient.get("/catalogues", { params: { ...queryParams, ...workspaceParams } });
      setCatalogues(response.data.data || []);
      const totalCount = parseInt(response.headers["x-total-count"] || "0", 10);
      const totalPages = parseInt(response.headers["x-total-pages"] || "0", 10);
      updatePaginationData(totalCount, totalPages);
      setError("");
    } catch (error) {
      console.error("Error fetching catalogues", error);
      setError("Failed to load catalogs");
    } finally {
      setLoading(false);
    }
  }, [queryParams, workspaceParams, updatePaginationData]);

  useEffect(() => {
    fetchCatalogues();
  }, [fetchCatalogues]);

  // No /bulk endpoint for catalogues: deletes go one request per item.
  const bulk = useBulkActions({
    items: catalogues,
    resource: "catalogues",
    singular: "catalog",
    plural: "catalogs",
    notify,
    refresh: fetchCatalogues,
  });

  const handleDelete = async (id) => {
    try {
      await apiClient.delete(`/catalogues/${id}`);
      setCatalogues((current) => current.filter((catalogue) => catalogue.id !== id));
      notify("Catalog deleted successfully");
    } catch (error) {
      console.error("Error deleting catalog", error);
      notify("Failed to delete catalog", "error");
    }
  };

  const handleEdit = (id) => {
    navigate(`/admin/catalogs/llms/edit/${id}`);
  };

  const handleAddLLM = async () => {
    try {
      await apiClient.post(`/catalogues/${selectedCatalogue.id}/llms`, {
        data: { id: selectedLLM, type: "LLM" },
      });
      notify("Model provider added to catalog successfully");
      setModalOpen(false);
      fetchCatalogues();
    } catch (error) {
      console.error("Error adding LLM to catalog", error);
      notify("Failed to add model provider to catalog", "error");
    }
  };

  const handleRemoveLLM = async () => {
    try {
      await apiClient.delete(
        `/catalogues/${selectedCatalogue.id}/llms/${selectedLLM}`,
      );
      notify("Model provider removed from catalog successfully");
      setModalOpen(false);
      fetchCatalogues();
    } catch (error) {
      console.error("Error removing LLM from catalog", error);
      notify("Failed to remove model provider from catalog", "error");
    }
  };

  const handleOpenModal = async (type, catalogue) => {
    setSelectedCatalogue(catalogue);
    setModalType(type);
    if (type === "add") {
      try {
        const response = await listAll(apiClient, "/llms");
        setAvailableLLMs(
          response.data.data.filter((llm) => llm.attributes.active),
        );
      } catch (error) {
        console.error("Error fetching LLMs", error);
      }
    } else if (type === "remove") {
      try {
        const response = await apiClient.get(
          `/catalogues/${catalogue.id}/llms`,
        );
        setCatalogueLLMs(response.data.data);
      } catch (error) {
        console.error("Error fetching catalog LLMs", error);
      }
    }
    setModalOpen(true);
  };

  const handleCloseModal = () => {
    setModalOpen(false);
    setSelectedLLM("");
  };

  const handleAddCatalogue = () => {
    navigate("/admin/catalogs/llms/new");
  };

  const handleCatalogueClick = (catalogue) => {
    navigate(`/admin/catalogs/llms/${catalogue.id}`);
  };

  const getLLMNames = useCallback((catalogue) => {
    if (catalogue.attributes.llm_names) {
      return catalogue.attributes.llm_names;
    } else if (
      catalogue.attributes.llms &&
      Array.isArray(catalogue.attributes.llms)
    ) {
      return catalogue.attributes.llms.map((llm) => llm.attributes.name);
    }
    return [];
  }, []);

  const columns = useMemo(() => [
    { field: "name", headerName: "Name", sortable: true, renderCell: (catalogue) => (
      <>
        {catalogue.attributes.name}
        <ManagedBadge managedBy={managedByOf(catalogue)} />
      </>
    ) },
    {
      field: "llms",
      headerName: "Model providers",
      renderCell: (catalogue) => (
        <Box sx={{ display: "flex", flexWrap: "wrap", gap: 0.5 }}>
          {getLLMNames(catalogue).map((llmName, index) => (
            <Chip
              key={index}
              label={llmName}
              size="small"
              sx={{ marginRight: 0.5, marginBottom: 0.5 }}
            />
          ))}
        </Box>
      ),
    },
    ...(workspaceColumn ? [workspaceColumn] : []),
  ], [getLLMNames, workspaceColumn]);

  // Every row action changes the catalog, so each needs catalogues:write in
  // the catalog's Workspace: one in another Workspace is read-only.
  const canWrite = canAnywhere(P.CATALOGUES_WRITE);
  const writeOn = (catalogue) => canOn(catalogue?.attributes?.workspace_id, P.CATALOGUES_WRITE);
  // Deleting needs catalogues:delete in its Workspace, as on the server.
  const deleteOn = (catalogue) => canOn(catalogue?.attributes?.workspace_id, P.CATALOGUES_DELETE);

  const rowActions = lockRowActions([
    { key: "edit", label: "Edit catalog", onClick: (catalogue) => handleEdit(catalogue.id), hidden: (catalogue) => !writeOn(catalogue) },
    { key: "delete", label: "Delete catalog", onClick: (catalogue) => handleDelete(catalogue.id), hidden: (catalogue) => !deleteOn(catalogue) },
    { key: "add-llm", label: "Add model provider to catalog", onClick: (catalogue) => handleOpenModal("add", catalogue), hidden: (catalogue) => !writeOn(catalogue) },
    { key: "remove-llm", label: "Remove model provider from catalog", onClick: (catalogue) => handleOpenModal("remove", catalogue), hidden: (catalogue) => !deleteOn(catalogue) },
  ], isLocked);

  const bulkActions = useMemo(
    () => lockBulkActions(standardBulkActions({ run: bulk.run, requestDelete: bulk.requestDelete }), isLocked),
    [bulk.run, bulk.requestDelete, isLocked],
  );

  if (error && catalogues.length === 0) {
    return <Alert severity="error">{error}</Alert>;
  }

  return (
    <>
      <>
        <TitleBox top="var(--studio-header-height)">
          <Typography variant="headingXLarge">Model provider catalogs</Typography>
          <Can permission={P.CATALOGUES_WRITE} anywhere>
            <PrimaryButton
              variant="contained"
              startIcon={<AddIcon />}
              onClick={handleAddCatalogue}
            >
              Add catalog
            </PrimaryButton>
          </Can>
        </TitleBox>
        <Box sx={{ p: 3 }}>
          <Typography variant="bodyLargeDefault" color="text.defaultSubdued">Catalogs are collections of model providers that you can assign to specific teams to manage access easily.</Typography>
        </Box>
        <ContentBox>
          <WorkspaceFilter value={workspaceId} onChange={setWorkspaceId} sx={{ mb: 2 }} />
          <BulkResultAlert action={bulk.failures?.action} failures={bulk.failures?.failures} onClose={bulk.clearFailures} />
          <DataTable
            {...tableProps}
            ariaLabel="Model provider catalogs"
            searchPlaceholder="Search catalogs by name..."
            columns={columns}
            data={catalogues}
            loading={loading}
            onRowClick={handleCatalogueClick}
            actions={canWrite ? rowActions : undefined}
            {...(canWrite ? bulk.selectionProps : {})}
            bulkActions={canWrite ? bulkActions : undefined}
            emptyState={
              !searchTerm ? (
                <EmptyStateWidget
                  title="No catalogs found"
                  description="Click the button below to add a new catalog."
                  buttonText="Add Catalog"
                  buttonIcon={<AddIcon />}
                  onButtonClick={canWrite ? handleAddCatalogue : undefined}
                />
              ) : undefined
            }
          />
        </ContentBox>
      </>

      <Dialog open={modalOpen} onClose={handleCloseModal}>
        <DialogTitle>
          {modalType === "add"
            ? "Add model provider to catalog"
            : "Remove model provider from catalog"}
        </DialogTitle>
        <DialogContent>
          <FormControl fullWidth sx={{ mt: 2 }}>
            <InputLabel id="llm-select-label">Select model provider</InputLabel>
            <Select
              labelId="llm-select-label"
              value={selectedLLM}
              onChange={(e) => setSelectedLLM(e.target.value)}
              label="Select model provider"
            >
              {modalType === "add"
                ? availableLLMs.map((llm) => (
                    <MenuItem key={llm.id} value={llm.id}>
                      {llm.attributes.name}
                    </MenuItem>
                  ))
                : catalogueLLMs.map((llm) => (
                    <MenuItem key={llm.id} value={llm.id}>
                      {llm.attributes.name}
                    </MenuItem>
                  ))}
            </Select>
          </FormControl>
        </DialogContent>
        <DialogActions>
          <Button onClick={handleCloseModal}>Cancel</Button>
          <PrimaryButton
            onClick={modalType === "add" ? handleAddLLM : handleRemoveLLM}
            variant="contained"
            color="primary"
          >
            {modalType === "add" ? "Add" : "Remove"}
          </PrimaryButton>
        </DialogActions>
      </Dialog>

      <BulkDeleteConfirmationDialog
        open={bulk.deleteDialogOpen}
        resourcePath={null}
        objectLabel="catalog"
        objectLabelPlural="catalogs"
        items={bulk.deleteDialogItems}
        consequence="Teams assigned these catalogs lose access to the model providers in them."
        onConfirm={bulk.confirmDelete}
        onCancel={bulk.cancelDelete}
      />

      <FeedbackSnackbar {...snackbarProps} />
    </>
  );
});

CatalogueList.displayName = 'CatalogueList';

export default CatalogueList;
