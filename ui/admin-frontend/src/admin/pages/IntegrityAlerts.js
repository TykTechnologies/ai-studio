import React, { useCallback, useEffect, useState } from "react";
import { Link as RouterLink, useSearchParams } from "react-router-dom";
import { Alert, Button, Checkbox, Chip, FormControlLabel, Link, MenuItem, Stack, Switch, Tab, Tabs, TextField, Typography } from "@mui/material";
import DataTable from "../components/common/DataTable";
import EnterpriseFeatureBadge from "../components/common/EnterpriseFeatureBadge";
import { useLoaded } from "../components/agent-policies/useAgentPolicies";
import useAgentTypeCatalog from "../components/coding-agents/useAgentTypeCatalog";
import { agentTypeName, apiError, formatTime } from "../components/coding-agents/format";
import { Details, Reasons, Subject, useIntegrityActions } from "../components/integrity/integrityParts";
import { KINDS, sessionCount, subjectName, userName } from "../components/integrity/integrityText";
import { useEdition } from "../context/EditionContext";
import { usePermissions } from "../context/PermissionsContext";
import { integrityService } from "../services/integrityService";
import { ContentBox, TitleBox } from "../styles/sharedStyles";
import { P } from "../rbac/permissions";

const TABS = { alerts: "Alerts", tool_definition: "Tool definitions", instruction_file: "Instruction files", settings: "Settings" };
const ALERT_STATUSES = { open: "Open", approved: "Approved", all: "All" };
const VERSION_STATUSES = { all: "All", pending: "Not approved", approved: "Approved" };
const TEXTS = { server: "MCP server", name: "Tool or file", namespace: "Namespace" };

const Title = () => (
  <TitleBox top="64px">
    <Typography variant="headingXLarge" component="h1">
      Integrity alerts
    </Typography>
  </TitleBox>
);

const Failure = ({ error, fallback, reload }) => (
  <Alert
    severity="error"
    sx={{ mb: 2 }}
    action={
      <Button color="inherit" size="small" onClick={reload}>
        Reload
      </Button>
    }
  >
    {apiError(error, fallback)}
  </Alert>
);

const FilterSelect = ({ label, value, options, onChange }) => (
  <TextField select size="small" label={label} value={value} onChange={(e) => onChange(e.target.value)} sx={{ minWidth: 170 }}>
    {/* A filter from a link can have a value that is not on the list. */}
    {!options.some(([id]) => id === value) && <MenuItem value={value}>{value}</MenuItem>}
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
    <TextField size="small" label={label} value={text} onChange={(e) => setText(e.target.value)} onBlur={apply} onKeyDown={(e) => e.key === "Enter" && apply()} />
  );
};

/** The filters and page of a list, which are in the address. */
const useListQuery = () => {
  const [params, setParams] = useSearchParams();
  const get = (key) => params.get(key) || "";
  const set = (patch) => {
    const next = new URLSearchParams(params);
    Object.entries({ page: "", ...patch }).forEach(([k, v]) => (v ? next.set(k, v) : next.delete(k)));
    setParams(next, { replace: true });
  };
  const page = Math.max(1, Number.parseInt(get("page"), 10) || 1);
  const size = [10, 25, 50].includes(Number(get("page_size"))) ? Number(get("page_size")) : 25;
  return { get, set, page, size };
};

const pagination = ({ page, size, set }, total) => ({
  page,
  pageSize: size,
  totalPages: Math.max(1, Math.ceil(total / size)),
  onPageChange: (_, p) => set({ page: String(p) }),
  onPageSizeChange: (e) => set({ page_size: String(e.target.value) }),
});

const Filters = ({ query, texts, agents, children }) => (
  <Stack direction="row" spacing={2} useFlexGap sx={{ mb: 2, flexWrap: "wrap", alignItems: "center" }}>
    {children}
    {agents && (
      <FilterSelect label="Agent type" value={query.get("agent_type") || "all"} options={[["all", "All"], ...agents.map((t) => [t.id, t.name])]} onChange={(v) => query.set({ agent_type: v === "all" ? "" : v })} />
    )}
    {texts.map((key) => (
      <FilterText key={key} label={TEXTS[key]} value={query.get(key)} onChange={(v) => query.set({ [key]: v })} />
    ))}
  </Stack>
);

