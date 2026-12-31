import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Link as RouterLink, useNavigate, useSearchParams } from "react-router-dom";
import {
  Alert,
  Button,
  FormControlLabel,
  Link,
  MenuItem,
  Stack,
  Switch,
  Table,
  TableBody,
  TableContainer,
  TableHead,
  TableRow,
  TextField,
  Typography,
} from "@mui/material";
import { useDebounce } from "use-debounce";
import DataTable from "../components/common/DataTable";
import DateRangePicker from "../components/common/DateRangePicker";
import RemovedByRetention from "../components/common/RemovedByRetention";
import Section from "../components/common/Section";
import RepositoryCosts from "../components/coding-agents/RepositoryCosts";
import SessionUserCell from "../components/coding-agents/SessionUserCell";
import useAgentTypeCatalog from "../components/coding-agents/useAgentTypeCatalog";
import { agentTypeName, apiError, daysAgo, formatMoney, formatTime, usageCost, usageSum } from "../components/coding-agents/format";
import { formatTokens } from "../components/agent-tracing/sessionFilters";
import { codingSessionService } from "../services/codingSessionService";
import { ContentBox, StyledTableCell, StyledTableHeaderCell, StyledTableRow, TitleBox } from "../styles/sharedStyles";
import { P } from "../rbac/permissions";
import { usePermissions } from "../context/PermissionsContext";

// Sessions of coding agents (TAS-83), in both editions, and what each agent
// type and repository cost. The filters are in the URL, except the session id:
// it is the client's own text.

const DATE = /^\d{4}-\d{2}-\d{2}$/;
const NUMBER = /^\d+$/;
const TYPE = /^[A-Za-z0-9_.:-]{1,255}$/;
const PAGE_SIZES = [10, 25, 50];

const matching = (value, pattern) => (value && pattern.test(value) ? value : "");

export const filtersFromSearchParams = (params) => ({
  start: matching(params.get("start"), DATE) || daysAgo(7),
  end: matching(params.get("end"), DATE) || daysAgo(0),
  type: matching(params.get("type"), TYPE),
  app: matching(params.get("app"), NUMBER),
  user: matching(params.get("user"), NUMBER),
  page: Math.max(1, Number(matching(params.get("page"), NUMBER)) || 1),
  size: PAGE_SIZES.find((n) => String(n) === params.get("size")) || 25,
});

