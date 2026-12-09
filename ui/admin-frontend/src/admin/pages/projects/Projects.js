import React, { useCallback, useEffect, useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import AddIcon from '@mui/icons-material/Add';
import {
  Alert,
  Box,
  FormControl,
  InputLabel,
  MenuItem,
  Select,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  TextField,
  Typography,
} from '@mui/material';
import { TitleBox, ContentBox, PrimaryButton } from '../../styles/sharedStyles';
import EnterpriseFeatureBadge from '../../components/common/EnterpriseFeatureBadge';
import { usePermissions } from '../../context/PermissionsContext';
import { P } from '../../rbac/permissions';
import { listProjects } from '../../services/projectsService';
import ProjectStatusChip from '../../components/projects/ProjectStatusChip';
import OrgOverview from '../../components/projects/governance/OrgOverview';
import { listWorkspaces } from '../../services/workspacesService';
import { isEnterpriseFeature, isPermissionDenied } from '../../utils/apiErrors';

const SEARCH_DEBOUNCE_MS = 300;

/**
 * Projects (Enterprise; DESIGN section 12): billable budget codes, listed
 * for the Workspaces the caller can read plus the projects they are a Lead
 * or Coordinator of, under the organisation overview (governance, DESIGN
 * 13.1). In Community Edition the API answers 402 and the page shows the
 * upgrade prompt.
 */
const Projects = () => {
  const navigate = useNavigate();
  const { canAnywhere, can, rbacEnabled } = usePermissions();
  const canCreate = (canAnywhere || can)(P.PROJECTS_WRITE);
  const [projects, setProjects] = useState([]);
  const [total, setTotal] = useState(0);
  const [status, setStatus] = useState('active');
  const [search, setSearch] = useState('');
  const [query, setQuery] = useState('');
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [enterpriseAvailable, setEnterpriseAvailable] = useState(true);
  const [workspaceNames, setWorkspaceNames] = useState({});

  useEffect(() => {
    const t = setTimeout(() => setQuery(search.trim()), SEARCH_DEBOUNCE_MS);
    return () => clearTimeout(t);
  }, [search]);

  const fetchProjects = useCallback(async () => {
    try {
      setLoading(true);
      const params = { page: 1, page_size: 500 };
      if (status) params.status = status;
      if (query) params.search = query;
      const res = await listProjects(params);
      setProjects(res.data);
      setTotal(res.meta?.total_count ?? res.data.length);
      setError('');
    } catch (err) {
      if (isEnterpriseFeature(err)) {
        setEnterpriseAvailable(false);
      } else if (isPermissionDenied(err)) {
        setError('Your role does not include access to Projects');
      } else {
        setError(err.message || 'Failed to load projects');
      }
    } finally {
      setLoading(false);
    }
  }, [status, query]);

  useEffect(() => {
    fetchProjects();
  }, [fetchProjects]);

  // Workspace names for the column; a caller who cannot list Workspaces
  // sees the ids.
  useEffect(() => {
    if (!rbacEnabled) return undefined;
    let live = true;
    listWorkspaces()
      .then((list) => live && setWorkspaceNames(Object.fromEntries(list.map((w) => [Number(w.id), w.attributes?.name]))))
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [rbacEnabled]);

  const wsLabel = useMemo(() => (id) => workspaceNames[Number(id)] || (id ? `Workspace ${id}` : ''), [workspaceNames]);

  if (!enterpriseAvailable) {
    return (
      <>
        <TitleBox top="var(--studio-header-height)">
          <Typography variant="headingXLarge">Projects</Typography>
        </TitleBox>
        <ContentBox>
          <EnterpriseFeatureBadge
            feature="Projects"
            description="Charge AI spend to billable budget codes: projects with their own members, assets, keys and budgets, and a governance view of who spent what."
          />
        </ContentBox>
      </>
    );
  }

  return (
    <>
      <TitleBox top="var(--studio-header-height)">
        <Typography variant="headingXLarge">Projects</Typography>
        {canCreate && (
          <PrimaryButton
            variant="contained"
            startIcon={<AddIcon />}
            onClick={() => navigate('/admin/projects/new')}
            data-testid="add-project"
          >
            Add project
          </PrimaryButton>
        )}
      </TitleBox>
      <ContentBox>
        <OrgOverview wsLabel={wsLabel} showWorkspace={rbacEnabled} />
        <Typography variant="headingMedium" component="h2" sx={{ mb: 2 }}>
          All projects
        </Typography>
        <Box sx={{ display: 'flex', gap: 2, mb: 2, flexWrap: 'wrap' }}>
          <TextField
            size="small"
            label="Search"
            placeholder="Name or budget code"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            inputProps={{ 'data-testid': 'projects-search' }}
          />
          <FormControl size="small" sx={{ minWidth: 160 }}>
            <InputLabel id="projects-status-label">Status</InputLabel>
            <Select
              labelId="projects-status-label"
              label="Status"
              value={status}
              onChange={(e) => setStatus(e.target.value)}
              data-testid="projects-status"
            >
              <MenuItem value="active">Active</MenuItem>
              <MenuItem value="archived">Archived</MenuItem>
              <MenuItem value="">All</MenuItem>
            </Select>
          </FormControl>
        </Box>
        {error && <Alert severity="error">{error}</Alert>}
        {!loading && !error && projects.length === 0 && (
          <Typography variant="bodyLargeDefault" color="text.defaultSubdued" data-testid="projects-empty">
            {query || status !== 'active'
              ? 'No projects match.'
              : canCreate
                ? 'No projects yet. A project is a billable budget code with its own members, assets and budget.'
                : 'No projects yet.'}
          </Typography>
        )}
        {!loading && !error && projects.length > 0 && (
          <Table data-testid="projects-table">
            <TableHead>
              <TableRow>
                <TableCell>Name</TableCell>
                <TableCell>Budget code</TableCell>
                {rbacEnabled && <TableCell>Workspace</TableCell>}
                <TableCell>Status</TableCell>
              </TableRow>
            </TableHead>
            <TableBody>
              {projects.map((p) => (
                <TableRow
                  key={p.id}
                  hover
                  sx={{ cursor: 'pointer' }}
                  data-testid={`project-row-${p.id}`}
                  onClick={() => navigate(`/admin/projects/${p.id}`)}
                >
                  <TableCell>{p.attributes?.name}</TableCell>
                  <TableCell>
                    <code>{p.attributes?.budget_code}</code>
                  </TableCell>
                  {rbacEnabled && <TableCell>{wsLabel(p.attributes?.workspace_id)}</TableCell>}
                  <TableCell>
                    <ProjectStatusChip status={p.attributes?.status} />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
        {!loading && total > projects.length && (
          <Typography variant="bodySmallDefault" color="text.defaultSubdued" sx={{ mt: 1, display: 'block' }}>
            Showing {projects.length} of {total}; search to narrow the list.
          </Typography>
        )}
      </ContentBox>
    </>
  );
};

export default Projects;
