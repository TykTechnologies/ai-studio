import React, { useState, useEffect, useCallback, useMemo, memo } from "react";
import { useNavigate } from "react-router-dom";
import apiClient from "../utils/apiClient";
import { Typography, CircularProgress, Alert, Box } from "@mui/material";
import AddIcon from "@mui/icons-material/Add";
import DataTable from "../components/common/DataTable";
import EmptyStateWidget from "../components/common/EmptyStateWidget";
import DeleteConfirmationDialog from "../components/common/DeleteConfirmationDialog";
import BulkDeleteConfirmationDialog from "../components/common/BulkDeleteConfirmationDialog";
import BulkResultAlert from "../components/common/BulkResultAlert";
import FeedbackSnackbar, { useFeedbackSnackbar } from "../components/common/FeedbackSnackbar";
import EnterpriseFeatureBadge from "../components/common/EnterpriseFeatureBadge";
import {
  TitleBox,
  ContentBox,
  PrimaryButton,
} from "../styles/sharedStyles";
import useListQuery from "../hooks/useListQuery";
import useBulkActions, { standardBulkActions } from "../hooks/useBulkActions";
import useAdminData from "../hooks/useAdminData";
import Can from "../components/rbac/Can";
import { P } from "../rbac/permissions";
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
import { LogOnlyBadge } from "../components/filters/filterMode";

