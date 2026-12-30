import React, { useCallback, useEffect, useRef, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { Alert, Button, Chip, Link, MenuItem, Stack, TextField, Typography } from "@mui/material";
import DataTable from "../components/common/DataTable";
import EnterpriseFeatureBadge from "../components/common/EnterpriseFeatureBadge";
import { useLoaded } from "../components/agent-policies/useAgentPolicies";
import DecisionRetention from "../components/coding-agents/DecisionRetention";
import useAgentTypeCatalog from "../components/coding-agents/useAgentTypeCatalog";
import { agentTypeName, apiError, formatTime } from "../components/coding-agents/format";
import { useEdition } from "../context/EditionContext";
import { usePermissions } from "../context/PermissionsContext";
import { toolDecisionService } from "../services/toolDecisionService";
import { ContentBox, TitleBox } from "../styles/sharedStyles";
import apiClient from "../utils/apiClient";
import { listAll } from "../utils/listAll";
import { P } from "../rbac/permissions";

const DAY = 24 * 3600e3;
const RANGES = { "24h": ["Last 24 hours", DAY], "7d": ["Last 7 days", 7 * DAY], "30d": ["Last 30 days", 30 * DAY] };
const LONGEST = Math.max(...Object.values(RANGES).map(([, length]) => length));
const OUTCOMES = { allow: "Allow", deny: "Deny", ask: "Ask", none: "No rule decided" };
const GAPS = { any: "Not fully checked", none: "Fully checked" };
const GAP_TEXT = {
  not_evaluable: "The rules could not check this call in full.",
  rollback: "The machine had an older copy of the rules, so it used those installed with it.",
};
// A client chooses the name, which can be one that every object has.
const gapText = (gap) => (Object.hasOwn(GAP_TEXT, gap) ? GAP_TEXT[gap] : `Not fully checked: ${gap}`);
const COLORS = { allow: "success", deny: "error", ask: "warning" };

const Title = () => (
  <TitleBox top="64px">
    <Typography variant="headingXLarge" component="h1">
      Tool decisions
    </Typography>
  </TitleBox>
);

const Details = ({ children }) => (
  <Typography variant="caption" color="text.secondary" component="div">
    {children}
  </Typography>
);

const FilterSelect = ({ label, value, options, all = "All", onChange }) => (
  <TextField select size="small" label={label} value={value} onChange={(e) => onChange(e.target.value)} sx={{ minWidth: 170 }} SelectProps={{ displayEmpty: true }} InputLabelProps={{ shrink: true }}>
    {all && <MenuItem value="">{all}</MenuItem>}
    {/* A filter from a link can have a value that is not on the list. */}
    {value && !options.some(([id]) => id === value) && <MenuItem value={value}>{value}</MenuItem>}
    {options.map(([id, name]) => (
      <MenuItem key={id} value={id}>
        {name}
      </MenuItem>
    ))}
  </TextField>
);

/** A text that filters once it is entered. */
const FilterText = ({ label, value, onChange }) => {
  const [text, setText] = useState(value);
  useEffect(() => setText(value), [value]);
  const apply = () => text.trim() !== value && onChange(text.trim());
  return (
    <TextField
      size="small"
      label={label}
      value={text}
      onChange={(e) => setText(e.target.value)}
      onBlur={apply}
      onKeyDown={(e) => e.key === "Enter" && apply()}
      InputLabelProps={{ shrink: true }}
    />
  );
};

/** A value that filters the list by itself. */
const FilterLink = ({ label, onClick, children }) => (
  <Link component="button" type="button" variant="body2" aria-label={label} onClick={onClick} sx={{ textAlign: "left", wordBreak: "break-all" }}>
    {children}
  </Link>
);

const outcomeLabel = (d) => {
  if (!d.outcome) return "No rule decided";
  return d.mode === "log_only" ? `Would ${d.outcome}` : OUTCOMES[d.outcome] || d.outcome;
};

const useUsers = () => {
  const { can } = usePermissions();
  const allowed = can(P.USERS_READ);
  const [users, setUsers] = useState([]);
  useEffect(() => {
    if (!allowed) return undefined;
    let current = true;
    listAll(apiClient, "/users")
      .then((r) => current && setUsers((r.data?.data || []).map((u) => [String(u.id), u.attributes?.name || u.attributes?.email || `User ${u.id}`])))
      .catch(() => {});
    return () => {
      current = false;
    };
  }, [allowed]);
  return users;
};

const KEYS = ["range", "user_id", "agent_type", "session_id", "pack_id", "rule_id", "outcome", "gap"];

// The days decisions are kept: undefined until the answer, 0 without one.
const useRetention = () => {
  const [days, setDays] = useState();
  useEffect(() => {
    let current = true;
    toolDecisionService
      .settings()
      .then((s) => current && setDays(s.retention_days))
      .catch(() => current && setDays(0));
    return () => {
      current = false;
    };
  }, []);
  return [days, setDays];
};

const ToolDecisionList = () => {
  const [retention, setRetention] = useRetention();
  const ranges = retention * DAY > LONGEST ? { ...RANGES, kept: [`Last ${retention} days`, retention * DAY] } : RANGES;
  const catalog = useAgentTypeCatalog();
  const users = useUsers();
  const [params, setParams] = useSearchParams();
  const query = params.toString();
  const get = (key) => params.get(key) || "";
  // If no more than the longest range is kept, that one has all of it.
  const wanted = get("range") === "kept" && !ranges.kept ? "30d" : get("range");
  const range = Object.hasOwn(ranges, wanted) ? wanted : "24h";
  const waiting = get("range") === "kept" && retention === undefined;
  const update = (patch) => {
    const next = Object.entries({ ...Object.fromEntries(KEYS.map((k) => [k, get(k)])), range: waiting ? get("range") : wanted, ...patch }).filter(([, v]) => v !== "");
    setParams(new URLSearchParams(next), { replace: true });
  };
  // The cursor of each visited page, for the filters they were read with: any
  // other filter starts again at the first page.
  const [pager, setPager] = useState({ query, cursors: [null] });
  const cursors = pager.query === query ? pager.cursors : [null];
  const cursor = cursors[cursors.length - 1];
  const length = ranges[range][1];

  // Later pages start where the first one did, or the oldest decisions would
  // drop out of them.
  const from = useRef("");

  const fetchPage = useCallback(() => {
    if (waiting) return new Promise(() => {}); // asked again once the range is known
    if (!cursor) from.current = new Date(Date.now() - length).toISOString();
    const filters = Object.fromEntries([...new URLSearchParams(query)].filter(([k, v]) => k !== "range" && KEYS.includes(k) && v !== ""));
    return toolDecisionService.list({
      ...filters,
      from: from.current,
      ...(cursor && { cursor }),
    });
  }, [query, length, cursor, waiting]);
  const { data, error, reload } = useLoaded(fetchPage);
  const filtered = KEYS.some((k) => k !== "range" && get(k));

  const columns = [
    { field: "decided_at", headerName: "Time", renderCell: (d) => formatTime(d.decided_at) },
    {
      field: "user",
      headerName: "User",
      renderCell: (d) => (
        <>
          {d.user_name || d.user_email || `User ${d.user_id}`}
          {d.user_name && d.user_email && <Details>{d.user_email}</Details>}
        </>
      ),
    },
    {
      field: "agent_type",
      headerName: "Agent and session",
      renderCell: (d) => (
        <>
          {agentTypeName(d.agent_type, catalog)}
          {d.session_id && (
            <div>
              <FilterLink label={`Only session ${d.session_id}`} onClick={() => update({ session_id: d.session_id })}>
                {d.session_id}
              </FilterLink>
            </div>
          )}
        </>
      ),
    },
    {
      field: "tool",
      headerName: "Tool",
      renderCell: (d) => (
        <>
          {d.tool_kind}
          {(d.mcp_server || d.tool) && <Details>{[d.mcp_server, d.tool].filter(Boolean).join("/")}</Details>}
        </>
      ),
    },
    {
      field: "outcome",
      headerName: "Outcome",
      renderCell: (d) => (
        <>
          <Chip size="small" variant="outlined" color={(d.mode !== "log_only" && COLORS[d.outcome]) || "default"} label={outcomeLabel(d)} />
          {d.outcome && d.mode === "log_only" && <Details>Log only: nothing was applied.</Details>}
          {d.gap && <Details>{gapText(d.gap)}</Details>}
        </>
      ),
    },
    {
      field: "rule_id",
      headerName: "Rule",
      renderCell: (d) =>
        d.rule_id ? (
          <>
            <FilterLink label={`Only rule ${d.rule_id} of ${d.pack_id}`} onClick={() => update({ pack_id: d.pack_id, rule_id: d.rule_id })}>
              {d.rule_id}
            </FilterLink>
            <Details>
              {d.pack_id}, version {d.pack_version}
            </Details>
          </>
        ) : (
          "–"
        ),
    },
  ];

  return (
    <>
      <Title />
      <ContentBox>
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
          What tool rules decided about the calls of coding agents, as the developers&apos; machines reported it. The
          command, the path and the arguments are never sent to AI Studio.
        </Typography>
        <DecisionRetention retentionDays={retention || 0} onSaved={(s) => setRetention(s.retention_days)} />
        <Stack direction="row" spacing={2} useFlexGap sx={{ mb: 2, flexWrap: "wrap", alignItems: "center" }}>
          <FilterSelect label="Time" all="" value={range} options={Object.entries(ranges).map(([id, [name]]) => [id, name])} onChange={(v) => update({ range: v })} />
          {(users.length > 0 || get("user_id")) && (
            <FilterSelect label="User" value={get("user_id")} options={users} onChange={(v) => update({ user_id: v })} />
          )}
          <FilterSelect label="Agent type" value={get("agent_type")} options={catalog.map((t) => [t.id, t.name])} onChange={(v) => update({ agent_type: v })} />
          <FilterSelect label="Outcome" value={get("outcome")} options={Object.entries(OUTCOMES)} onChange={(v) => update({ outcome: v })} />
          <FilterSelect label="Check" value={get("gap")} options={Object.entries(GAPS)} onChange={(v) => update({ gap: v })} />
          <FilterText label="Session" value={get("session_id")} onChange={(v) => update({ session_id: v })} />
          <FilterText label="Policy ID" value={get("pack_id")} onChange={(v) => update({ pack_id: v })} />
          <FilterText label="Rule ID" value={get("rule_id")} onChange={(v) => update({ rule_id: v })} />
          {filtered && (
            <Button size="small" onClick={() => setParams(new URLSearchParams({ range }), { replace: true })}>
              Clear filters
            </Button>
          )}
        </Stack>
        {error && (
          <Alert
            severity="error"
            sx={{ mb: 2 }}
            action={
              <Button color="inherit" size="small" onClick={reload}>
                Reload
              </Button>
            }
          >
            {apiError(error, "Could not load the decisions.")}
          </Alert>
        )}
        {(data || !error) && (
          <>
            <DataTable
              ariaLabel="Tool decisions"
              rowKey="decision_id"
              columns={columns}
              data={data?.decisions || []}
              loading={!data}
              emptyMessage={filtered ? "No decisions match the filters" : "No decisions in this time"}
            />
            <Stack direction="row" spacing={2} sx={{ mt: 2, alignItems: "center", justifyContent: "flex-end" }}>
              <Typography variant="body2" color="text.secondary">
                Page {cursors.length}
              </Typography>
              <Button variant="outlined" disabled={cursors.length === 1} onClick={() => setPager({ query, cursors: cursors.slice(0, -1) })}>
                Previous
              </Button>
              <Button variant="outlined" disabled={!data?.next} onClick={() => setPager({ query, cursors: [...cursors, data.next] })}>
                Next
              </Button>
            </Stack>
          </>
        )}
      </ContentBox>
    </>
  );
};

// The decision log of tool rules (TAS-109, Enterprise). The Community Edition
// shows the upgrade panel without asking the API.
const ToolDecisions = () => {
  const { isEnterprise } = useEdition();
  if (isEnterprise) return <ToolDecisionList />;
  return (
    <>
      <Title />
      <ContentBox>
        <EnterpriseFeatureBadge
          feature="Tool decisions"
          description="See what tool rules allowed, denied or asked about on developers' machines, per user, agent and session."
        />
      </ContentBox>
    </>
  );
};

export default ToolDecisions;
