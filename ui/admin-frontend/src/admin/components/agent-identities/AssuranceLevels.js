import React from "react";
import { Box, Tooltip } from "@mui/material";
import InfoOutlinedIcon from "@mui/icons-material/InfoOutlined";

// What each recorded assurance level says about a call. The value itself
// stays visible: logs show it, and a minimum assurance is set to it.
const LEVEL_NOTES = {
  key: "shared secret",
  jwt: "agent alone",
  delegated: "acting for a user",
  attested: "workload identity",
};

const LEVEL_HELP = [
  ["key", "a shared secret, such as an agent's key."],
  ["jwt", "a token from a trusted issuer that identifies the client, but no person."],
  ["delegated", "a token that proves both a person and the client or agent acting for them."],
  ["attested", "a workload identity: a SPIFFE SVID."],
];

/** An identity's assurance_levels as text, for example "jwt (agent alone), delegated (acting for a user)". */
export const assuranceLevelsText = (levels) =>
  levels?.length ? levels.map((l) => (LEVEL_NOTES[l] ? `${l} (${LEVEL_NOTES[l]})` : l)).join(", ") : "—";

/** The heading of an assurance column, with what each level proves. */
export const AssuranceHeading = () => (
  <Box component="span" sx={{ display: "inline-flex", alignItems: "center", gap: 0.5 }}>
    Assurance
    <Tooltip
      title={
        <>
          What a call signed in this way proves, from weakest to strongest:
          {LEVEL_HELP.map(([level, text]) => (
            <div key={level}>
              <strong>{level}</strong>: {text}
            </div>
          ))}
        </>
      }
    >
      <InfoOutlinedIcon fontSize="inherit" tabIndex={0} role="img" aria-label="About assurance levels" aria-hidden={false} />
    </Tooltip>
  </Box>
);
