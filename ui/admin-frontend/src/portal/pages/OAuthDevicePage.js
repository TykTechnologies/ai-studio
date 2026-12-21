import React, { useState, useEffect, useCallback } from 'react';
import { useLocation } from 'react-router-dom';
import { Typography, Box, CircularProgress, FormControl, MenuItem, Select, Alert } from '@mui/material';
import pubClient from '../../admin/utils/pubClient';
import AuthLayout from './AuthLayout';
import { PrimaryButton, DangerOutlineButton } from '../../admin/styles/sharedStyles';
import { FormLabel, FormText, StyledTextField } from '../styles/authStyles';
import SignInProjectSelect, { initialSignInProject, signInProjectBound, PROJECT_APP_TEXT } from '../components/SignInProjectSelect';

// The verification page of the device authorization grant (RFC 8628): the
// user enters the code a command-line tool showed them (or arrives with it
// in ?user_code=), checks which application asks, picks the App whose
// access it gets, and approves or denies. Signing in is required: a 401
// sends the browser to the login page, which returns here.

const errorText = (err, fallback) =>
  err.response?.data?.errors?.[0]?.detail || fallback;

function OAuthDevicePage() {
  const location = useLocation();
  const [code, setCode] = useState('');
  const [details, setDetails] = useState(null);
  const [appId, setAppId] = useState('');
  const [projectId, setProjectId] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [done, setDone] = useState('');

  const lookUp = useCallback(async (userCode) => {
    setBusy(true);
    setError('');
    try {
      const res = await pubClient.get('/auth/device_details', { params: { user_code: userCode } });
      setDetails(res.data);
      const apps = res.data.apps || [];
      setAppId(apps.length === 1 ? apps[0].id : '');
      setProjectId(initialSignInProject(res.data));
    } catch (err) {
      if (err.response?.status !== 401) {
        setError(errorText(err, 'This code is not valid. Check it and try again.'));
      }
    } finally {
      setBusy(false);
    }
  }, []);

  useEffect(() => {
    const prefilled = new URLSearchParams(location.search).get('user_code');
    if (prefilled) {
      setCode(prefilled);
      lookUp(prefilled);
    }
  }, [location.search, lookUp]);

  const decide = async (decision) => {
    setBusy(true);
    setError('');
    try {
      const body = { user_code: code, decision };
      // A project-bound sign-in uses the user's App in the project: no App
      // is sent (the server refuses a different one).
      if (decision !== 'approve') {
        body.app_id = 0;
      } else if (!signInProjectBound(details?.agent_type, details?.projects)) {
        body.app_id = appId;
      }
      if (decision === 'approve' && projectId) body.project_id = projectId;
      await pubClient.post('/auth/device_decision', body);
      setDone(decision);
    } catch (err) {
      if (err.response?.status !== 401) {
        setError(errorText(err, 'The decision could not be saved.'));
      }
    } finally {
      setBusy(false);
    }
  };

  if (done) {
    return (
      <AuthLayout>
        <Typography variant="headingXLarge" component="h1" gutterBottom align="center" color="text.primary">
          {done === 'approve' ? 'Device connected' : 'Request denied'}
        </Typography>
        <FormText sx={{ mt: 2, textAlign: 'center' }}>
          {done === 'approve'
            ? 'You can close this page and return to your terminal.'
            : 'The application was not given access. You can close this page.'}
        </FormText>
      </AuthLayout>
    );
  }

  if (!details) {
    return (
      <AuthLayout>
        <Typography variant="headingXLarge" component="h1" gutterBottom align="center" color="text.primary">
          Connect a device
        </Typography>
        <Box
          component="form"
          onSubmit={(e) => {
            e.preventDefault();
            if (code.trim()) lookUp(code.trim());
          }}
        >
          <FormLabel component="label" htmlFor="device-user-code">Code</FormLabel>
          <FormText sx={{ mt: 1, mb: 2 }}>Enter the code shown by the application you are signing in to.</FormText>
          <StyledTextField
            id="device-user-code"
            fullWidth
            value={code}
            onChange={(e) => setCode(e.target.value.toUpperCase())}
            placeholder="XXXX-XXXX"
            autoComplete="off"
            inputProps={{ maxLength: 16 }}
          />
          {error && <Alert severity="error" sx={{ mt: 2 }}>{error}</Alert>}
          <Box sx={{ display: 'flex', mt: 3 }}>
            <PrimaryButton type="submit" sx={{ flex: 1 }} disabled={busy || !code.trim()}>
              {busy ? <CircularProgress size={20} /> : 'Continue'}
            </PrimaryButton>
          </Box>
        </Box>
      </AuthLayout>
    );
  }

  const apps = details.apps || [];
  const projectBound = signInProjectBound(details.agent_type, details.projects);
  return (
    <AuthLayout>
      <Typography variant="headingXLarge" component="h1" gutterBottom align="center" color="text.primary">
        Authorize device
      </Typography>
      <FormText sx={{ mt: 2, mb: 1, textAlign: 'center' }}>
        <Box component="strong" sx={{ fontWeight: 'bold' }}>{details.client_name || details.client_id}</Box>{' '}
        {details.agent_type
          ? 'is asking to use the LLMs of one of your Apps.'
          : 'is asking to use the tools of one of your Apps.'}
      </FormText>
      <FormText sx={{ mb: 1, textAlign: 'center' }}>
        Code <Box component="strong" data-testid="device-code">{code}</Box>: only continue if it matches the code on your device.
      </FormText>
      <Box sx={{ mb: 2 }} data-testid="device-client">
        <FormText sx={{ fontSize: '0.75rem', wordBreak: 'break-all' }}>
          Client ID: <span data-testid="device-client-id">{details.client_id}</span>
        </FormText>
        <FormText sx={{ fontSize: '0.75rem' }}>
          Access requested: <span data-testid="device-scopes">{details.scope ? details.scope.split(' ').join(', ') : 'the tools of the App you select'}</span>
        </FormText>
        <FormText sx={{ fontSize: '0.75rem' }} data-testid="device-registration">
          {details.self_registered
            ? 'Registered by the application itself: its name has not been checked by your administrator.'
            : 'Provisioned by your administrator.'}
        </FormText>
      </Box>
      {/* RFC 8628 section 5.4: a device code link can be sent to someone
          else to get their access (remote phishing). */}
      <Alert severity="warning" sx={{ mb: 2 }} data-testid="device-phishing-warning">
        Only allow this if you started this sign-in yourself, just now, on a device you control.
        If someone sent you this link or code, deny.
      </Alert>

      {projectBound ? (
        <FormText sx={{ mb: 2 }} data-testid="device-project-app">{PROJECT_APP_TEXT}</FormText>
      ) : apps.length === 0 ? (
        <Alert severity="warning" sx={{ mb: 2 }}>
          You have no active App to give access to. Create an App first, or deny this request.
        </Alert>
      ) : (
        <Box mb={2}>
          <FormLabel component="label" id="device-app-label">App</FormLabel>
          <FormControl fullWidth sx={{ mt: 1 }}>
            <Select
              aria-labelledby="device-app-label"
              value={appId}
              onChange={(e) => setAppId(e.target.value)}
              displayEmpty
            >
              <MenuItem value="" disabled>Select an app...</MenuItem>
              {apps.map((app) => (
                <MenuItem key={app.id} value={app.id}>{app.name}</MenuItem>
              ))}
            </Select>
          </FormControl>
        </Box>
      )}

      {details.agent_type && (
        <SignInProjectSelect
          projects={details.projects}
          value={projectId}
          onChange={setProjectId}
          required={details.project_required}
        />
      )}

      {error && <Alert severity="error" sx={{ mb: 2 }}>{error}</Alert>}

      <Box sx={{ display: 'flex', gap: 2, mt: 3 }}>
        <DangerOutlineButton onClick={() => decide('deny')} sx={{ flex: 1 }} disabled={busy}>
          Deny
        </DangerOutlineButton>
        <PrimaryButton onClick={() => decide('approve')} sx={{ flex: 1 }} disabled={busy || (!projectBound && !appId) || (details.project_required && !projectId)}>
          Allow
        </PrimaryButton>
      </Box>
    </AuthLayout>
  );
}

export default OAuthDevicePage;