const CodingSessions = () => {
  const navigate = useNavigate();
  const { can } = usePermissions();
  const canReadLogs = can(P.PROXY_LOGS_READ);
  const [searchParams, setSearchParams] = useSearchParams();
  const filters = useMemo(() => filtersFromSearchParams(searchParams), [searchParams]);
  const [session, setSession] = useState("");
  const [sessionId] = useDebounce(session.trim(), 500);
  const catalog = useAgentTypeCatalog();
  const [list, setList] = useState({ data: [], total: 0 });
  const [usage, setUsage] = useState({ rows: [], truncated: false });
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [usageError, setUsageError] = useState("");

  const update = useCallback(
    (patch) => {
      const next = { ...filters, page: 1, ...patch };
      const params = new URLSearchParams();
      Object.entries(next).forEach(([k, v]) => v !== "" && params.set(k, String(v)));
      setSearchParams(params, { replace: true });
    },
    [filters, setSearchParams],
  );

  // Only the latest request may set state.
  const listSeq = useRef(0);
  const usageSeq = useRef(0);
  useEffect(
    () => () => {
      listSeq.current += 1;
      usageSeq.current += 1;
    },
    [],
  );

  const { start, end, type, app, user, page, size } = filters;
  useEffect(() => {
    const seq = ++listSeq.current;
    setLoading(true);
    const params = { start_date: start, end_date: end, page, page_size: size };
    if (type) params.agent_type_id = type;
    if (app) params.app_id = app;
    if (user) params.user_id = user;
    if (sessionId) params.session_id = sessionId;
    codingSessionService
      .list(params)
      .then(({ data, meta }) => {
        if (seq !== listSeq.current) return;
        setList({ data, total: meta.total_count || 0 });
        setError("");
      })
      .catch((err) => {
        if (seq !== listSeq.current) return;
        setList({ data: [], total: 0 });
        setError(apiError(err, "Could not load the sessions."));
      })
      .finally(() => {
        if (seq === listSeq.current) setLoading(false);
      });
  }, [start, end, type, app, user, sessionId, page, size]);

  useEffect(() => {
    const seq = ++usageSeq.current;
    const params = { start_date: start, end_date: end };
    if (app) params.app_id = app;
    if (Number(user)) params.user_id = user;
    codingSessionService
      .usageByAgentType(params)
      .then((res) => {
        if (seq !== usageSeq.current) return;
        setUsage(res);
        setUsageError("");
      })
      .catch((err) => {
        if (seq !== usageSeq.current) return;
        setUsage({ rows: [], truncated: false });
        setUsageError(apiError(err, "Could not load the cost by agent type."));
      });
  }, [start, end, app, user]);

  // Calls without an agent type are not a coding agent's.
  const usageRows = usage.rows.filter((r) => r.key);
  const typeOptions = useMemo(() => {
    const ids = new Set([...catalog.map((t) => t.id), ...usage.rows.map((r) => r.key).filter(Boolean)]);
    if (type) ids.add(type);
    return [...ids].sort((a, b) => agentTypeName(a, catalog).localeCompare(agentTypeName(b, catalog)));
  }, [catalog, usage, type]);

  const columns = [
    {
      field: "started_at",
      headerName: "Started",
      renderCell: (s) => (
        <Link component={RouterLink} to={`/admin/coding-sessions/${s.id}`} onClick={(e) => e.stopPropagation()}>
          {formatTime(s.started_at)}
        </Link>
      ),
    },
    { field: "last_call_at", headerName: "Last call", renderCell: (s) => formatTime(s.last_call_at) },
    {
      field: "agent_type",
      headerName: "Agent",
      renderCell: (s) => (
        <>
          {[agentTypeName(s.agent_type, catalog), s.agent_type_version].filter(Boolean).join(" ")}
          {s.parent_id && (
            <Typography variant="caption" color="text.secondary" component="div">
              Sub-agent
            </Typography>
          )}
        </>
      ),
    },
    { field: "user", headerName: "User", renderCell: (s) => <SessionUserCell session={s} /> },
    { field: "app", headerName: "App", renderCell: (s) => s.app_name || `App ${s.app_id}` },
    { field: "project", headerName: "Project", renderCell: (s) => s.project_name || (s.project_id ? `Project ${s.project_id}` : "–") },
    { field: "turns", headerName: "Turns", align: "right", renderCell: (s) => s.turns ?? "–" },
    { field: "calls", headerName: "Calls", align: "right", renderCell: (s) => formatTokens(usageSum(s.usage, "calls")) },
    { field: "tokens", headerName: "Tokens", align: "right", renderCell: (s) => formatTokens(usageSum(s.usage, "total_tokens")) },
    { field: "cost", headerName: "Cost", align: "right", renderCell: (s) => usageCost(s.usage) },
  ];

  return (
    <>
      <TitleBox top="64px">
        <Typography variant="headingXLarge" component="h1">
          Coding sessions
        </Typography>
        <DateRangePicker
          startDate={start}
          endDate={end}
          onStartDateChange={(v) => DATE.test(v) && update({ start: v })}
          onEndDateChange={(v) => DATE.test(v) && update({ end: v })}
        />
      </TitleBox>
      <ContentBox>
        <Section title="Cost by agent type">
          {usageError && <Alert severity="error">{usageError}</Alert>}
          {!usageError && usageRows.length === 0 && (
            <Typography variant="body2" color="text.secondary">
              No calls of a known agent type in this period.
            </Typography>
          )}
          {usageRows.length > 0 && (
            <TableContainer>
              <Table size="small" aria-label="Cost by agent type">
                <TableHead>
                  <TableRow>
                    <StyledTableHeaderCell>Agent type</StyledTableHeaderCell>
                    <StyledTableHeaderCell align="right">Calls</StyledTableHeaderCell>
                    <StyledTableHeaderCell align="right">Tokens</StyledTableHeaderCell>
                    <StyledTableHeaderCell align="right">Cost</StyledTableHeaderCell>
                  </TableRow>
                </TableHead>
                <TableBody>
                  {usageRows.map((r) => (
                    <StyledTableRow key={`${r.key}|${r.currency}`}>
                      <StyledTableCell>
                        <Button size="small" onClick={() => update({ type: r.key })}>
                          {agentTypeName(r.key, catalog)}
                        </Button>
                      </StyledTableCell>
                      <StyledTableCell align="right">{formatTokens(r.requests)}</StyledTableCell>
                      <StyledTableCell align="right">{formatTokens(r.total_tokens)}</StyledTableCell>
                      <StyledTableCell align="right">{formatMoney(r.cost, r.currency)}</StyledTableCell>
                    </StyledTableRow>
                  ))}
                </TableBody>
              </Table>
            </TableContainer>
          )}
          {usage.truncated && (
            <Alert severity="info" sx={{ mt: 1 }}>
              Only the most expensive agent types are shown.
            </Alert>
          )}
        </Section>
        <RepositoryCosts start={start} end={end} />
        <Section title="Sessions">
          <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
            Sessions that started in the period. A session's figures include the sub-agent sessions it started, which are
            also listed. Every client that sends a session ID is here; its agent is unknown when it is not a known coding
            agent.
          </Typography>
          <Stack direction="row" spacing={2} useFlexGap sx={{ mb: 2, flexWrap: "wrap", alignItems: "center" }}>
            <TextField select size="small" label="Agent type" value={type} onChange={(e) => update({ type: e.target.value })} sx={{ minWidth: 180 }}>
              <MenuItem value="">All</MenuItem>
              {typeOptions.map((id) => (
                <MenuItem key={id} value={id}>
                  {agentTypeName(id, catalog)}
                </MenuItem>
              ))}
            </TextField>
            {canReadLogs && (
              <TextField
                size="small"
                label="Session ID"
                value={session}
                onChange={(e) => {
                  setSession(e.target.value);
                  if (page !== 1) update({});
                }}
              />
            )}
            <FormControlLabel
              control={<Switch checked={user === "0"} onChange={(e) => update({ user: e.target.checked ? "0" : "" })} />}
              label="Unknown user only"
            />
            {(app || Number(user) > 0) && (
              <Button size="small" onClick={() => update({ app: "", user: "" })}>
                Show every App and user
              </Button>
            )}
          </Stack>
          <RemovedByRetention datasets={["llm_chat_records"]} from={start} sx={{ mb: 2 }}>
            They are missing from the figures of the sessions they belong to.
          </RemovedByRetention>
          {error && (
            <Alert severity="error" sx={{ mb: 2 }}>
              {error}
            </Alert>
          )}
          <DataTable
            ariaLabel="Coding sessions"
            columns={columns}
            data={list.data}
            loading={loading}
            emptyMessage="No sessions in this period"
            onRowClick={(s) => navigate(`/admin/coding-sessions/${s.id}`)}
            pagination={{
              page,
              pageSize: size,
              totalPages: Math.ceil(list.total / size),
              onPageChange: (_, p) => update({ page: p }),
              onPageSizeChange: (e) => update({ size: e.target.value }),
            }}
          />
        </Section>
      </ContentBox>
    </>
  );
};

export default CodingSessions;
