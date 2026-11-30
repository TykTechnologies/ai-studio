import { Typography, CircularProgress } from "@mui/material";
import { TitleBox, ContentBox, SecondaryLinkButton, ResponsiveTitleBox, TitleContentBox, ActionButtonsBox, PrimaryButton } from "../../styles/sharedStyles";
import Section from "../common/Section";
import CollapsibleSection from "../common/CollapsibleSection";
import TeamMembersTable from "./components/TeamMembersTable";
import { useNavigate, Link } from "react-router-dom";
import useGroupDetail from "./hooks/useGroupDetail";
import { TEAM_MEMBERS_COLUMNS_FOR_TABLE } from "./utils/groupDetailConfig";
import ChevronLeftIcon from "@mui/icons-material/ChevronLeft";
import EditIcon from "@mui/icons-material/Edit";
import useTeamMembers from "./hooks/useTeamMembers";
import useSystemFeatures from "../../hooks/useSystemFeatures";
import GroupCatalogsDisplay from "./components/GroupCatalogsDisplay";
import { getFeatureFlags } from "../../utils/featureUtils";
import RoleBadge from "../roles/RoleBadge";
import { usePermissions } from "../../context/PermissionsContext";
import { useEdition } from "../../context/EditionContext";
import TeamBudgetPanel from "./components/TeamBudgetPanel";
import TeamAppQuotaPanel from "./components/TeamAppQuotaPanel";
import { ManagedBadge, ManagedLock, ExternalIdField, useManagedDetail } from "../common/ExternallyManaged";

const GroupDetail = () => {
  const navigate = useNavigate();
  const { features } = useSystemFeatures();
  const { rbacEnabled } = usePermissions();
  const { isEnterprise } = useEdition();
  
  const {
    group,
    catalogues,
    dataCatalogues,
    toolCatalogues,
    loading: groupLoading,
    error: groupError,
  } = useGroupDetail();

  const {
    users,
    error: usersError,
    loading: usersLoading,
    isLoadingMore,
    hasMore,
    handleLoadMore,
    containerRef,
  } = useTeamMembers(group?.id);

  const loading = groupLoading;
  const error = groupError || usersError;

  const { managedBy, externalId, locked: managedLocked } = useManagedDetail(group);

  if (loading) return <CircularProgress />;
  if (error) return <Typography color="error">{error}</Typography>;
  if (!group) return <Typography>Team not found</Typography>;

  const userRows = users?.map((u) => ({
    id: u.id,
    name: u.attributes?.name,
    email: u.attributes?.email,
    role: u.attributes?.role,
  }));

  const { isGatewayOnly } = getFeatureFlags(features);

  return (
    <>
      <TitleBox>
        <ResponsiveTitleBox>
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
              Team details
              <ManagedBadge managedBy={managedBy} />
            </Typography>
          </TitleContentBox>
          <ActionButtonsBox>
            <ManagedLock locked={managedLocked} managedBy={managedBy}>
              <PrimaryButton
                variant="contained"
                startIcon={<EditIcon />}
                onClick={() => navigate(`/admin/groups/edit/${group.id}`)}
              >
                Edit team
              </PrimaryButton>
            </ManagedLock>
          </ActionButtonsBox>
        </ResponsiveTitleBox>
      </TitleBox>
      <ContentBox sx={{
        maxWidth: {
          xs: '100%',
          sm: '100%',
          md: '100%',
          lg: '75%'
        }
      }}>
        <ExternalIdField externalId={externalId} />
        {/* Section 1: Name */}
        <Section>
          <div style={{ display: "flex", alignItems: "center", gap: 16 }}>
            <Typography variant="bodyLargeBold" color="text.primary">
              Name
            </Typography>
            <Typography variant="bodyLargeDefault" color="text.defaultSubdued">
              {group.attributes?.name}
            </Typography>
          </div>
        </Section>

        {/* Roles bound to the team (Enterprise) */}
        {rbacEnabled && (
          <Section>
            <div style={{ display: "flex", alignItems: "center", gap: 16, flexWrap: "wrap" }} data-testid="group-roles">
              <Typography variant="bodyLargeBold" color="text.primary">
                Roles
              </Typography>
              {(group.attributes?.roles || []).length > 0 ? (
                group.attributes.roles.map((role) => <RoleBadge key={role.id} role={role} />)
              ) : (
                <Typography variant="bodyLargeDefault" color="text.defaultSubdued">
                  No roles assigned
                </Typography>
              )}
            </div>
          </Section>
        )}

        {/* Budget (Enterprise) */}
        {isEnterprise && <TeamBudgetPanel teamId={group.id} />}

        {/* Per-member App quota (Enterprise) */}
        {isEnterprise && <TeamAppQuotaPanel teamId={group.id} />}

        {/* Section 2: Team Members */}
        <CollapsibleSection title="Team members" defaultExpanded>
        <TeamMembersTable 
          columns={TEAM_MEMBERS_COLUMNS_FOR_TABLE} 
          rows={userRows} 
          loading={usersLoading}
          isLoadingMore={isLoadingMore}
          hasMore={hasMore}
          onLoadMore={handleLoadMore}
          containerRef={containerRef}
        />
        </CollapsibleSection>

        {/* Section 3: Catalogs - Only show if not gateway only */}
        {!isGatewayOnly && (
          <GroupCatalogsDisplay
            catalogues={catalogues}
            dataCatalogues={dataCatalogues}
            toolCatalogues={toolCatalogues}
            features={features}
            title="Catalogs"
            defaultExpanded={true}
          />
        )}
      </ContentBox>
    </>
  );
};

export default GroupDetail;
