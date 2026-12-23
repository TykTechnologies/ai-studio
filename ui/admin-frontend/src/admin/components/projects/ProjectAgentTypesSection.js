import React, { useEffect, useState } from 'react';
import { Alert, AlertTitle, Autocomplete, Box, Grid, MenuItem, TextField, Typography } from '@mui/material';
import { PrimaryButton } from '../../styles/sharedStyles';
import { getProjectOlderEdges } from '../../services/projectsService';
import useAgentTypeCatalog from '../coding-agents/useAgentTypeCatalog';
import { EdgeList, count } from './ProjectEdgeWarnings';

const clean = (types) => [...new Set(types.map((t) => t.trim()).filter(Boolean))].sort();

/**
 * The agent types the project's model calls should come from, and what a
 * Microgateway does with a call of another type. An empty list expects
 * nothing. The catalog fills the choices when the caller may read it; an id can
 * be typed either way, and the server refuses one the catalog does not have.
 */
const ProjectAgentTypesSection = ({ project, onSave }) => {
  const a = project?.attributes || {};
  const stored = clean(a.expected_agent_types || []);
  const storedAction = a.agent_type_mismatch_action || 'flag';
  const storedKey = stored.join(' ');
  const [types, setTypes] = useState(stored);
  const [typed, setTyped] = useState('');
  const [action, setAction] = useState(storedAction);
  const catalog = useAgentTypeCatalog();
  const [olderEdges, setOlderEdges] = useState([]);

  useEffect(() => {
    setTypes(storedKey ? storedKey.split(' ') : []);
    setAction(storedAction);
  }, [storedKey, storedAction]);

  useEffect(() => {
    let live = true;
    getProjectOlderEdges(project.id)
      .then((edges) => live && setOlderEdges(edges.withoutAgentTypes))
      .catch(() => {}); // as the page's banner: not for this caller to read
    return () => {
      live = false;
    };
  }, [project.id]);

  const names = new Map(catalog.map((t) => [t.id, t.name]));
  // Text still in the field counts, so that one click on Save is enough.
  const withTyped = clean([...types, typed]);
  const dirty = withTyped.join(' ') !== storedKey || action !== storedAction;

  return (
    <Box data-testid="project-agent-types">
      <Typography variant="headingSmall" component="h3" sx={{ mb: 2 }}>
        Expected agent types
      </Typography>
      <Typography variant="bodyMediumDefault" color="text.defaultSubdued" component="p" sx={{ mb: 1 }}>
        The agent types this project&apos;s model calls should come from. With none listed, every type is accepted.
      </Typography>
      <Typography variant="bodyMediumDefault" color="text.defaultSubdued" component="p" sx={{ mb: 1 }}>
        Only verified agent types, from a token or the agent registry, are ever refused; a declared, detected or unknown
        type is flagged and let through.
      </Typography>
      <Typography variant="bodyMediumDefault" color="text.defaultSubdued" component="p" sx={{ mb: 2 }}>
        This applies to model calls through Microgateways, not to calls through Studio&apos;s own gateway.
      </Typography>
      {stored.length > 0 && olderEdges.length > 0 && (
        <Alert severity="warning" sx={{ mb: 2 }} data-testid="no-agent-types-warning">
          <AlertTitle>{`${count(olderEdges.length)} ${olderEdges.length === 1 ? 'needs' : 'need'} an upgrade`}</AlertTitle>
          <Typography variant="bodyMediumDefault" component="p" sx={{ mb: 1 }}>
            These edge gateways serve this project&apos;s Apps but do not support this setting. They neither flag nor refuse
            a call for its agent type until they are upgraded.
          </Typography>
          <EdgeList edges={olderEdges} testId="no-agent-types-edge" />
        </Alert>
      )}
      <Grid container spacing={3}>
        <Grid item xs={12} md={6}>
          <Autocomplete
            multiple
            freeSolo
            options={catalog.map((t) => t.id)}
            getOptionLabel={(id) => (names.has(id) ? `${names.get(id)} (${id})` : id)}
            filterSelectedOptions
            value={types}
            onChange={(_, v) => setTypes(clean(v))}
            inputValue={typed}
            onInputChange={(_, v) => setTyped(v)}
            onBlur={() => {
              setTypes(withTyped);
              setTyped('');
            }}
            renderInput={(params) => <TextField {...params} label="Agent types" helperText="Ids as in the agent type catalog, for example claude_code." />}
          />
        </Grid>
        <Grid item xs={12} md={6}>
          <TextField select fullWidth label="Calls of another type" value={action} onChange={(e) => setAction(e.target.value)}>
            <MenuItem value="flag">Flag</MenuItem>
            <MenuItem value="refuse">Refuse when verified, else flag</MenuItem>
          </TextField>
        </Grid>
        <Grid item xs={12}>
          <PrimaryButton
            variant="contained"
            disabled={!dirty}
            onClick={() => onSave({ expected_agent_types: withTyped, agent_type_mismatch_action: action })}
            data-testid="settings-save-agent-types"
          >
            Save agent types
          </PrimaryButton>
        </Grid>
      </Grid>
    </Box>
  );
};

export default ProjectAgentTypesSection;
