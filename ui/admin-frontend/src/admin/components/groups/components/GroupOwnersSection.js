import React from "react";
import { Autocomplete, Box, TextField, Typography } from "@mui/material";
import CollapsibleSection from "../../common/CollapsibleSection";
import { teamMemberEmail, teamMemberName } from "../utils/teamMembersSource";

/**
 * The team's owners (TAS-66): members who get the team's spend anomaly
 * notifications and see its anomalies in the portal. Only members can be
 * owners; removing a member removes the ownership.
 */
const GroupOwnersSection = ({ members, value, onChange }) => {
  const options = members || [];
  const selected = options.filter((m) => value.includes(String(m.id)));
  return (
    <CollapsibleSection title="Team owners" defaultExpanded>
      <Box sx={{ px: 2, pb: 2 }}>
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
          Owners are notified of the team's spend anomalies and can see and acknowledge them in the portal. Owners must
          be members of the team.
        </Typography>
        <Autocomplete
          multiple
          id="group-owner-select"
          options={options}
          value={selected}
          onChange={(_, picked) => onChange(picked.map((m) => String(m.id)))}
          getOptionLabel={(m) => teamMemberName(m) || teamMemberEmail(m) || `#${m.id}`}
          isOptionEqualToValue={(o, v) => String(o.id) === String(v.id)}
          noOptionsText="Add members to the team first"
          renderInput={(params) => <TextField {...params} label="Owners" />}
        />
      </Box>
    </CollapsibleSection>
  );
};

export default GroupOwnersSection;
