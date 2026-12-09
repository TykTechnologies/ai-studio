import React, { useCallback, useEffect, useState } from 'react';
import { Link, useNavigate, useParams } from 'react-router-dom';
import ArrowBackIcon from '@mui/icons-material/ArrowBack';
import { Alert, Box, Stack, Tab, Tabs, Typography } from '@mui/material';
import { ContentBox, SecondaryLinkButton, TitleBox } from '../../styles/sharedStyles';
import EnterpriseFeatureBadge from '../../components/common/EnterpriseFeatureBadge';
import NotFound from '../NotFound';
import ProjectDetailsTab from '../../components/projects/ProjectDetailsTab';
import ProjectAssetsTab from '../../components/projects/ProjectAssetsTab';
import ProjectActivityTab from '../../components/projects/ProjectActivityTab';
import ProjectSettingsTab from '../../components/projects/ProjectSettingsTab';
import { projectAccess, useMyProjectRoles } from '../../components/projects/projectAccess';
import ProjectStatusChip from '../../components/projects/ProjectStatusChip';
import OlderEdgesBanner from '../../components/projects/OlderEdgesBanner';
import { usePermissions } from '../../context/PermissionsContext';
import { getProject, getProjectRoles } from '../../services/projectsService';
import { getWorkspace } from '../../services/workspacesService';
import { isEnterpriseFeature } from '../../utils/apiErrors';

export const TABS = ['Details', 'Assets', 'Activity', 'Settings'];

/**
 * One project (DESIGN section 12): Details, Assets (edited with the impact
 * preview, linking pending pushes), Activity (its audit trail) and Settings
 * (administrators). Members, Invites, Budget and Overview tabs come with
 * their own pages. A Project Lead edits the assets they are entitled to; a
 * Coordinator reads.
 */
const ProjectDetail = () => {
  const { id } = useParams();
  const navigate = useNavigate();
  const { canIn } = usePermissions();
  const { roles: myRoles } = useMyProjectRoles();
  const [project, setProject] = useState(null);
  const [roles, setRoles] = useState([]);
  const [workspaceName, setWorkspaceName] = useState('');
  const [tab, setTab] = useState(0);
  const [error, setError] = useState('');
  const [notFound, setNotFound] = useState(false);
  const [enterprise, setEnterprise] = useState(true);

  const load = useCallback(async () => {
    try {
      const p = await getProject(id);
      setProject(p);
      setError('');
      getProjectRoles(id)
        .then(setRoles)
        .catch(() => setRoles([]));
      const ws = p?.attributes?.workspace_id;
      if (ws) {
        getWorkspace(ws)
          .then((w) => setWorkspaceName(w?.attributes?.name || ''))
          .catch(() => setWorkspaceName(''));
      }
    } catch (err) {
      if (isEnterpriseFeature(err)) setEnterprise(false);
      else if (err.status === 404) setNotFound(true);
      else setError(err.message || 'Failed to load the project');
    }
  }, [id]);

  useEffect(() => {
    load();
  }, [load]);

  if (!enterprise) {
    return (
      <>
        <TitleBox top="var(--studio-header-height)">
          <Typography variant="headingXLarge">Projects</Typography>
        </TitleBox>
        <ContentBox>
          <EnterpriseFeatureBadge feature="Projects" />
        </ContentBox>
      </>
    );
  }
  if (notFound) return <NotFound />;

  const access = projectAccess(project, canIn, myRoles.get(String(id)) || '');
  const a = project?.attributes || {};

  return (
    <>
      <TitleBox top="var(--studio-header-height)">
        <Stack direction="row" spacing={1} alignItems="center">
          <Typography variant="headingXLarge">{a.name || ''}</Typography>
          {project && <ProjectStatusChip status={a.status} />}
        </Stack>
        <SecondaryLinkButton startIcon={<ArrowBackIcon />} component={Link} to="/admin/projects" color="inherit">
          Back to projects
        </SecondaryLinkButton>
      </TitleBox>
      <ContentBox>
        {error && (
          <Alert severity="error" sx={{ mb: 2 }} onClose={() => setError('')}>
            {error}
          </Alert>
        )}
        {project && (
          <>
            <OlderEdgesBanner projectId={id} />
            <Tabs value={tab} onChange={(_, v) => setTab(v)} sx={{ mb: 3 }}>
              {TABS.map((label) => (
                <Tab key={label} label={label} data-testid={`project-tab-${label.toLowerCase()}`} />
              ))}
            </Tabs>
            <Box hidden={tab !== 0}>
              <ProjectDetailsTab project={project} roles={roles} workspaceName={workspaceName} />
            </Box>
            {tab === 1 && (
              <ProjectAssetsTab
                projectId={id}
                canEdit={access.canEditAssets}
                entitledOnly={access.entitledOnly}
                archived={a.status === 'archived'}
              />
            )}
            {tab === 2 && <ProjectActivityTab projectId={id} />}
            {tab === 3 && (
              <ProjectSettingsTab
                project={project}
                roles={roles}
                admin={access.admin}
                canDelete={access.canDelete}
                onChanged={load}
                onDeleted={() => navigate('/admin/projects')}
              />
            )}
          </>
        )}
      </ContentBox>
    </>
  );
};

export default ProjectDetail;
