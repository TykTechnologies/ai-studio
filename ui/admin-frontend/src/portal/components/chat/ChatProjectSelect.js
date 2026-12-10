import React, { useEffect, useState } from 'react';
import { FormControl, InputLabel, MenuItem, Select, Tooltip } from '@mui/material';
import pubClient from '../../../admin/utils/pubClient';

const NONE = '';

/** The caller's projects a chat can be charged to: active memberships of active projects. */
export const chargeableProjects = (memberships) =>
  (memberships || [])
    .filter((m) => m.status === 'active' && m.project?.attributes?.status !== 'archived')
    .map((m) => ({
      id: String(m.project.id),
      name: m.project.attributes?.name || `Project ${m.project.id}`,
      code: m.project.attributes?.budget_code || '',
    }));

/**
 * Header selector for the project a chat session's spend is charged to
 * (Enterprise projects). Renders nothing until the session exists, in
 * Community Edition, or when the user has no project to charge.
 */
const ChatProjectSelect = ({ sessionId }) => {
  const [options, setOptions] = useState([]);
  const [value, setValue] = useState(NONE);
  const [error, setError] = useState('');

  useEffect(() => {
    if (!sessionId) return undefined;
    let cancelled = false;
    (async () => {
      try {
        const [mine, current] = await Promise.all([
          pubClient.get('/common/projects'),
          pubClient.get(`/common/chat-sessions/${sessionId}/project`),
        ]);
        if (cancelled) return;
        setOptions(chargeableProjects(mine.data?.data));
        const pid = current.data?.data?.project_id;
        setValue(pid == null ? NONE : String(pid));
      } catch {
        // Community Edition (402) or no session record yet: no selector.
        if (!cancelled) setOptions([]);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [sessionId]);

  if (!sessionId || options.length === 0) return null;

  const handleChange = async (event) => {
    const next = event.target.value;
    const previous = value;
    setValue(next);
    setError('');
    try {
      await pubClient.put(`/common/chat-sessions/${sessionId}/project`, {
        project_id: next === NONE ? null : Number(next),
      });
    } catch (err) {
      setValue(previous);
      setError(err.response?.data?.errors?.[0]?.detail || 'Could not change the project');
    }
  };

  // A selection the list no longer offers (left, suspended, archived) shows
  // as no project: such a session is charged to none.
  const shown = options.some((o) => o.id === value) ? value : NONE;

  return (
    <Tooltip title={error || 'The project this chat is charged to'}>
      <FormControl size="small" sx={{ minWidth: 180 }} error={!!error}>
        <InputLabel id="chat-project-label">Project</InputLabel>
        <Select
          labelId="chat-project-label"
          label="Project"
          value={shown}
          onChange={handleChange}
          inputProps={{ 'data-testid': 'chat-project-select' }}
        >
          <MenuItem value={NONE}>No project</MenuItem>
          {options.map((o) => (
            <MenuItem key={o.id} value={o.id}>
              {o.code ? `${o.name} (${o.code})` : o.name}
            </MenuItem>
          ))}
        </Select>
      </FormControl>
    </Tooltip>
  );
};

export default ChatProjectSelect;
