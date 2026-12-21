import React from 'react';
import { Box, FormControl, MenuItem, Select } from '@mui/material';
import { FormLabel, FormText } from '../styles/authStyles';

// The project a coding agent's sign-in is bound to (znqr.32), on the device
// and consent pages. Shown only for a sign-in client with projects: the
// server binds the default one when none is chosen, and refuses the
// approval when it must be chosen (projectRequired).
export const initialSignInProject = (details) => {
  const def = details?.default_project_id;
  return def ? def : '';
};

// signInProjectBound reports whether a sign-in will be bound to a project:
// a coding agent's sign-in by a user with projects. Its App is then the
// user's App in that project (znqr.171): the page shows no App choice and
// sends no App, which the server would refuse.
export const signInProjectBound = (agentType, projects) =>
  Boolean(agentType) && Array.isArray(projects) && projects.length > 0;

export const PROJECT_APP_TEXT = 'This sign-in uses your App in the project below.';

function SignInProjectSelect({ projects, value, onChange, required }) {
  if (!projects || projects.length === 0) return null;
  return (
    <Box mb={2} data-testid="sign-in-project">
      <FormLabel component="label" id="sign-in-project-label">Project</FormLabel>
      <FormText sx={{ mt: 1, mb: 1 }}>
        {required
          ? 'Choose the project this sign-in is for. Its usage is charged to that project.'
          : 'Usage of this sign-in is charged to this project.'}
      </FormText>
      <FormControl fullWidth>
        <Select
          aria-labelledby="sign-in-project-label"
          value={value}
          onChange={(e) => onChange(e.target.value)}
          displayEmpty
        >
          <MenuItem value="" disabled>Select a project...</MenuItem>
          {projects.map((p) => (
            <MenuItem key={p.id} value={p.id}>{p.name} ({p.budget_code})</MenuItem>
          ))}
        </Select>
      </FormControl>
    </Box>
  );
}

export default SignInProjectSelect;
