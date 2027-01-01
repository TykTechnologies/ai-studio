import React from "react";
import { Box, Tooltip, Typography } from "@mui/material";
import Unverified from "../common/Unverified";
import { TYPE_MISMATCH_LABELS, VERSION_FLAG_LABELS, agentTypeName, formatMoney, usageCost } from "./format";

// The rules a coding session ran under (TAS-156), for its page and for the
// header of its agent trace. Both show what codingSessionService.get answers.

// Sources of an agent type that a client cannot choose.
const VERIFIED_SOURCES = ["registry", "token"];

// How the agent type of all the session's own calls was established: as little
// verified as the least of them.
export const typeVerification = (sources = []) => {
  if (sources.length === 0) return "";
  if (sources.every((s) => VERIFIED_SOURCES.includes(s))) return "verified";
  return sources.every((s) => s === "declared") ? "declared" : "none";
};

const Verification = ({ value }) => (value === "verified" ? "(verified)" : <Unverified verification={value} sayMissing />);

const Line = ({ warning = false, children }) => (
  <Typography variant="caption" color={warning ? "warning.main" : "text.secondary"} component="div">
    {children}
  </Typography>
);

const Agent = ({ session, governance: g, catalog }) => (
  <>
    <span>{[agentTypeName(session.agent_type, catalog), session.agent_type_version].filter(Boolean).join(" ")}</span>{" "}
    {session.agent_type && <Verification value={typeVerification(g.agent_type_sources)} />}
    {(g.version_flags || []).map((f) => (
      <Line key={f} warning>
        {VERSION_FLAG_LABELS[f] || f}
      </Line>
    ))}
    {(g.agent_type_mismatches || []).map((m) => (
      <Line key={m} warning>
        {TYPE_MISMATCH_LABELS[m] || m}
      </Line>
    ))}
  </>
);

const Policies = ({ governance: g }) => (
  <>
    {g.policies.map((p) => (
      <div key={JSON.stringify([p.id, p.version, p.verification])}>
        <span>
          {p.id}
          {p.version && ` v${p.version}`}
        </span>{" "}
        <Verification value={p.verification} />
      </div>
    ))}
    {g.more_policies && <Line>And others</Line>}
    {/* Without stored calls nothing is known: retention deletes them first. */}
    {g.policies.length === 0 && (g.calls_without_policy > 0 ? "None named" : "–")}
    {g.policies.length > 0 && g.calls_without_policy > 0 && <Line warning>Calls that named none: {g.calls_without_policy}</Line>}
  </>
);

const Repositories = ({ governance: g }) => (
  <>
    {g.repositories.length === 0 && "–"}
    {g.repositories.map((r) => (
      <div key={r}>{r}</div>
    ))}
    {g.repositories.length > 0 && <Unverified verification="declared" />}
    {g.more_repositories && <Line>And others</Line>}
  </>
);

const CAP_HINT =
  "The cap that is set now, and what the session spent. Microgateways enforce the cap by their own count, which can be lower. They also refuse a session once the session that started it has reached its cap. Studio's own gateway does not enforce it.";

const Cap = ({ session, cap }) => (
  <>
    <Tooltip title={CAP_HINT} describeChild>
      <span tabIndex={0}>
        {!session.incomplete && `${usageCost(session.usage)} of `}
        {formatMoney(cap.amount)}
      </span>
    </Tooltip>
    {cap.autonomy_class === "autonomous" && <Line>For autonomous sessions</Line>}
    {cap.on_exhaustion?.action === "downgrade" && <Line>Then a cheaper model, {cap.on_exhaustion.model}</Line>}
    {session.incomplete && <Line>Used: no longer known, because old calls are deleted</Line>}
  </>
);

const PERMISSION_LABELS = { "projects:read": "projects", "agent-types:read": "agent types" };

const CapNeeds = ({ needs }) => (
  <Typography variant="body2" color="text.secondary" component="span">
    Needs permission to read {needs.map((p) => PERMISSION_LABELS[p] || p).join(" and ")}
  </Typography>
);

/** What to show as [label, content] about a session of codingSessionService.get. */
export const governanceFacts = (session, catalog) => {
  const g = session.governance;
  const facts = [["Coding agent", <Agent session={session} governance={g || {}} catalog={catalog} />]];
  if (!g) return facts;
  facts.push(["Policy", <Policies governance={g} />], ["Repository", <Repositories governance={g} />]);
  // Who may not read the caps is told so, whether or not there is one. Without a
  // cap nothing is shown.
  if (g.session_cap) facts.push(["Session cap", <Cap session={session} cap={g.session_cap} />]);
  else if (g.session_cap_needs?.length > 0) facts.push(["Session cap", <CapNeeds needs={g.session_cap_needs} />]);
  return facts.map(([label, content]) => [label, <Box sx={{ overflowWrap: "anywhere" }}>{content}</Box>]);
};
