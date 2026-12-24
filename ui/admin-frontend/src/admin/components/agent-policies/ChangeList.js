import React from "react";
import { Box, Chip, Typography } from "@mui/material";

const KINDS = {
  added: ["Added", "success"],
  removed: ["Removed", "error"],
  changed: ["Changed", "warning"],
  reordered: ["Reordered", "warning"],
};

const Value = ({ label, value }) =>
  value === undefined ? null : (
    <Box component="pre" sx={{ m: 0, fontSize: 13, whiteSpace: "pre-wrap", wordBreak: "break-word" }}>
      {label} {JSON.stringify(value)}
    </Box>
  );

/** What changes in the settings of one agent type. */
const ChangeList = ({ changes, currentVersion }) => {
  if (changes.length === 0) {
    return (
      <Typography variant="body2" color="text.secondary">
        {currentVersion ? `No changes from version ${currentVersion}.` : "No settings."}
      </Typography>
    );
  }
  return (
    <Box component="ul" aria-label="Changes" sx={{ listStyle: "none", p: 0, m: 0 }}>
      {changes.map((c, i) => {
        const [name, color] = KINDS[c.kind] || [c.kind, "default"];
        return (
          // The same path can change more than once.
          // eslint-disable-next-line react/no-array-index-key
          <Box component="li" key={i} sx={{ mb: 1.5 }}>
            <Typography variant="body2" component="div">
              <Chip size="small" color={color} label={name} /> <code>{c.path.join(" › ")}</code> in {c.file}
              {c.position ? `, rule ${c.position}` : ""}
            </Typography>
            <Value label="Before:" value={c.old} />
            <Value label="After:" value={c.new} />
          </Box>
        );
      })}
    </Box>
  );
};

export default ChangeList;
