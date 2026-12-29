import React, { useCallback, useEffect, useRef, useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import ArrowBackIcon from '@mui/icons-material/ArrowBack';
import {
  Alert,
  Box,
  FormControl,
  FormHelperText,
  Grid,
  InputLabel,
  MenuItem,
  Select,
  Step,
  StepLabel,
  Stepper,
  TextField,
  Typography,
} from '@mui/material';
import {
  ContentBox,
  PrimaryButton,
  SecondaryLinkButton,
  SecondaryOutlineButton,
  TitleBox,
} from '../../styles/sharedStyles';
import BudgetField from '../../components/common/BudgetField';
import BudgetAlertThresholds, { formatThresholds, useBudgetAlerts } from '../../components/common/BudgetAlertThresholds';
import RelationshipPicker from '../../components/common/relationship-picker';
import WorkspaceSelect from '../../components/workspaces/WorkspaceSelect';
import { workspaceFieldError } from '../../components/workspaces/workspaceFields';
import ProjectAssetPicker from '../../components/projects/ProjectAssetPicker';
import ProjectRolesField, { roleCandidates } from '../../components/projects/ProjectRolesField';
import useProjectAssetOptions from '../../components/projects/useProjectAssetOptions';
import { parseEmails, validateDetails } from '../../components/projects/projectFormat';
import EnterpriseFeatureBadge from '../../components/common/EnterpriseFeatureBadge';
import apiClient from '../../utils/apiClient';
import { listAll } from '../../utils/listAll';
import { isEnterpriseFeature } from '../../utils/apiErrors';
import { P } from '../../rbac/permissions';
import {
  createProject,
  createProjectInvite,
  previewProjectAssets,
  setProjectAssets,
  setProjectRoles,
  updateProject,
} from '../../services/projectsService';

export const STEPS = ['Details', 'Assets', 'Budget', 'Invite'];

const PREVIEW_DEBOUNCE_MS = 400;

// The emails typed into the Invite step (shared with the Invites tab).
export { parseEmails };

/** The PATCH attributes of the Budget step. */
export const budgetAttributes = ({ monthly_budget: ceiling, budget_period: period, enforcement, default_member_allocation: alloc }) => ({
  ...(ceiling === null || ceiling === undefined
    ? { clear_monthly_budget: true }
    : { monthly_budget: Number(ceiling), budget_start_date: new Date().toISOString() }),
  budget_period: period || '',
  enforcement,
  ...(alloc === null || alloc === undefined ? { clear_default_member_allocation: true } : { default_member_allocation: Number(alloc) }),
});

/**
 * The create-project wizard (DESIGN section 6, Create): Details (name,
 * budget code, description, Workspace, Leads and Coordinators), Assets (the
 * set member Apps get, checked live with the App privacy rules), Budget
 * (ceiling, period, enforcement, default member allocation) and Invite.
 * The project is created when Details is saved, so each later step saves
 * as it goes and the server checks it there and then.
 */
const ProjectWizard = () => {
  const navigate = useNavigate();
  const [step, setStep] = useState(0);
  const [projectId, setProjectId] = useState(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');
  const [enterprise, setEnterprise] = useState(true);

  const [details, setDetails] = useState({ name: '', budget_code: '', description: '', workspace_id: null });
  const [roles, setRoles] = useState([]);
  const [detailErrors, setDetailErrors] = useState({});

  const [assets, setAssets] = useState([]);
  const [assetError, setAssetError] = useState('');
  const { options, loading: optionsLoading } = useProjectAssetOptions({ enabled: step === 1 || assets.length > 0 });

  const [budget, setBudget] = useState({
    monthly_budget: null,
    budget_period: '',
    enforcement: 'alert_only',
    default_member_allocation: null,
  });

  const alerts = useBudgetAlerts(projectId ? `/projects/${projectId}` : '');
  const showAlerts = alerts.applied && budget.monthly_budget !== null;

  const [users, setUsers] = useState([]);
  const [inviteUsers, setInviteUsers] = useState([]);
  const [inviteEmails, setInviteEmails] = useState('');
  const [inviteAllocation, setInviteAllocation] = useState(null);
  const [inviteResults, setInviteResults] = useState([]);

  useEffect(() => {
    if (step !== 3) return undefined;
    let live = true;
    listAll(apiClient, '/users')
      .then((r) => live && setUsers(roleCandidates(r.data?.data)))
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [step]);

  // Live check of the asset set: the impact preview validates as the save
  // does (existence, routers' Workspace, privacy), so a refusal shows while
  // picking.
  const previewSeq = useRef(0);
  useEffect(() => {
    if (step !== 1 || !projectId) return undefined;
    const seq = ++previewSeq.current;
    const t = setTimeout(() => {
      previewProjectAssets(projectId, assets)
        .then(() => seq === previewSeq.current && setAssetError(''))
        .catch((err) => seq === previewSeq.current && setAssetError(err.message || 'This asset set is refused'));
    }, PREVIEW_DEBOUNCE_MS);
    return () => clearTimeout(t);
  }, [assets, step, projectId]);

  const fail = (err, fallback) => {
    if (isEnterpriseFeature(err)) {
      setEnterprise(false);
      return;
    }
    setError(err.message || fallback);
  };

  const saveDetails = async () => {
    const errs = validateDetails(details);
    setDetailErrors(errs);
    if (Object.keys(errs).length > 0) return;
    setSaving(true);
    setError('');
    try {
      let id = projectId;
      const attrs = {
        name: details.name.trim(),
        budget_code: details.budget_code.trim(),
        description: details.description,
      };
      if (!id) {
        const created = await createProject({
          ...attrs,
          ...(details.workspace_id !== null && details.workspace_id !== undefined && { workspace_id: Number(details.workspace_id) }),
        });
        id = created.id;
        setProjectId(id);
      } else {
        await updateProject(id, attrs);
      }
      await setProjectRoles(id, roles);
      setStep(1);
    } catch (err) {
      const wsError = workspaceFieldError({ errors: [{ code: err.code }] });
      if (wsError) setDetailErrors({ workspace_id: wsError });
      else if (err.status === 409) setDetailErrors({ budget_code: err.message });
      else fail(err, 'Failed to create the project');
    } finally {
      setSaving(false);
    }
  };

  const saveAssets = async () => {
    setSaving(true);
    setError('');
    try {
      await setProjectAssets(projectId, assets);
      setAssetError('');
      setStep(2);
    } catch (err) {
      setAssetError(err.message || 'This asset set is refused');
    } finally {
      setSaving(false);
    }
  };

  const saveBudget = async () => {
    setSaving(true);
    setError('');
    try {
      await updateProject(projectId, budgetAttributes(budget));
      const alertsError = showAlerts ? await alerts.save() : null;
      if (alertsError) {
        setError(`The budget is saved, but its alert thresholds are not: ${alertsError}`);
        return;
      }
      setStep(3);
    } catch (err) {
      fail(err, 'Failed to save the budget');
    } finally {
      setSaving(false);
    }
  };

  const sendInvites = useCallback(async () => {
    const targets = [
      ...inviteUsers.map((u) => ({ label: u.name, body: { user_id: Number(u.id) } })),
      ...parseEmails(inviteEmails).map((email) => ({ label: email, body: { email } })),
    ];
    if (targets.length === 0) return;
    setSaving(true);
    const results = [];
    for (const t of targets) {
      const body = inviteAllocation === null ? t.body : { ...t.body, allocation: Number(inviteAllocation) };
      try {
        await createProjectInvite(projectId, body);
        results.push({ label: t.label, ok: true });
      } catch (err) {
        results.push({ label: t.label, ok: false, message: err.message });
      }
    }
    setInviteResults(results);
    setInviteUsers([]);
    setInviteEmails(results.filter((r) => !r.ok && r.label.includes('@')).map((r) => r.label).join('\n'));
    setSaving(false);
  }, [inviteUsers, inviteEmails, inviteAllocation, projectId]);

  if (!enterprise) {
    return (
      <>
        <TitleBox top="var(--studio-header-height)">
          <Typography variant="headingXLarge">Add project</Typography>
        </TitleBox>
        <ContentBox>
          <EnterpriseFeatureBadge feature="Projects" />
        </ContentBox>
      </>
    );
  }

  const done = () => navigate(projectId ? `/admin/projects/${projectId}` : '/admin/projects');

  return (
    <>
      <TitleBox top="var(--studio-header-height)">
        <Typography variant="headingXLarge">Add project</Typography>
        <SecondaryLinkButton startIcon={<ArrowBackIcon />} component={Link} to="/admin/projects" color="inherit">
          Back to projects
        </SecondaryLinkButton>
      </TitleBox>
      <ContentBox>
        <Stepper activeStep={step} alternativeLabel sx={{ mb: 4 }} data-testid="project-wizard-stepper">
          {STEPS.map((label) => (
            <Step key={label}>
              <StepLabel>{label}</StepLabel>
            </Step>
          ))}
        </Stepper>
        {error && (
          <Alert severity="error" sx={{ mb: 2 }} onClose={() => setError('')}>
            {error}
          </Alert>
        )}

        {step === 0 && (
          <Grid container spacing={3} data-testid="wizard-step-details">
            <Grid item xs={12} md={6}>
              <TextField
                fullWidth
                required
                label="Name"
                value={details.name}
                onChange={(e) => setDetails({ ...details, name: e.target.value })}
                error={Boolean(detailErrors.name)}
                helperText={detailErrors.name}
                inputProps={{ 'data-testid': 'project-name' }}
              />
            </Grid>
            <Grid item xs={12} md={6}>
              <TextField
                fullWidth
                required
                label="Budget code"
                value={details.budget_code}
                onChange={(e) => setDetails({ ...details, budget_code: e.target.value })}
                error={Boolean(detailErrors.budget_code)}
                helperText={detailErrors.budget_code || 'The charge number spend is reported under; unique across projects.'}
                inputProps={{ 'data-testid': 'project-budget-code' }}
              />
            </Grid>
            <Grid item xs={12}>
              <TextField
                fullWidth
                multiline
                rows={3}
                label="Description"
                value={details.description}
                onChange={(e) => setDetails({ ...details, description: e.target.value })}
              />
            </Grid>
            <Grid item xs={12}>
              <WorkspaceSelect
                permission={P.PROJECTS_WRITE}
                value={details.workspace_id}
                onChange={(ws) => {
                  setDetails((d) => ({ ...d, workspace_id: ws }));
                  setDetailErrors((e) => ({ ...e, workspace_id: '' }));
                }}
                disabled={Boolean(projectId)}
                error={detailErrors.workspace_id}
                helperText="Member Apps are created in this Workspace. A project never moves."
              />
            </Grid>
            <Grid item xs={12}>
              <ProjectRolesField value={roles} onChange={setRoles} />
            </Grid>
            <Grid item xs={12}>
              <Box display="flex" gap={2}>
                <SecondaryOutlineButton onClick={() => navigate('/admin/projects')}>Cancel</SecondaryOutlineButton>
                <PrimaryButton variant="contained" onClick={saveDetails} disabled={saving} data-testid="wizard-save-details">
                  {projectId ? 'Save and continue' : 'Create project'}
                </PrimaryButton>
              </Box>
            </Grid>
          </Grid>
        )}

        {step === 1 && (
          <Box data-testid="wizard-step-assets">
            <Typography variant="bodyLargeDefault" color="text.defaultSubdued" sx={{ mb: 2, display: 'block' }}>
              Every member gets these in their member App. They are checked as an App&apos;s are: privacy levels must fit the model
              providers.
            </Typography>
            <ProjectAssetPicker value={assets} onChange={setAssets} options={options} loading={optionsLoading} error={assetError} />
            <Box display="flex" gap={2} mt={3}>
              <SecondaryOutlineButton onClick={() => setStep(0)}>Back</SecondaryOutlineButton>
              <PrimaryButton variant="contained" onClick={saveAssets} disabled={saving} data-testid="wizard-save-assets">
                Save and continue
              </PrimaryButton>
            </Box>
          </Box>
        )}

        {step === 2 && (
          <Grid container spacing={3} data-testid="wizard-step-budget">
            <Grid item xs={12} md={6}>
              <BudgetField
                label="Project budget (ceiling)"
                value={budget.monthly_budget}
                onChange={(v) => setBudget({ ...budget, monthly_budget: v })}
                period={budget.budget_period}
                onPeriodChange={(v) => setBudget({ ...budget, budget_period: v })}
                alertOnly={budget.enforcement === 'alert_only'}
                emptyLabel="No ceiling"
                emptyHelp="The project's spend is not capped; member allocations still apply."
                testIdPrefix="project-ceiling"
              />
            </Grid>
            <Grid item xs={12} md={6}>
              <FormControl fullWidth>
                <InputLabel id="project-enforcement-label">At the ceiling</InputLabel>
                <Select
                  labelId="project-enforcement-label"
                  label="At the ceiling"
                  value={budget.enforcement}
                  onChange={(e) => setBudget({ ...budget, enforcement: e.target.value })}
                  data-testid="project-enforcement"
                >
                  <MenuItem value="alert_only">Alert only</MenuItem>
                  <MenuItem value="hard_block">Block requests</MenuItem>
                </Select>
                <FormHelperText>Alerts go to administrators, Leads and Coordinators at {formatThresholds(alerts.stored)}.</FormHelperText>
              </FormControl>
            </Grid>
            {showAlerts && (
              <Grid item xs={12} md={6}>
                <BudgetAlertThresholds alerts={alerts} />
              </Grid>
            )}
            <Grid item xs={12} md={6}>
              <BudgetField
                label="Default member allocation"
                value={budget.default_member_allocation}
                onChange={(v) => setBudget({ ...budget, default_member_allocation: v })}
                emptyLabel="No limit"
                emptyHelp="Members' own spending is not capped by default."
                testIdPrefix="project-allocation"
              />
            </Grid>
            <Grid item xs={12}>
              <Box display="flex" gap={2}>
                <SecondaryOutlineButton onClick={() => setStep(1)}>Back</SecondaryOutlineButton>
                <PrimaryButton variant="contained" onClick={saveBudget} disabled={saving || (showAlerts && Boolean(alerts.error))} data-testid="wizard-save-budget">
                  Save and continue
                </PrimaryButton>
              </Box>
            </Grid>
          </Grid>
        )}

        {step === 3 && (
          <Grid container spacing={3} data-testid="wizard-step-invite">
            <Grid item xs={12}>
              <Typography variant="bodyLargeDefault" color="text.defaultSubdued">
                Invite people now or later from the project. Each invite is sent by email and in the portal; joining gives the
                member their own key for this project.
              </Typography>
            </Grid>
            <Grid item xs={12}>
              <RelationshipPicker
                label="Users"
                itemLabel="user"
                value={inviteUsers}
                onChange={setInviteUsers}
                options={users}
                getOptionSecondary={(u) => u.email || undefined}
              />
            </Grid>
            <Grid item xs={12}>
              <TextField
                fullWidth
                multiline
                rows={3}
                label="Email addresses"
                placeholder="one@example.com, two@example.com"
                value={inviteEmails}
                onChange={(e) => setInviteEmails(e.target.value)}
                helperText="For people without an account yet: the invite waits until they sign in with this address."
                inputProps={{ 'data-testid': 'invite-emails' }}
              />
            </Grid>
            <Grid item xs={12} md={6}>
              <BudgetField
                label="Allocation for these invites"
                value={inviteAllocation}
                onChange={setInviteAllocation}
                emptyLabel="Project default"
                emptyHelp="Each member gets the project's default allocation."
                testIdPrefix="invite-allocation"
              />
            </Grid>
            {inviteResults.length > 0 && (
              <Grid item xs={12} data-testid="invite-results">
                {inviteResults.map((r) => (
                  <Alert key={r.label} severity={r.ok ? 'success' : 'error'} sx={{ mb: 1 }}>
                    {r.ok ? `Invited ${r.label}` : `${r.label}: ${r.message}`}
                  </Alert>
                ))}
              </Grid>
            )}
            <Grid item xs={12}>
              <Box display="flex" gap={2}>
                <SecondaryOutlineButton onClick={() => setStep(2)}>Back</SecondaryOutlineButton>
                <SecondaryOutlineButton
                  onClick={sendInvites}
                  disabled={saving || (inviteUsers.length === 0 && parseEmails(inviteEmails).length === 0)}
                  data-testid="wizard-send-invites"
                >
                  Send invites
                </SecondaryOutlineButton>
                <PrimaryButton variant="contained" onClick={done} data-testid="wizard-finish">
                  Finish
                </PrimaryButton>
              </Box>
            </Grid>
          </Grid>
        )}
      </ContentBox>
    </>
  );
};

export default ProjectWizard;
