import React from "react";
import { useParams, Link } from "react-router-dom";
import { Typography, CircularProgress, Box, Snackbar, Alert } from "@mui/material";
import ChevronLeftIcon from "@mui/icons-material/ChevronLeft";
import {
  SecondaryLinkButton,
  TitleBox,
  ContentBox,
  TitleContentBox,
  PrimaryButton,
  DangerOutlineButton,
  SecondaryOutlineButton
} from "../../styles/sharedStyles";
import ConfirmationDialog from "../../components/common/ConfirmationDialog";

import { useGroupForm } from "./hooks/useGroupForm";
import { useCatalogsSelection } from "./hooks/useCatalogsSelection";
import useSystemFeatures from "../../hooks/useSystemFeatures";
import { getFeatureFlags } from "../../utils/featureUtils";
import useOverviewData from "../../hooks/useOverviewData";

import GroupFormBasicInfo from "./components/GroupFormBasicInfo";
import GroupMembersSection from "./components/GroupMembersSection";
import GroupCatalogsSection from "./components/GroupCatalogsSection";
import GroupPluginResourcesSection from "./components/GroupPluginResourcesSection";
import GroupRolesSection from "./components/GroupRolesSection";
import GroupOwnersSection from "./components/GroupOwnersSection";
import { usePermissions } from "../../context/PermissionsContext";
import { ManagedEditBanner, ManagedReadOnlyNotice, useManagedForm } from "../common/ExternallyManaged";

const GroupForm = () => {
  const { id } = useParams();
  const { features } = useSystemFeatures();
  const { getDocsLink } = useOverviewData();
  const { rbacEnabled } = usePermissions();

  const {
    managedBy,
    name,
    setName,
    loading: formLoading,
    selectedUsers,
    setSelectedUsers,
    selectedOwnerIds,
    setSelectedOwnerIds,
    selectedCatalogs,
    setSelectedCatalogs,
    selectedDataCatalogs,
    setSelectedDataCatalogs,
    selectedToolCatalogs,
    setSelectedToolCatalogs,
    selectedRoleIds,
    setSelectedRoleIds,
    setPluginResourceSelections,
    handleSubmit,
    handleCancel,
    snackbar,
    handleCloseSnackbar,
    warningDialogOpen,
    handleDeleteClick,
    handleCancelDelete,
    handleConfirmDelete
  } = useGroupForm(id, []);

  const {
    catalogs,
    dataCatalogs,
    toolCatalogs,
    loading: catalogsLoading
  } = useCatalogsSelection(
    selectedCatalogs,
    selectedDataCatalogs,
    selectedToolCatalogs,
    features
  );

  const { isGatewayOnly } = getFeatureFlags(features);

  // The built-in Default team (models.DefaultGroupID) is joined by every new
  // user, so roles bound to it apply to everyone; the roles section warns.
  const isDefaultTeam = Boolean(id) && (String(id) === "1" || name === "Default");

  const { locked: managedLocked } = useManagedForm(managedBy);

  if (formLoading || catalogsLoading) return <CircularProgress />;
  if (managedLocked) {
    return <ManagedReadOnlyNotice managedBy={managedBy} backTo={`/admin/groups/${id}`} />;
  }

  return (
    <>
      <TitleBox>
        <TitleContentBox>
          <SecondaryLinkButton
            component={Link}
            to="/admin/groups"
            color="inherit"
            sx={{ mb: 1, px: 0 }}
            startIcon={<ChevronLeftIcon sx={{ mr: -1 }} />}
          >
            back to teams
          </SecondaryLinkButton>
          <Typography variant="headingXLarge">
            {id ? "Edit team" : "Create team"}
          </Typography>
        </TitleContentBox>
      </TitleBox>

      <ContentBox sx={{
        maxWidth: {
          xs: '100%',
          sm: '100%',
          md: '100%',
          lg: '75%'
        }
      }}>
        <form onSubmit={handleSubmit}>
          <ManagedEditBanner managedBy={managedBy} />
          <GroupFormBasicInfo
            name={name}
            setName={setName}
            getDocsLink={getDocsLink}
          />

          <GroupMembersSection
            groupId={id}
            onSelectedUsersChange={setSelectedUsers}
          />

          <GroupOwnersSection members={selectedUsers} value={selectedOwnerIds} onChange={setSelectedOwnerIds} />

          {rbacEnabled && (
            <GroupRolesSection
              value={selectedRoleIds}
              onChange={setSelectedRoleIds}
              isDefaultTeam={isDefaultTeam}
            />
          )}

          {!isGatewayOnly && (
            <GroupCatalogsSection
              catalogs={catalogs}
              selectedCatalogs={selectedCatalogs}
              onCatalogsChange={setSelectedCatalogs}
              dataCatalogs={dataCatalogs}
              selectedDataCatalogs={selectedDataCatalogs}
              onDataCatalogsChange={setSelectedDataCatalogs}
              toolCatalogs={toolCatalogs}
              selectedToolCatalogs={selectedToolCatalogs}
              onToolCatalogsChange={setSelectedToolCatalogs}
              loading={catalogsLoading}
              features={features}
            />
          )}

          {!isGatewayOnly && (
            <GroupPluginResourcesSection
              groupId={id}
              onChange={setPluginResourceSelections}
            />
          )}

          <Box sx={{ display: "flex", justifyContent: "flex-start", mt: 3, gap: 2 }}>
            <SecondaryOutlineButton type="button" onClick={handleCancel}>Cancel</SecondaryOutlineButton>
            <PrimaryButton type="submit" disabled={formLoading || !name.trim()}>
              {id ? "Update team" : "Create team"}
            </PrimaryButton>
            {id && (
              <DangerOutlineButton
                onClick={handleDeleteClick}
              >
                Delete team
              </DangerOutlineButton>
            )}
          </Box>
        </form>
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

      <ConfirmationDialog
        open={warningDialogOpen}
        title="Delete Team"
        message="Deleting this team will remove all users from it."
        buttonLabel="Delete team"
        onConfirm={handleConfirmDelete}
        onCancel={handleCancelDelete}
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

export default GroupForm;