const paramsOf = (query, keys) => Object.fromEntries(keys.map((k) => [k, query.get(k)]).filter(([, v]) => v));

// Apps with so many changes that not each one has an alert.
const Limits = ({ canWrite }) => {
  const { data, error, reload } = useLoaded(integrityService.limits);
  const [failed, setFailed] = useState("");
  const close = (limit) => {
    setFailed("");
    integrityService.closeLimit(limit).then(reload, (err) => setFailed(apiError(err, "Could not close the alert.")));
  };
  return (
    <>
      {error && <Failure error={error} fallback="Could not load the alerts of Apps with too many changes." reload={reload} />}
      {failed && (
        <Alert severity="error" sx={{ mb: 2 }}>
          {failed}
        </Alert>
      )}
      {(data || []).map((limit) => (
        <Alert
          key={`${limit.kind} ${limit.app_id} ${limit.namespace}`}
          severity="warning"
          sx={{ mb: 2 }}
          action={
            canWrite && (
              <Button color="inherit" size="small" onClick={() => close(limit)}>
                Close
              </Button>
            )
          }
        >
          {limit.message} Raised {formatTime(limit.raised_at)}.
        </Alert>
      ))}
    </>
  );
};

const AlertList = ({ canWrite }) => {
  const catalog = useAgentTypeCatalog();
  const query = useListQuery();
  const { page, size } = query;
  const status = Object.hasOwn(ALERT_STATUSES, query.get("status")) ? query.get("status") : "open";
  const unwatched = query.get("include_unwatched") === "true";
  const request = JSON.stringify({
    page,
    page_size: size,
    ...(status !== "all" && { status }),
    ...(unwatched && { include_unwatched: true }),
    ...paramsOf(query, ["kind", "agent_type", "namespace", "server", "name"]),
  });
  const fetch = useCallback(() => integrityService.alerts(JSON.parse(request)), [request]);
  const { data, error, reload } = useLoaded(fetch);
  const { approve, dialog, error: failed } = useIntegrityActions(reload);

  const columns = [
    {
      field: "name",
      headerName: "Tool or file",
      renderCell: (a) => (
        <Subject of={a}>
          <Link component={RouterLink} to={`/admin/integrity-alerts/${a.id}`}>
            {subjectName(a)}
          </Link>
          <Details>{KINDS[a.kind]}</Details>
        </Subject>
      ),
    },
    { field: "flags", headerName: "Reason", renderCell: (a) => <Reasons of={a} /> },
    { field: "agent_types", headerName: "Agent", renderCell: (a) => a.agent_types.map((t) => agentTypeName(t, catalog)).join(", ") || "–" },
    { field: "namespace", headerName: "Namespace" },
    { field: "sessions", headerName: "Sessions", renderCell: sessionCount },
    { field: "last_seen_at", headerName: "Last seen", renderCell: (a) => formatTime(a.last_seen_at) },
    {
      field: "status",
      headerName: "Status",
      renderCell: (a) => (
        <>
          <Chip size="small" color={a.status === "open" ? "warning" : "success"} label={a.status === "open" ? "Open" : "Approved"} />
          {a.closed_at && (
            <Details>
              {formatTime(a.closed_at)}
              {a.closed_by && `, by ${userName(a.closed_by)}`}
            </Details>
          )}
        </>
      ),
    },
  ];

  return (
    <>
      <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
        Tool definitions that changed since they were approved, and tool definitions and instruction files that hide
        text from people. A new tool waits for approval without an alert: it is on the Tool definitions tab.
      </Typography>
      <Limits canWrite={canWrite} />
      <Filters query={query} agents={catalog} texts={["server", "name", "namespace"]}>
        <FilterSelect label="Status" value={status} options={Object.entries(ALERT_STATUSES)} onChange={(v) => query.set({ status: v })} />
        <FilterSelect label="Kind" value={query.get("kind") || "all"} options={[["all", "All"], ...Object.entries(KINDS)]} onChange={(v) => query.set({ kind: v === "all" ? "" : v })} />
        <FormControlLabel
          control={<Checkbox size="small" checked={unwatched} onChange={(e) => query.set({ include_unwatched: e.target.checked ? "true" : "" })} />}
          label="Tools that are not watched"
        />
      </Filters>
      {failed && (
        <Alert severity="error" sx={{ mb: 2 }}>
          {failed}
        </Alert>
      )}
      {error && <Failure error={error} fallback="Could not load the alerts." reload={reload} />}
      {(data || !error) && (
        <DataTable
          ariaLabel="Integrity alerts"
          columns={columns}
          data={data?.rows || []}
          loading={!data}
          emptyMessage={status === "open" ? "No open alerts" : "No alerts"}
          getRowLabel={subjectName}
          actions={canWrite ? [{ key: "approve", label: "Approve", disabled: (a) => a?.status !== "open", onClick: (a) => approve(a, () => integrityService.approveAlert(a)) }] : undefined}
          pagination={pagination(query, data?.total || 0)}
        />
      )}
      {dialog}
    </>
  );
};

