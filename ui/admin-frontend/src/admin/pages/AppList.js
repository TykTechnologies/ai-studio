import React, { useState, useEffect, useCallback, useMemo } from "react";
import { useNavigate } from "react-router-dom";
import apiClient from "../utils/apiClient";
import { deactivateCredential } from "../services/appService";
import { errorDetail } from "../services/agentIdentityService";
import { APP_STATUS, APP_STATUS_ORDER, agentStatusOf, getAppStatus, isStoppedAgent, mayApproveKey } from "../../utils/appStatus";
import { Typography, Alert, Box, Chip, FormControlLabel, Switch } from "@mui/material";
import { useIsEnterprise } from "../context/EditionContext";
import AddIcon from "@mui/icons-material/Add";
import WarningIcon from "@mui/icons-material/Warning";
import SecurityIcon from "@mui/icons-material/Security";
import DataTable from "../components/common/DataTable";
import EmptyStateWidget from "../components/common/EmptyStateWidget";
import ConfirmationDialog from "../components/common/ConfirmationDialog";
import BulkDeleteConfirmationDialog from "../components/common/BulkDeleteConfirmationDialog";
import BulkResultAlert from "../components/common/BulkResultAlert";
import FeedbackSnackbar, { useFeedbackSnackbar } from "../components/common/FeedbackSnackbar";
import { periodUnit } from "../utils/budgetFormatter";
import {
  TitleBox,
  ContentBox,
  PrimaryButton,
} from "../styles/sharedStyles";
import TokenClientIdentity from "../components/token-auth/TokenClientIdentity";
import useListQuery from "../hooks/useListQuery";
import useBulkActions, { standardBulkActions } from "../hooks/useBulkActions";
import Can from "../components/rbac/Can";
import {
  ManagedBadge,
  managedByOf,
  useManagedListLock,
  lockRowActions,
  lockBulkActions,
} from "../components/common/ExternallyManaged";
import { P } from "../rbac/permissions";
import {
  useWorkspaceColumn,
  useWorkspaceFilter,
  useWorkspaceAccess,
  WorkspaceFilter,
} from "../components/workspaces/workspaceFields";

// Badges of an App's identity approval (TAS-51): awaiting it, for its token
// client or as an agent registered in the portal without one
// (awaiting_portal_approval), and created by auto-provisioning. A client
// that awaits approval is named in full: the App's name may hold only a part
// of it, which two clients can share.
const ApprovalBadges = ({ attributes }) => {
  const client = attributes.token_client;
  return (
    <>
      {(client?.approval_status === "pending" || attributes.awaiting_portal_approval) && (
        <Chip label="Pending approval" color="warning" size="small" variant="outlined" sx={{ ml: 1 }} />
      )}
      {client?.auto_provisioned && <Chip label="Auto-provisioned" size="small" variant="outlined" sx={{ ml: 1 }} />}
      {client?.approval_status === "pending" && <TokenClientIdentity client={client} />}
    </>
  );
};

// An App's budget as the list and the approval dialog show it: "$25.00 /
// week", or "No limit" for null (0 is a budget of zero: requests are
// refused).
export const appBudgetText = (app) => {
  const budget = app?.attributes?.monthly_budget;
  if (budget === null || budget === undefined) return "No limit";
  return `$${parseFloat(budget).toFixed(2)} / ${periodUnit(app.attributes.budget_period)}`;
};

