import React from "react";
import HeadingWithHelp from "./HeadingWithHelp";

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

/**
 * Whether to show an agent's minimum assurance. It is an Enterprise feature,
 * but a level stored under an earlier Enterprise license makes the Community
 * Edition's gateways refuse the agent's calls, so it stays visible there and
 * can be cleared (znqr.666).
 */
export const showsMinAssurance = (isEnterprise, stored) => Boolean(isEnterprise || stored);

/** The heading of an assurance column, with what each level proves. */
export const AssuranceHeading = () => (
  <HeadingWithHelp
    label="Assurance"
    iconLabel="About assurance levels"
    help={
      <>
        What a call signed in this way proves, from weakest to strongest:
        {LEVEL_HELP.map(([level, text]) => (
          <div key={level}>
            <strong>{level}</strong>: {text}
          </div>
        ))}
      </>
    }
  />
);