const VersionList = ({ kind, canWrite }) => {
  const catalog = useAgentTypeCatalog();
  const query = useListQuery();
  const { page, size } = query;
  const tools = kind === "tool_definition";
  const status = Object.hasOwn(VERSION_STATUSES, query.get("status")) ? query.get("status") : "all";
  const request = JSON.stringify({
    page,
    page_size: size,
    ...(status !== "all" && { status }),
    ...paramsOf(query, tools ? ["agent_type", "namespace", "server", "name"] : ["namespace", "name"]),
  });
  const fetch = useCallback(() => integrityService.versions(kind, JSON.parse(request)), [kind, request]);
  const { data, error, reload } = useLoaded(fetch);
  const { approve, watch, dialog, error: failed } = useIntegrityActions(reload);

  const columns = [
    { field: "name", headerName: tools ? "Tool" : "File", renderCell: (v) => <Subject of={v} /> },
    ...(tools
      ? [
          {
            field: "agent_type",
            headerName: "Agent",
            renderCell: (v) => (
              <>
                {agentTypeName(v.agent_type, catalog)}
                {v.other_agent_types?.length > 0 && (
                  <Details>
                    Another definition of this tool is approved for {v.other_agent_types.map((t) => agentTypeName(t, catalog)).join(", ")}. An
                    agent names itself, so compare them before you approve.
                  </Details>
                )}
              </>
            ),
          },
        ]
      : []),
    { field: "namespace", headerName: "Namespace" },
    { field: "flags", headerName: "Found in it", renderCell: (v) => <Reasons of={v} /> },
    { field: "first_seen_at", headerName: "First seen", renderCell: (v) => formatTime(v.first_seen_at) },
    { field: "last_seen_at", headerName: "Last seen", renderCell: (v) => formatTime(v.last_seen_at) },
    {
      field: "status",
      headerName: "Status",
      renderCell: (v) => (
        <>
          <Chip size="small" color={v.status === "approved" ? "success" : "default"} label={v.status === "approved" ? "Approved" : "Not approved"} />
          {v.approved_at && (
            <Details>
              {formatTime(v.approved_at)}
              {v.approved_by && `, by ${userName(v.approved_by)}`}
            </Details>
          )}
        </>
      ),
    },
  ];
  const actions = [
    { key: "approve", label: "Approve", disabled: (v) => v?.status === "approved", onClick: (v) => approve(v, () => integrityService.approveVersion(kind, v)) },
    { key: "watch", label: (v) => (v?.watch?.watched ? "Stop watching" : "Watch"), hidden: (v) => !v.watch, onClick: (v) => watch(v, v.id, !v.watch.watched) },
  ];

  return (
    <>
      <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
        {tools
          ? "Every version of a tool's definition that a coding agent was given. Once a version is approved, another one opens an alert."
          : "Every version of an instruction file, such as CLAUDE.md, that a coding agent was given. Its folder is not recorded, so files of different projects can have the same name."}
      </Typography>
      <Filters query={query} agents={tools && catalog} texts={tools ? ["server", "name", "namespace"] : ["name", "namespace"]}>
        <FilterSelect label="Status" value={status} options={Object.entries(VERSION_STATUSES)} onChange={(v) => query.set({ status: v })} />
      </Filters>
      {failed && (
        <Alert severity="error" sx={{ mb: 2 }}>
          {failed}
        </Alert>
      )}
      {error && <Failure error={error} fallback="Could not load the versions." reload={reload} />}
      {(data || !error) && (
        <DataTable
          ariaLabel={TABS[kind]}
          columns={columns}
          data={data?.rows || []}
          loading={!data}
          emptyMessage="No versions"
          getRowLabel={subjectName}
          actions={canWrite ? actions : undefined}
          pagination={pagination(query, data?.total || 0)}
        />
      )}
      {dialog}
    </>
  );
};

