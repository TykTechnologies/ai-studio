import React from "react";
import { Tooltip } from "@mui/material";
import Unverified from "../common/Unverified";

// Who a session belongs to: the Studio user's name, else the end user the
// client declared, else the gateway's on-behalf-of subject (TAS-126), else
// the Studio user id. For a viewer without
// trace-content read the API returns the end user as a 32-hex pseudonym
// (jyx.174); it is labelled as such so it is not mistaken for an id the
// client sent, and it is the same pseudonym exports carry. An on-behalf-of
// subject that was not verified is marked, and so is an end user of the same
// name: X-Tyk-User-Id sets both. A session does not say when a call does not, or
// when its calls were not stored (sampling).
const SessionUser = ({ session, masked }) => {
  const s = session || {};
  if (s.user_name) return s.user_name;
  const endUser = s.end_user || s.on_behalf_of;
  if (endUser) {
    const name = masked ? (
      <Tooltip title="Pseudonym: your role sees end users as stable pseudonyms, not the ids clients sent">
        <span data-testid="end-user-pseudonym">{endUser} (pseudonym)</span>
      </Tooltip>
    ) : (
      endUser
    );
    return (
      <>
        {name} {endUser === s.on_behalf_of && <Unverified verification={s.on_behalf_of_verification} sayMissing />}
      </>
    );
  }
  return s.user_id ? `User ${s.user_id}` : "—";
};

export default SessionUser;
