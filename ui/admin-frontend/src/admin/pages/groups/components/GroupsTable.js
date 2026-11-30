import React from "react";
import DataTable from "../../../components/common/DataTable";
import { Typography } from "@mui/material";
import CatalogueBadges from "./CatalogueBadges";
import { getFeatureFlags } from "../../../utils/featureUtils";
import {
  ManagedBadge,
  managedByOf,
  useManagedListLock,
  lockRowActions,
} from "../../../components/common/ExternallyManaged";

const GroupsTable = ({
  groups,
  page,
  pageSize,
  totalPages,
  handlePageChange,
  handlePageSizeChange,
  handleSearch,
  searchTerm,
  sortConfig,
  handleSortChange,
  handleGroupClick,
  handleEdit,
  handleDelete,
  handleManageMembers,
  handleManageCatalogs,
  features = {},
}) => {
  const { isPortalEnabled, isChatEnabled, isGatewayOnly } = getFeatureFlags(features);
  const { isLocked } = useManagedListLock(groups);

  const baseColumns = [
    { field: "id", headerName: "ID", sortable: true },
    {
      field: "attributes.name",
      headerName: "Name",
      sortable: true,
      renderCell: (item) => (
        <>
          {item.attributes.name}
          <ManagedBadge managedBy={managedByOf(item)} />
        </>
      )
    },
    {
      field: "attributes.user_count",
      headerName: "Members",
      renderCell: (item) => (
        <Typography variant="bodyMediumDefault">
          {item.attributes.user_count || 0}
        </Typography>
      )
    }
  ];

  const cataloguesColumn = {
    field: "attributes.catalogues",
    headerName: "Catalogs",
    renderCell: (item) => {
      const catalogues = isPortalEnabled
        ? item.attributes.catalogue_names || []
        : [];
      
      const dataCatalogues = item.attributes.data_catalogue_names || [];
      
      const toolCatalogues = isChatEnabled
        ? item.attributes.tool_catalogue_names || []
        : [];

      return (
        <CatalogueBadges
          catalogues={catalogues}
          dataCatalogues={dataCatalogues}
          toolCatalogues={toolCatalogues}
        />
      );
    },
    sx: { width: '35%' }
  };

  const columns = isGatewayOnly ? baseColumns : [...baseColumns, cataloguesColumn];

  const baseActions = [
    {
      key: "edit",
      label: "Edit team",
      onClick: handleEdit
    },
    {
      label: "Manage team members",
      onClick: handleManageMembers
    }
  ];

  const catalogsAction = {
    key: "catalogs",
    label: "Manage catalogs",
    onClick: handleManageCatalogs
  };

  const deleteAction = {
    key: "delete",
    label: "Delete team",
    onClick: handleDelete
  };

  // An apply sets a team's name and catalogs but never its members, so
  // Manage team members stays available on a managed team.
  const actions = lockRowActions(
    isGatewayOnly ? [...baseActions, deleteAction] : [...baseActions, catalogsAction, deleteAction],
    isLocked,
    ["edit", "catalogs", "delete"],
  );

  return (
    <DataTable
      columns={columns}
      data={groups}
      pagination={{
        page,
        pageSize,
        totalPages,
        onPageChange: handlePageChange,
        onPageSizeChange: handlePageSizeChange,
      }}
      onRowClick={handleGroupClick}
      enableSearch={true}
      onSearch={handleSearch}
      searchTerm={searchTerm}
      // useGroups debounces the request itself, so the box reports at once.
      searchDebounceMs={0}
      ariaLabel="Teams"
      searchPlaceholder="Search by name"
      sortConfig={sortConfig}
      onSortChange={handleSortChange}
      actions={actions}
    />
  );
};

export default GroupsTable;