const Settings = () => {
  const { isFullAdmin } = usePermissions();
  const { data, error, reload } = useLoaded(integrityService.settings);
  const [failed, setFailed] = useState("");
  const [saving, setSaving] = useState(false);
  if (error) return <Failure error={error} fallback="Could not load the settings." reload={reload} />;
  const save = async (on) => {
    setSaving(true);
    setFailed("");
    try {
      await integrityService.saveSettings({ require_approved_files: on });
      await reload();
    } catch (err) {
      setFailed(apiError(err, "Could not save the setting."));
    }
    setSaving(false);
  };
  return (
    <>
      {failed && (
        <Alert severity="error" sx={{ mb: 2 }}>
          {failed}
        </Alert>
      )}
      <FormControlLabel
        control={<Switch checked={!!data?.require_approved_files} disabled={!data || saving || !isFullAdmin} onChange={(e) => save(e.target.checked)} />}
        label="Alert for every instruction file that is not approved"
      />
      <Typography variant="body2" color="text.secondary">
        While this is on, each version of an instruction file that nobody approved opens an alert when an agent is given
        it. That includes the files of every project and every edit, so approve the versions you know first. Files that
        hide text open an alert in any case.
        {!isFullAdmin && " Only full administrators can change it."}
      </Typography>
    </>
  );
};

const LedgerOff = () => {
  const { data } = useLoaded(integrityService.settings);
  if (!data || data.ledger_enabled) return null;
  return (
    <Alert severity="info" sx={{ mb: 2 }}>
      The context ledger is off, so tool definitions and instruction files are not checked.
    </Alert>
  );
};

const IntegrityPage = () => {
  const [params, setParams] = useSearchParams();
  const canWrite = usePermissions().can(P.AGENT_INTEGRITY_WRITE);
  const tab = Object.hasOwn(TABS, params.get("tab")) ? params.get("tab") : "alerts";
  return (
    <>
      <Title />
      <ContentBox>
        <Typography variant="bodyMediumDefault" component="p" sx={{ mb: 2 }}>
          An alert blocks nothing: the agent already has the text when you see it. Alerts need the context ledger, which is off by default. Only calls through an Enterprise Microgateway that is connected to AI Studio are checked.
        </Typography>
        <LedgerOff />
        <Tabs value={tab} onChange={(_, t) => setParams(t === "alerts" ? {} : { tab: t })} sx={{ mb: 2 }} aria-label="Integrity">
          {Object.entries(TABS).map(([id, name]) => (
            <Tab key={id} value={id} label={name} />
          ))}
        </Tabs>
        {tab === "alerts" && <AlertList canWrite={canWrite} />}
        {(tab === "tool_definition" || tab === "instruction_file") && <VersionList key={tab} kind={tab} canWrite={canWrite} />}
        {tab === "settings" && <Settings />}
      </ContentBox>
    </>
  );
};

// Changed and suspicious tool definitions and instruction files of coding agents
// (TAS-111, Enterprise). The Community Edition shows the upgrade panel without
// asking the API.
const IntegrityAlerts = () => {
  const { isEnterprise } = useEdition();
  if (isEnterprise) return <IntegrityPage />;
  return (
    <>
      <Title />
      <ContentBox>
        <EnterpriseFeatureBadge
          feature="Integrity alerts"
          description="Get an alert when a tool definition of a coding agent changes after you approved it, or when a tool or instruction file hides text."
        />
      </ContentBox>
    </>
  );
};

export default IntegrityAlerts;
