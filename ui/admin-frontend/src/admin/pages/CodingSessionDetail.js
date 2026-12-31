import React, { useCallback, useEffect, useRef, useState } from "react";
import { Link as RouterLink, useParams, useSearchParams } from "react-router-dom";
import { Alert, Box, CircularProgress, Grid, Link, Tab, Tabs, Typography } from "@mui/material";
import DataTable from "../components/common/DataTable";
import RemovedByRetention from "../components/common/RemovedByRetention";
import Section from "../components/common/Section";
import CallBreakdownDialog from "../components/coding-agents/CallBreakdownDialog";
import SessionBreakdown from "../components/coding-agents/SessionBreakdown";
import SessionInsights from "../components/coding-agents/SessionInsights";
import SessionScreeningHits from "../components/coding-agents/SessionScreeningHits";
import SessionToolCalls from "../components/coding-agents/SessionToolCalls";
import SessionTraces from "../components/coding-agents/SessionTraces";
import SessionUserCell from "../components/coding-agents/SessionUserCell";
import useAgentTypeCatalog from "../components/coding-agents/useAgentTypeCatalog";
import {
  SOURCE_LABELS,
  TYPE_MISMATCH_LABELS,
  VERSION_FLAG_LABELS,
  agentTypeName,
  apiError,
  formatMoney,
  formatTime,
  usageCost,
  usageSum,
} from "../components/coding-agents/format";
import { governanceFacts } from "../components/coding-agents/governanceFacts";
import { callReason, tracePath } from "../components/coding-agents/traceLinks";
import { formatDuration, formatTokens } from "../components/agent-tracing/sessionFilters";
import { codingSessionService } from "../services/codingSessionService";
import { ContentBox, TitleBox } from "../styles/sharedStyles";
import { P } from "../rbac/permissions";
import { useIsEnterprise } from "../context/EditionContext";
import { usePermissions } from "../context/PermissionsContext";
import { requestLogPath } from "../utils/requestLogLink";
import NotFound from "./NotFound";

// One coding session (TAS-83): its totals, and its calls in order. A call's
// content is in the App's proxy logs, for those who may read them. Enterprise
// also has what the context cost and the tool calls, from the context ledger;
// they are read when their tab is opened.

const CLASS_LABELS = { main: "Main", subagent: "Sub-agent", compaction: "Compaction", auxiliary: "Auxiliary" };

const Fact = ({ label, children }) => (
  <Grid item xs={6} md={3}>
    <Typography variant="caption" color="text.secondary" component="div">
      {label}
    </Typography>
    <Typography variant="body2" component="div" sx={{ wordBreak: "break-word" }}>
      {children}
    </Typography>
  </Grid>
);

const TABS = { calls: "Calls", context: "Context cost", tools: "Tool calls", hits: "Screening hits", insights: "Insights" };