const AppList = () => {
  const navigate = useNavigate();
  const { canOn, canAnywhere } = useWorkspaceAccess();
  const workspaceColumn = useWorkspaceColumn();
  const { workspaceId, setWorkspaceId, params: workspaceParams } = useWorkspaceFilter();
  // Enterprise: Apps auto-provisioned for a token client and awaiting
  // approval (TAS-51) can be listed on their own.
  const isEnterprise = useIsEnterprise();
  const [pendingOnly, setPendingOnly] = useState(false);
  const [apps, setApps] = useState([]);
  const { isLocked } = useManagedListLock(apps);
  const [users, setUsers] = useState({});
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const { notify, snackbarProps } = useFeedbackSnackbar();
  const [confirmDialog, setConfirmDialog] = useState({
    open: false,
    appId: null,
    appName: "",
  });
  // The App whose credential the approval dialog is for (null: closed).
  const [approveApp, setApproveApp] = useState(null);

  const { queryParams, sortConfig, updatePaginationData, searchTerm, tableProps, handlePageChange } = useListQuery({
    initialSort: { field: "id", direction: "desc" },
  });

  const fetchApps = useCallback(async () => {
    try {
      setLoading(true);

      const params = { ...queryParams, ...workspaceParams, ...(pendingOnly && { token_approval: "pending" }) };
      // Approval status is calculated client-side, so the server sorts by id
      // and the page is re-ordered below.
      if (sortConfig?.field === "approval_status") {
        params.sort = sortConfig.direction === "desc" ? "-id" : "id";
      }

      const response = await apiClient.get("/apps", { params });

      let appsData = response.data.data || [];

      // If sorting by approval status, we need to sort client-side
      if (sortConfig?.field === "approval_status") {
        appsData = [...appsData].sort((a, b) => {
          const statusA = getApprovalStatus(a);
          const statusB = getApprovalStatus(b);

          // Order: APP_STATUS_ORDER, Active first and Disabled last
          const comparison = APP_STATUS_ORDER[statusA] - APP_STATUS_ORDER[statusB];
          return sortConfig.direction === "asc" ? comparison : -comparison;
        });
      }

      setApps(appsData);
      const totalCount = parseInt(response.headers["x-total-count"] || "0", 10);
      const totalPages = parseInt(response.headers["x-total-pages"] || "0", 10);
      updatePaginationData(totalCount, totalPages);
      setError("");
    } catch (error) {
      console.error("Error fetching apps", error);
      setError("Failed to load apps");
    } finally {
      setLoading(false);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [queryParams, workspaceParams, pendingOnly, sortConfig, updatePaginationData]);

  useEffect(() => {
    fetchApps();
  }, [fetchApps]);

  useEffect(() => {
    fetchUsers();
  }, []);

  const fetchUsers = async () => {
    try {
      // Request all users by setting all=true
      const response = await apiClient.get("/users", {
        params: {
          all: true,
          // Add a large page_size as a fallback in case 'all' is not working
          page_size: 1000
        }
      });
      const userMap = {};
      response.data.data.forEach((user) => {
        userMap[user.id] = user.attributes.name;
      });
      setUsers(userMap);
    } catch (error) {
      console.error("Error fetching users", error);
    }
  };

  const bulk = useBulkActions({
    items: apps,
    resource: "apps",
    singular: "app",
    plural: "apps",
    notify,
    refresh: fetchApps,
  });

  // Same words as the portal (utils/appStatus.js): Active, Awaiting approval,
  // No credential, Disabled.
  // The list response carries credential_active (null when the app has no
  // credential), so no separate credentials fetch is needed.
  const getApprovalStatus = (app) => {
    const credentialActive = app.attributes.credential_active;
    return getAppStatus({
      isActive: app.attributes.is_active,
      hasCredential: credentialActive !== null && credentialActive !== undefined,
      credentialActive: Boolean(credentialActive),
      agentStatus: agentStatusOf(app.attributes),
    });
  };

  const getUserDisplay = (app) => {
    if (app.attributes.is_orphaned) {
      return (
        <Box display="flex" alignItems="center" gap={1}>
          <Chip
            icon={<WarningIcon />}
            label="Orphaned App"
            color="warning"
            size="small"
            variant="outlined"
          />
        </Box>
      );
    }

    return users[app.attributes.user_id] || "Unknown";
  };

  const handleDelete = async (id) => {
    try {
      await apiClient.delete(`/apps/${id}`);
      notify("App deleted successfully");
      fetchApps();
    } catch (error) {
      console.error("Error deleting app", error);
      notify("Failed to delete app", "error");
    }
  };

  // Approve = activate the app's credential, the same PATCH the app form
  // sends from its "active" switch. The dialog shows the App's budget first:
  // a self-service App gets its team default or DEFAULT_APP_BUDGET, which
  // the administrator approves with it (C-M9).
  const handleApproveCredentials = async () => {
    const app = approveApp;
    setApproveApp(null);
    const credentialId = app?.attributes?.credential_id;
    if (!credentialId) return;
    try {
      await apiClient.patch(`/credentials/${credentialId}`, {
        data: { type: "credentials", attributes: { active: true } },
      });
      notify("App credentials approved");
      fetchApps();
    } catch (error) {
      console.error("Error approving credentials", error);
      notify(errorDetail(error, "Failed to approve credentials"), "error");
    }
  };

  const handleDisableCredentials = (app) => {
    setConfirmDialog({
      open: true,
      appId: app.id,
      appName: app.attributes.name,
    });
  };

  const handleConfirmDisableCredentials = async () => {
    try {
      await deactivateCredential(confirmDialog.appId);
      notify("App credentials disabled successfully");
      // Refresh credentials and apps data
      fetchApps();
    } catch (error) {
      console.error("Error disabling credentials", error);
      notify("Failed to disable credentials", "error");
    }
    setConfirmDialog({ open: false, appId: null, appName: "" });
  };

  const handleCancelDisableCredentials = () => {
    setConfirmDialog({ open: false, appId: null, appName: "" });
  };

  const handleAppClick = (app) => {
    navigate(`/admin/apps/${app.id}`);
  };

  const handleAddApp = () => {
    navigate("/admin/apps/new");
  };

  const columns = [
    { field: "id", headerName: "ID", sortable: true },
    {
      field: "name",
      headerName: "Name",
      sortable: true,
      renderCell: (app) => (
        <>
          {app.attributes.name}
          <ManagedBadge managedBy={managedByOf(app)} />
          <ApprovalBadges attributes={app.attributes} />
        </>
      ),
    },
    { field: "description", headerName: "Description", sortable: true, renderCell: (app) => app.attributes.description },
    { field: "user_id", headerName: "User", sortable: true, renderCell: (app) => getUserDisplay(app) },
    { field: "approval_status", headerName: "Status", sortable: true, renderCell: (app) => getApprovalStatus(app) },
    // The Community Edition enforces no budget.
    ...(isEnterprise
      ? [{
          field: "monthly_budget",
          headerName: "Budget",
          sortable: true,
          renderCell: (app) => appBudgetText(app),
        }]
      : []),
    ...(workspaceColumn ? [workspaceColumn] : []),
  ];

  // Every action is checked in the App's Workspace: one in another Workspace
  // is read-only. Edit needs apps:write, delete apps:delete, approving or
  // disabling its credential credentials:write (checked by the server in the
  // App's Workspace; approving an agent's takes apps:publish as well), and the bulk activate/deactivate apps:publish.
  const canWrite = canAnywhere(P.APPS_WRITE);
  const canDelete = canAnywhere(P.APPS_DELETE);
  const canPublish = canAnywhere(P.APPS_PUBLISH);
  const canManage = canWrite || canDelete || canPublish || canAnywhere(P.CREDENTIALS_WRITE);
  const on = (app, perm) => canOn(app?.attributes?.workspace_id, perm);

  // Credential approval stays available on a managed App: credentials are
  // server-owned, and an apply never changes them.
  const rowActions = lockRowActions([
    { key: "edit", label: "Edit app", onClick: (app) => navigate(`/admin/apps/edit/${app.id}`), hidden: (app) => !on(app, P.APPS_WRITE) },
    {
      key: "approve",
      label: "Approve credentials",
      icon: <SecurityIcon sx={{ mr: 1, fontSize: 20 }} />,
      hidden: (app) =>
        !app ||
        getApprovalStatus(app) !== APP_STATUS.AWAITING_APPROVAL ||
        isStoppedAgent(app.attributes) ||
        !mayApproveKey(app.attributes, (perm) => on(app, perm)),
      onClick: (app) => setApproveApp(app),
    },
    {
      key: "disable",
      label: "Disable credentials",
      icon: <SecurityIcon sx={{ mr: 1, fontSize: 20 }} />,
      hidden: (app) => !on(app, P.CREDENTIALS_WRITE),
      disabled: (app) => !app || getApprovalStatus(app) !== APP_STATUS.ACTIVE,
      onClick: handleDisableCredentials,
    },
    { key: "delete", label: "Delete app", onClick: (app) => handleDelete(app.id), hidden: (app) => !on(app, P.APPS_DELETE) },
  ], isLocked);

  // Bulk delete needs apps:delete and bulk activate/deactivate apps:publish
  // (the server checks each App in its Workspace and reports refusals).
  const canBulk = canDelete || canPublish;
  const bulkActions = useMemo(
    () =>
      lockBulkActions(
        standardBulkActions({ run: bulk.run, requestDelete: bulk.requestDelete, canToggle: canPublish }).filter(
          (action) => canDelete || action.key !== "delete",
        ),
        isLocked,
      ),
    [bulk.run, bulk.requestDelete, canDelete, canPublish, isLocked],
  );

  if (error && apps.length === 0) {
    return <Alert severity="error">{error}</Alert>;
  }

  return (
    <>
      <>
        <TitleBox top="var(--studio-header-height)">
          <Typography variant="headingXLarge">Apps</Typography>
          <Can permission={P.APPS_WRITE} anywhere>
            <PrimaryButton
              variant="contained"
              startIcon={<AddIcon />}
              onClick={handleAddApp}
            >
              Add app
            </PrimaryButton>
          </Can>
        </TitleBox>
        <Box sx={{ p: 3 }}>
          <Typography variant="bodyLargeDefault" color="text.defaultSubdued">Apps are used to grant developers direct access to model providers and data sources in the AI Portal. With active credentials, an app can use the gateway API to work directly with model providers or access the data source API to search through data. You can create apps for specific developers or set up catalogs so they can request access and customize their setup.</Typography>
        </Box>
        <ContentBox>
          <WorkspaceFilter value={workspaceId} onChange={setWorkspaceId} sx={{ mb: 2 }} />
          {isEnterprise && (
            <FormControlLabel
              sx={{ mb: 2 }}
              control={<Switch checked={pendingOnly} onChange={(e) => {
                    setPendingOnly(e.target.checked);
                    handlePageChange(1);
                  }} />}
              label="Pending approval"
            />
          )}
          <BulkResultAlert action={bulk.failures?.action} failures={bulk.failures?.failures} onClose={bulk.clearFailures} />
          <DataTable
            {...tableProps}
            ariaLabel="Apps"
            searchPlaceholder="Search by name, description, or user..."
            columns={columns}
            data={apps}
            loading={loading}
            onRowClick={handleAppClick}
            actions={canManage ? rowActions : undefined}
            {...(canBulk ? bulk.selectionProps : {})}
            bulkActions={canBulk ? bulkActions : undefined}
            emptyMessage={
              searchTerm ? `No apps found matching "${searchTerm}"` : pendingOnly ? "No apps await approval" : "No apps found"
            }
            emptyState={
              !searchTerm && !pendingOnly ? (
                <EmptyStateWidget
                  title="No apps configured yet"
                  description="Apps are requests by users to access model providers and data sources in the AI Portal. An app with an active credential can access the gateway API to work directly with model providers, or use the portal data source API to search data sources. Click the button below to add a new app configuration."
                  buttonText="Add App"
                  buttonIcon={<AddIcon />}
                  onButtonClick={canWrite ? handleAddApp : undefined}
                />
              ) : undefined
            }
          />
        </ContentBox>
      </>

      <BulkDeleteConfirmationDialog
        open={bulk.deleteDialogOpen}
        resourcePath={null}
        objectLabel="app"
        objectLabelPlural="apps"
        items={bulk.deleteDialogItems}
        onConfirm={bulk.confirmDelete}
        onCancel={bulk.cancelDelete}
      />

      <FeedbackSnackbar {...snackbarProps} />

      <ConfirmationDialog
        open={Boolean(approveApp)}
        title="Approve App Credentials"
        message={
          <>
            {`Approve credentials for "${approveApp?.attributes?.name ?? ""}"?${isEnterprise && approveApp ? ` Budget: ${appBudgetText(approveApp)}.` : ""}`}
            {approveApp?.attributes?.token_client?.approval_status === "pending" && (
              <TokenClientIdentity client={approveApp.attributes.token_client} />
            )}
          </>
        }
        confirmText={
          isEnterprise
            ? "The app can use the API, within this budget, at once. Change the budget in the app first if it is not right."
            : "The app can use the API at once."
        }
        buttonLabel="Approve Credentials"
        onConfirm={handleApproveCredentials}
        onCancel={() => setApproveApp(null)}
        data-testid="approve-credentials-dialog"
      />

      <ConfirmationDialog
        open={confirmDialog.open}
        title="Disable App Credentials"
        message={`Are you sure you want to disable credentials for "${confirmDialog.appName}"? This will prevent the app from accessing the API.`}
        confirmText="The app will lose access immediately."
        buttonLabel="Disable Credentials"
        onConfirm={handleConfirmDisableCredentials}
        onCancel={handleCancelDisableCredentials}
        iconName="hexagon-exclamation"
        iconColor="background.buttonCritical"
        titleColor="text.criticalDefault"
        backgroundColor="background.surfaceCriticalDefault"
        borderColor="border.criticalDefaultSubdue"
        primaryButtonComponent="danger"
      />
    </>
  );
};

export default AppList;