const FilterList = memo(() => {
  const navigate = useNavigate();
  const { config, loading: configLoading } = useAdminData();
  const { canOn, canAnywhere } = useWorkspaceAccess();
  const workspaceColumn = useWorkspaceColumn();
  const { workspaceId, setWorkspaceId, params: workspaceParams } = useWorkspaceFilter();
  const [filters, setFilters] = useState([]);
  const { isLocked } = useManagedListLock(filters);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [deleteTarget, setDeleteTarget] = useState(null);
  const { notify, snackbarProps } = useFeedbackSnackbar();

  const { queryParams, updatePaginationData, searchTerm, tableProps } = useListQuery();

  const fetchFilters = useCallback(async () => {
    try {
      setLoading(true);
      const response = await apiClient.get("/filters", { params: { ...queryParams, ...workspaceParams } });
      // The filters endpoint returns a bare array, not a { data } envelope.
      setFilters(Array.isArray(response.data) ? response.data : response.data?.data || []);
      const totalCount = parseInt(response.headers["x-total-count"] || "0", 10);
      const totalPages = parseInt(response.headers["x-total-pages"] || "0", 10);
      updatePaginationData(totalCount, totalPages);
      setError("");
    } catch (error) {
      console.error("Error fetching filters", error);
      setError("Failed to load filters");
    } finally {
      setLoading(false);
    }
  }, [queryParams, workspaceParams, updatePaginationData]);

  useEffect(() => {
    fetchFilters();
  }, [fetchFilters]);

  const bulk = useBulkActions({
    items: filters,
    resource: "filters",
    singular: "filter",
    plural: "filters",
    notify,
    refresh: fetchFilters,
  });

  const handleDelete = async (id) => {
    try {
      await apiClient.delete(`/filters/${id}`);
      notify("Filter deleted successfully");
      fetchFilters();
    } catch (error) {
      console.error("Error deleting filter", error);
      notify("Failed to delete filter", "error");
    }
  };

  const handleFilterClick = useCallback((filter) => {
    navigate(`/admin/filters/${filter.id}`);
  }, [navigate]);

  const handleAddFilter = useCallback(() => {
    navigate("/admin/filters/new");
  }, [navigate]);

  const columns = useMemo(() => [
    { field: "name", headerName: "Name", sortable: true, renderCell: (filter) => (
      <>
        {filter.attributes.name}
        <LogOnlyBadge attributes={filter.attributes} />
        <ManagedBadge managedBy={managedByOf(filter)} />
      </>
    ) },
    { field: "description", headerName: "Description", renderCell: (filter) => filter.attributes.description },
    {
      field: "kind",
      headerName: "Kind",
      renderCell: (filter) =>
        filter.attributes.kind === "guardrail"
          ? `Guardrail (${filter.attributes.config?.provider || "provider"})`
          : "Script",
    },
    {
      field: "response_filter",
      headerName: "Type",
      renderCell: (filter) => (filter.attributes.response_filter ? "Response" : "Request"),
    },
    ...(workspaceColumn ? [workspaceColumn] : []),
  ], [workspaceColumn]);

  // Edit needs filters:write and delete filters:delete, in the filter's Workspace: one in
  // another Workspace is read-only.
  const canWrite = canAnywhere(P.FILTERS_WRITE);
  const writeOn = useCallback((filter) => canOn(filter?.attributes?.workspace_id, P.FILTERS_WRITE), [canOn]);
  // Deleting needs the delete permission in the object's Workspace, as on
  // the server (row and bulk).
  const canDelete = canAnywhere(P.FILTERS_DELETE);
  const deleteOn = useCallback((filter) => canOn(filter?.attributes?.workspace_id, P.FILTERS_DELETE), [canOn]);

  const rowActions = useMemo(() => lockRowActions([
    { key: "edit", label: "Edit filter", onClick: (filter) => navigate(`/admin/filters/edit/${filter.id}`), hidden: (filter) => !writeOn(filter) },
    { key: "delete", label: "Delete filter", onClick: (filter) => setDeleteTarget(filter), hidden: (filter) => !deleteOn(filter) },
  ], isLocked), [navigate, writeOn, deleteOn, isLocked]);

  const bulkActions = useMemo(
    () => lockBulkActions(standardBulkActions({ run: bulk.run, requestDelete: bulk.requestDelete }), isLocked),
    [bulk.run, bulk.requestDelete, isLocked],
  );

  // Wait for config to load before checking enterprise status
  if (configLoading) {
    return <CircularProgress />;
  }

  if (error && filters.length === 0) {
    return <Alert severity="error">{error}</Alert>;
  }

  // Show enterprise badge if not enterprise edition
  if (config && !config.is_enterprise) {
    return (
      <>
        <TitleBox top="var(--studio-header-height)">
          <Typography variant="headingXLarge">Filters</Typography>
        </TitleBox>
        <ContentBox>
          <EnterpriseFeatureBadge
            feature="Advanced Request Filtering & Scripting"
            description="Create custom filters using Tengo scripting to process and modify data before it reaches the LLM or after tool execution. Remove PII, enforce policies, and transform data with powerful scripting capabilities."
          />
        </ContentBox>
      </>
    );
  }

  return (
    <>
      <>
        <TitleBox top="var(--studio-header-height)">
          <Typography variant="headingXLarge">Filters</Typography>
          <Can permission={P.FILTERS_WRITE} anywhere>
            <PrimaryButton
              variant="contained"
              startIcon={<AddIcon />}
              onClick={handleAddFilter}
            >
              Add filter
            </PrimaryButton>
          </Can>
        </TitleBox>
        <Box sx={{ p: 3 }}>
          <Typography variant="bodyLargeDefault" color="text.defaultSubdued">Filters are used as a security layer to process and modify data before it is passed to the LLM. For example, filters can remove personally identifiable information to ensure privacy.</Typography>
        </Box>
        <ContentBox>
          <WorkspaceFilter value={workspaceId} onChange={setWorkspaceId} sx={{ mb: 2 }} />
          <BulkResultAlert action={bulk.failures?.action} failures={bulk.failures?.failures} onClose={bulk.clearFailures} />
          <DataTable
            {...tableProps}
            ariaLabel="Filters"
            searchPlaceholder="Search filters by name..."
            columns={columns}
            data={filters}
            loading={loading}
            onRowClick={handleFilterClick}
            actions={canWrite || canDelete ? rowActions : undefined}
            {...(canDelete ? bulk.selectionProps : {})}
            bulkActions={canDelete ? bulkActions : undefined}
            emptyState={
              !searchTerm ? (
                <EmptyStateWidget
                  title="No filters created yet"
                  description="Click the button below to add a new filter."
                  buttonText="Add Filter"
                  buttonIcon={<AddIcon />}
                  onButtonClick={canWrite ? handleAddFilter : undefined}
                />
              ) : undefined
            }
          />
        </ContentBox>
      </>

      <DeleteConfirmationDialog
        open={Boolean(deleteTarget)}
        resourcePath="filters"
        objectLabel="filter"
        item={deleteTarget ? { id: deleteTarget.id, name: deleteTarget.attributes?.name } : null}
        consequence="Deleting it removes it from all of them; the model providers and apps that use it will run without this filter."
        onConfirm={() => {
          const id = deleteTarget?.id;
          setDeleteTarget(null);
          handleDelete(id);
        }}
        onCancel={() => setDeleteTarget(null)}
      />

      <BulkDeleteConfirmationDialog
        open={bulk.deleteDialogOpen}
        resourcePath="filters"
        objectLabel="filter"
        objectLabelPlural="filters"
        items={bulk.deleteDialogItems}
        consequence="Deleting them removes them from all of those; the model providers and apps that use them will run without these filters."
        onConfirm={bulk.confirmDelete}
        onCancel={bulk.cancelDelete}
      />

      <FeedbackSnackbar {...snackbarProps} />
    </>
  );
});

FilterList.displayName = 'FilterList';

export default FilterList;