const CodingSessionDetail = () => {
  const { id } = useParams();
  const { can, canAnywhere = can } = usePermissions();
  // The log is a dialog on the App's page, which a role in a Workspace opens too.
  const canOpenLogs = can(P.PROXY_LOGS_READ) && canAnywhere(P.APPS_READ);
  const isEnterprise = useIsEnterprise();
  const canOpenTraces = isEnterprise && can(P.TRACES_READ);
  const [chosenTab, setTab] = useState("calls");
  const tab = isEnterprise ? chosenTab : "calls";
  const tabs = Object.entries(TABS).filter(([value]) => value !== "hits" || can(P.COMPLIANCE_READ));
  // ?call=<id> opens a call, so that insights can link to it.
  const [searchParams, setSearchParams] = useSearchParams();
  const callParam = searchParams.get("call");
  const openCallId = isEnterprise && /^\d+$/.test(callParam || "") ? Number(callParam) : null;
  const catalog = useAgentTypeCatalog();
  const [session, setSession] = useState(null);
  const [notFound, setNotFound] = useState(false);
  const [error, setError] = useState("");
  const [calls, setCalls] = useState({ data: [], total: 0 });
  const [callsError, setCallsError] = useState("");
  const [loading, setLoading] = useState(true);
  const [paging, setPaging] = useState({ id, page: 1, size: 25 });
  // Another session starts at its first page.
  const page = paging.id === id ? paging.page : 1;
  const { size } = paging;

  useEffect(() => {
    let current = true;
    setSession(null);
    setCalls({ data: [], total: 0 });
    setCallsError("");
    setNotFound(false);
    setError("");
    codingSessionService
      .get(id)
      .then((s) => current && setSession(s))
      .catch((err) => {
        if (!current) return;
        if (err?.response?.status === 404 || err?.response?.status === 400) setNotFound(true);
        else setError(apiError(err, "Could not load the session."));
      });
    return () => {
      current = false;
    };
  }, [id]);

  const seq = useRef(0);
  const loadCalls = useCallback(() => {
    const mine = ++seq.current;
    setLoading(true);
    codingSessionService
      .calls(id, { page, page_size: size })
      .then(({ data, meta }) => {
        if (mine !== seq.current) return;
        setCalls({ data, total: meta.total_count || 0 });
        setCallsError("");
      })
      .catch((err) => {
        if (mine !== seq.current) return;
        setCalls({ data: [], total: 0 });
        setCallsError(apiError(err, "Could not load the calls."));
      })
      .finally(() => {
        if (mine === seq.current) setLoading(false);
      });
  }, [id, page, size]);
  useEffect(() => {
    loadCalls();
    return () => {
      seq.current += 1;
    };
  }, [loadCalls]);

  if (notFound) return <NotFound />;
  if (error) {
    return (
      <ContentBox>
        <Alert severity="error">{error}</Alert>
      </ContentBox>
    );
  }
  if (!session) {
    return (
      <Box sx={{ display: "flex", justifyContent: "center", mt: 4 }}>
        <CircularProgress aria-label="Loading" />
      </Box>
    );
  }

  const usage = session.usage;
  const columns = [
    { field: "time", headerName: "Time", renderCell: (c) => formatTime(c.time) },
    {
      field: "model",
      headerName: "Model",
      renderCell: (c) => (
        <>
          {c.model}
          <Typography variant="caption" color="text.secondary" component="div">
            {c.vendor}
          </Typography>
        </>
      ),
    },
    {
      field: "agent",
      headerName: "Agent",
      renderCell: (c) => (
        <>
          {[agentTypeName(c.agent_type, catalog), c.agent_type_version].filter(Boolean).join(" ")}
          <Typography variant="caption" color="text.secondary" component="div">
            {[
              SOURCE_LABELS[c.agent_type_source],
              VERSION_FLAG_LABELS[c.agent_version_flag],
              TYPE_MISMATCH_LABELS[c.agent_type_mismatch],
            ]
              .filter(Boolean)
              .join(" · ")}
          </Typography>
        </>
      ),
    },
    {
      field: "request_class",
      headerName: "Kind",
      renderCell: (c) => (
        <>
          {CLASS_LABELS[c.request_class] || "–"}
          {c.coding_session_id !== session.id && (
            <Link component={RouterLink} to={`/admin/coding-sessions/${c.coding_session_id}`} variant="caption" display="block">
              Own session
            </Link>
          )}
        </>
      ),
    },
    { field: "turn_id", headerName: "Turn", sx: { wordBreak: "break-all" }, renderCell: (c) => c.turn_id || "–" },
    { field: "tool_calls", headerName: "Tool calls", align: "right", renderCell: (c) => c.tool_calls },
    { field: "total_tokens", headerName: "Tokens", align: "right", renderCell: (c) => formatTokens(c.total_tokens) },
    {
      field: "cost",
      headerName: "Cost",
      align: "right",
      renderCell: (c) => {
        const cost = formatMoney(c.cost, c.currency);
        if (!isEnterprise) return cost;
        return (
          <Link component="button" type="button" title="Show the context cost of this call" onClick={() => setSearchParams({ call: c.id })}>
            {cost}
          </Link>
        );
      },
    },
    { field: "duration_ms", headerName: "Duration", align: "right", renderCell: (c) => (c.duration_ms > 0 ? formatDuration(c.duration_ms) : "–") },
  ];
  if (canOpenLogs) {
    columns.push({
      field: "log",
      headerName: "Log",
      renderCell: (c) =>
        c.request_id ? (
          <Link component={RouterLink} to={requestLogPath(session.app_id, c.request_id, c.time)}>
            View log
          </Link>
        ) : (
          "–"
        ),
    });
  }

  // The calls say nothing about traces while tracing is off.
  if (canOpenTraces && calls.data.some((c) => c.trace_span_id || c.trace_missing_reason)) {
    columns.push({
      field: "trace",
      headerName: "Trace",
      renderCell: (c) =>
        c.trace_span_id ? (
          <Link component={RouterLink} to={tracePath(c.trace_session_id, c.trace_span_id)}>
            Open trace
          </Link>
        ) : (
          callReason(c.trace_missing_reason).label
        ),
    });
  }
  const traceNotes = canOpenTraces
    ? [...new Set(calls.data.filter((c) => c.trace_missing_reason).map((c) => callReason(c.trace_missing_reason).text))]
    : [];

  return (
    <>
      <TitleBox top="64px">
        <Typography variant="headingXLarge" component="h1">
          Coding session
        </Typography>
        <Box sx={{ display: "flex", gap: 2 }}>
          {isEnterprise && (
            <Link component={RouterLink} to={`/admin/what-if?sessions=${session.id}`}>
              What-if
            </Link>
          )}
          <Link component={RouterLink} to="/admin/coding-sessions">
            Back to coding sessions
          </Link>
        </Box>
      </TitleBox>
      <ContentBox>
        <RemovedByRetention datasets={["llm_chat_records"]} from={session.started_at} sx={{ mb: 2 }}>
          This session began before that, so its calls and totals can be incomplete.
        </RemovedByRetention>
        <Section title="Overview">
          <Grid container spacing={2}>
            {governanceFacts(session, catalog).map(([label, content]) => (
              <Fact key={label} label={label}>
                {content}
              </Fact>
            ))}
            <Fact label="User">
              <SessionUserCell session={session} />
            </Fact>
            <Fact label="App">{session.app_name || `App ${session.app_id}`}</Fact>
            <Fact label="Project">{session.project_name || (session.project_id ? `Project ${session.project_id}` : "–")}</Fact>
            <Fact label="First call">{formatTime(session.started_at)}</Fact>
            <Fact label="Last call">{formatTime(session.last_call_at)}</Fact>
            {/* The client's own id is only there with proxy-logs:read. */}
            {session.session_id ? (
              <Fact label="Session ID">{session.session_id}</Fact>
            ) : (
              <Fact label="Session number">{session.id}</Fact>
            )}
            {session.parent_id && (
              <Fact label="Started by">
                <Link component={RouterLink} to={`/admin/coding-sessions/${session.parent_id}`}>
                  Parent session
                </Link>
              </Fact>
            )}
            {canOpenTraces && (
              <Fact label="Agent trace">
                <SessionTraces key={id} id={id} />
              </Fact>
            )}
          </Grid>
        </Section>
        <Section title="Totals">
          <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
            With the sub-agent sessions it started. Turns are its own.
          </Typography>
          <Grid container spacing={2}>
            <Fact label="Cost">{usageCost(usage)}</Fact>
            <Fact label="Turns">{session.turns ?? "–"}</Fact>
            <Fact label="Calls">{formatTokens(usageSum(usage, "calls"))}</Fact>
            <Fact label="Tokens">{formatTokens(usageSum(usage, "total_tokens"))}</Fact>
            <Fact label="Prompt tokens">{formatTokens(usageSum(usage, "prompt_tokens"))}</Fact>
            <Fact label="Response tokens">{formatTokens(usageSum(usage, "response_tokens"))}</Fact>
            <Fact label="Cache read tokens">{formatTokens(usageSum(usage, "cache_read_tokens"))}</Fact>
            <Fact label="Cache write tokens">{formatTokens(usageSum(usage, "cache_write_tokens"))}</Fact>
          </Grid>
        </Section>
        <Section title={isEnterprise ? undefined : "Calls"}>
          {isEnterprise && (
            <Tabs value={tab} onChange={(_, value) => setTab(value)} aria-label="Session views" sx={{ mb: 2 }}>
              {tabs.map(([value, label]) => (
                <Tab key={value} value={value} label={label} id={`session-tab-${value}`} aria-controls="session-panel" />
              ))}
            </Tabs>
          )}
          <Box {...(isEnterprise && { role: "tabpanel", id: "session-panel", "aria-labelledby": `session-tab-${tab}` })}>
            {tab === "context" && <SessionBreakdown key={id} id={id} />}
            {tab === "tools" && <SessionToolCalls key={id} id={id} />}
            {tab === "hits" && <SessionScreeningHits key={id} id={id} />}
            {tab === "insights" && <SessionInsights key={id} id={id} />}
            {tab === "calls" && (
              <>
                {callsError && (
                  <Alert severity="error" sx={{ mb: 2 }}>
                    {callsError}
                  </Alert>
                )}
                {traceNotes.map((text) => (
                  <Typography key={text} variant="body2" color="text.secondary" sx={{ mb: 1 }}>
                    {text}
                  </Typography>
                ))}
                <DataTable
                  ariaLabel="Calls"
                  columns={columns}
                  data={calls.data}
                  loading={loading}
                  emptyMessage="No calls are stored for this session"
                  pagination={{
                    page,
                    pageSize: size,
                    totalPages: Math.ceil(calls.total / size),
                    onPageChange: (_, p) => setPaging({ id, page: p, size }),
                    onPageSizeChange: (e) => setPaging({ id, page: 1, size: e.target.value }),
                  }}
                />
              </>
            )}
          </Box>
        </Section>
      </ContentBox>
      {openCallId && (
        <CallBreakdownDialog
          key={openCallId}
          sessionId={id}
          call={calls.data.find((c) => c.id === openCallId) || { id: openCallId }}
          onClose={() => setSearchParams({}, { replace: true })}
        />
      )}
    </>
  );
};

export default CodingSessionDetail;
