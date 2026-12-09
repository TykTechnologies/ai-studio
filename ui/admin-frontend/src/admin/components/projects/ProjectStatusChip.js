import React from 'react';
import { Chip } from '@mui/material';

/** The status chip of a project. */
const ProjectStatusChip = ({ status }) =>
  status === 'archived' ? (
    <Chip size="small" label="Archived" data-testid="project-status-archived" />
  ) : (
    <Chip size="small" color="success" variant="outlined" label="Active" data-testid="project-status-active" />
  );

export default ProjectStatusChip;
