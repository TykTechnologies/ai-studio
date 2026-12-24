import React, { useCallback, useMemo, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { Alert, Button, MenuItem, Stack, TextField, Typography } from "@mui/material";
import DateRangePicker from "../components/common/DateRangePicker";
import Section from "../components/common/Section";
import { useLoaded } from "../components/agent-policies/useAgentPolicies";
import InsightsSection from "../components/coding-agents/InsightsSection";
import ResourceFilter from "../components/coding-agents/ResourceFilter";
import UsageTable from "../components/coding-agents/UsageTable";
import useAgentTypeCatalog from "../components/coding-agents/useAgentTypeCatalog";
import { agentTypeName, apiError, daysAgo } from "../components/coding-agents/format";
import { ESTIMATED_TEXT, coverageText, totalsRows } from "../components/coding-agents/ledgerUsage";
import { codingSessionService } from "../services/codingSessionService";
import { ContentBox, TitleBox } from "../styles/sharedStyles";
import { P } from "../rbac/permissions";
import { usePermissions } from "../context/PermissionsContext";

// What the context of all coding agents was made of and cost (TAS-105,
// Enterprise), from the context ledger. The filters are in the URL.

const DATE = /^\d{4}-\d{2}-\d{2}$/;
const NUMBER = /^\d+$/;
const TYPE = /^[A-Za-z0-9_.:-]{1,255}$/;
const NONE = [];
const FEW = 20;

const matching = (value, pattern) => (value && pattern.test(value) ? value : "");

const RESOURCES = [
  { name: "project", label: "Project", path: "/projects", none: "No project", permission: P.PROJECTS_READ },
  { name: "team", label: "Team", path: "/groups", none: "No team", permission: P.GROUPS_READ },
  { name: "app", label: "App", path: "/apps", permission: P.APPS_READ },
  { name: "user", label: "User", path: "/users", none: "Unknown user", permission: P.USERS_READ },
];

const load = async (params) => {
  const [types, categories, tools] = await Promise.all(
    ["agent_type", "category", "tool"].map((by) => codingSessionService.ledgerTotals({ ...params, group_by: by })),
  );
  return { types, categories, tools };
};

const CATEGORY = [{ field: "name", headerName: "Category", renderCell: (r) => r.name || r.id }];
const TOOL = [{ field: "name", headerName: "Tool", sx: { wordBreak: "break-all" }, renderCell: (r) => r.name || "No tool" }];

const ContextCost = () => {
  const { canAnywhere } = usePermissions();
  const catalog = useAgentTypeCatalog();
  const [searchParams, setSearchParams] = useSearchParams();
  const start = matching(searchParams.get("start"), DATE) || daysAgo(7);
  const end = matching(searchParams.get("end"), DATE) || daysAgo(0);
  const type = matching(searchParams.get("type"), TYPE);
  const project = matching(searchParams.get("project"), NUMBER);
  const team = matching(searchParams.get("team"), NUMBER);
  const app = matching(searchParams.get("app"), NUMBER);
  const user = matching(searchParams.get("user"), NUMBER);
  const values = { project, team, app, user };

  const update = (patch) => {
    const params = new URLSearchParams();
    Object.entries({ start, end, type, ...values, ...patch }).forEach(([k, v]) => v && params.set(k, v));
    setSearchParams(params, { replace: true });
  };

  const selection = useMemo(
    () => ({
      start_date: start,
      end_date: end,
      ...(type && { agent_type_id: type }),
      ...(project && { project_id: project }),
      ...(team && { team_id: team }),
      ...(app && { app_id: app }),
      ...(user && { user_id: user }),
    }),
    [start, end, type, project, team, app, user],
  );
  const request = useCallback(() => load(selection), [selection]);
  const { data, error } = useLoaded(request);

  const types = useMemo(() => totalsRows(data?.types.data || NONE), [data]);
  const categories = useMemo(() => totalsRows(data?.categories.data || NONE), [data]);
  const tools = useMemo(() => totalsRows(data?.tools.data || NONE), [data]);
  // A tool with costs in several currencies has several rows.
  const toolIds = useMemo(() => [...new Set(tools.map((r) => r.id))], [tools]);
  const [allTools, setAllTools] = useState(false);
  const shownTools = allTools ? tools : tools.filter((r) => toolIds.indexOf(r.id) < FEW);
  const typeOptions = useMemo(
    () => [...new Set([...catalog.map((t) => t.id), ...types.map((r) => r.id), type])].filter(Boolean).sort(),
    [catalog, types, type],
  );

  const typeColumns = [
    {
      field: "name",
      headerName: "Agent type",
      renderCell: (r) =>
        r.id ? (
          <Button size="small" onClick={() => update({ type: r.id })}>
            {agentTypeName(r.id, catalog)}
          </Button>
        ) : (
          "Unknown"
        ),
    },
    {
      field: "calls",
      headerName: "Calls covered",
      align: "right",
      renderCell: ({ coverage: c }) => (c ? `${c.covered_calls.toLocaleString()} of ${c.calls.toLocaleString()}` : "–"),
    },
  ];
  const coverage = data && coverageText(data.types);

  let content;
  if (error) content = <Alert severity="error">{apiError(error, "Could not load the context cost.")}</Alert>;
  else if (data && !data.types.covered_calls) {
    content = (
      <Alert severity="info">
        {data.types.calls
          ? `The context ledger covers none of the ${data.types.calls.toLocaleString()} calls in this selection, so what their context was made of is not known.`
          : "There are no calls of coding agents in this selection. New calls are added within minutes, while the context ledger is on."}
      </Alert>
    );
  } else {
    content = (
      <>
        {coverage && (
          <Alert severity="info" sx={{ mb: 2 }}>
            {coverage}
          </Alert>
        )}
        <Section title="Agent types">
          <UsageTable first={typeColumns} rows={types} loading={!data} ariaLabel="Context cost by agent type" />
        </Section>
        <Section title="Categories">
          <UsageTable first={CATEGORY} rows={categories} loading={!data} ariaLabel="Context cost by category" />
        </Section>
        <Section title="Tools">
          <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
            A tool&apos;s definition, calls and results. The tools of an MCP server are one row.
          </Typography>
          <UsageTable first={TOOL} rows={shownTools} loading={!data} ariaLabel="Context cost by tool" />
          {toolIds.length > FEW && (
            <Button size="small" sx={{ mt: 1 }} onClick={() => setAllTools(!allTools)}>
              {allTools ? `Show the first ${FEW}` : `Show all ${toolIds.length}`}
            </Button>
          )}
        </Section>
        {data && <InsightsSection key={JSON.stringify(selection)} params={selection} catalog={catalog} />}
      </>
    );
  }

  return (
    <>
      <TitleBox top="64px">
        <Typography variant="headingXLarge" component="h1">
          Context cost
        </Typography>
        <DateRangePicker
          startDate={start}
          endDate={end}
          onStartDateChange={(v) => DATE.test(v) && update({ start: v })}
          onEndDateChange={(v) => DATE.test(v) && update({ end: v })}
        />
      </TitleBox>
      <ContentBox>
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
          What coding agents sent to models and got back, by UTC day. An agent sends its whole context with every call: “sent
          again” is the cost of content in the calls after the first one that had it. {ESTIMATED_TEXT}
        </Typography>
        <Stack direction="row" spacing={2} useFlexGap sx={{ mb: 2, flexWrap: "wrap" }}>
          <TextField
            select
            size="small"
            id="context-cost-type"
            label="Agent type"
            value={type}
            onChange={(e) => update({ type: e.target.value })}
            sx={{ minWidth: 180 }}
          >
            <MenuItem value="">All</MenuItem>
            {typeOptions.map((id) => (
              <MenuItem key={id} value={id}>
                {agentTypeName(id, catalog)}
              </MenuItem>
            ))}
          </TextField>
          {RESOURCES.filter((r) => canAnywhere(r.permission) || values[r.name]).map(({ name, permission, ...props }) => (
            <ResourceFilter key={name} {...props} value={values[name]} onChange={(id) => update({ [name]: id })} />
          ))}
        </Stack>
        {content}
      </ContentBox>
    </>
  );
};

export default ContextCost;
