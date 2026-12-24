import React, { useCallback, useEffect, useState } from "react";
import { Link as RouterLink, useNavigate, useParams } from "react-router-dom";
import {
  Alert,
  Box,
  Chip,
  CircularProgress,
  FormControlLabel,
  Link,
  Stack,
  Switch,
  Table,
  TableBody,
  TableContainer,
  TableHead,
  TableRow,
  Typography,
} from "@mui/material";
import ConfirmationDialog from "../components/common/ConfirmationDialog";
import Section from "../components/common/Section";
import { leverText, reasonText } from "../components/what-if/levers";
import { agentTypeName, apiError, formatMoney, formatTime } from "../components/coding-agents/format";
import useAgentTypeCatalog from "../components/coding-agents/useAgentTypeCatalog";
import { formatTokens } from "../components/agent-tracing/sessionFilters";
import { whatIfService } from "../services/whatIfService";
import { ContentBox, DangerButton, StyledTableCell, StyledTableHeaderCell, StyledTableRow, TitleBox } from "../styles/sharedStyles";
import { FULL_ADMIN } from "../rbac/permissions";
import { usePermissions } from "../context/PermissionsContext";
import NotFound from "./NotFound";

const POLL = 2000;

const FIGURES = [
  ["Cost", (f, currency) => formatMoney(f.cost, currency)],
  ["Calls", (f) => formatTokens(f.calls)],
  ["Uncached input tokens", (f) => formatTokens(f.uncached_tokens)],
  ["Cache read tokens", (f) => formatTokens(f.cache_read_tokens)],
  ["Cache write tokens", (f) => formatTokens(f.cache_write_tokens)],
  ["Output tokens", (f) => formatTokens(f.output_tokens)],
];

const coverageText = (f) => `Estimated from ${formatTokens(f.covered_calls)} of ${formatTokens(f.calls)} calls.`;

const LeftOut = ({ figures }) =>
  (figures?.left_out || []).map((l) => (
    <Typography key={`${l.session_id}-${l.reason}`} variant="body2" color="text.secondary">
      Not included:{" "}
      {l.session_id ? (
        <Link component={RouterLink} to={`/admin/coding-sessions/${l.session_id}`}>
          session {l.session_id}
        </Link>
      ) : (
        "some calls"
      )}
      {l.calls > 0 && ` (${formatTokens(l.calls)} calls)`}. {reasonText(l.reason)}
    </Typography>
  ));

const change = (lever) => {
  const { cost } = lever.baseline;
  if (!cost) return "";
  const percent = ((lever.projected.cost - cost) / cost) * 100;
  return `${percent > 0 ? "+" : ""}${percent.toFixed(1)}%`;
};

const LeverResult = ({ lever, currency }) => {
  const title = leverText(lever);
  if (!lever.projected) {
    return (
      <Section title={title}>
        <Alert severity="info">Not calculated. {reasonText(lever.skipped)}</Alert>
      </Section>
    );
  }
  const perDay = lever.id === "budget";
  return (
    <Section title={title}>
      {lever.quality_unknown && (
        <Alert severity="warning" sx={{ mb: 2 }}>
          This compares costs only. Whether the answers of the other model would do is not known.
        </Alert>
      )}
      <TableContainer>
        <Table size="small" aria-label={title}>
          <TableHead>
            <TableRow>
              <StyledTableHeaderCell />
              <StyledTableHeaderCell align="right">As recorded</StyledTableHeaderCell>
              <StyledTableHeaderCell align="right">With the change (estimate)</StyledTableHeaderCell>
            </TableRow>
          </TableHead>
          <TableBody>
            {FIGURES.map(([label, text]) => (
              <StyledTableRow key={label}>
                <StyledTableCell>{label}</StyledTableCell>
                <StyledTableCell align="right">{text(lever.baseline, currency)}</StyledTableCell>
                <StyledTableCell align="right">
                  {text(lever.projected, currency)}
                  {label === "Cost" && change(lever) && ` (${change(lever)})`}
                </StyledTableCell>
              </StyledTableRow>
            ))}
          </TableBody>
        </Table>
      </TableContainer>
      <Typography variant="body2" color="text.secondary" sx={{ mt: 1 }}>
        {coverageText(lever.baseline)}
        {lever.id === "unused_mcp_tools" && (lever.level === "ledger" ? " Single tools." : " Whole MCP servers, not single tools.")}
      </Typography>
      <LeftOut figures={lever.baseline} />
      {lever.items.length > 0 && (
        <TableContainer sx={{ mt: 2 }}>
          <Table size="small" aria-label={`${title}: details`}>
            <TableHead>
              <TableRow>
                <StyledTableHeaderCell>{perDay ? "Budget reached on" : "Tool or server"}</StyledTableHeaderCell>
                {!perDay && <StyledTableHeaderCell align="right">Tokens saved</StyledTableHeaderCell>}
                <StyledTableHeaderCell align="right">{perDay ? "Spent over it" : "Cost saved"}</StyledTableHeaderCell>
              </TableRow>
            </TableHead>
            <TableBody>
              {lever.items.map((i) => (
                <StyledTableRow key={i.name}>
                  <StyledTableCell>{i.name || "Unknown"}</StyledTableCell>
                  {!perDay && <StyledTableCell align="right">{formatTokens(i.tokens)}</StyledTableCell>}
                  <StyledTableCell align="right">{formatMoney(i.cost, currency)}</StyledTableCell>
                </StyledTableRow>
              ))}
            </TableBody>
          </Table>
        </TableContainer>
      )}
      {lever.item_count > lever.items.length && (
        <Typography variant="body2" color="text.secondary">
          The first {lever.items.length} of {lever.item_count}.
        </Typography>
      )}
      {lever.id === "unused_mcp_tools" && lever.items.length === 0 && (
        <Typography variant="body2" color="text.secondary">
          All were used.
        </Typography>
      )}
    </Section>
  );
};

// One what-if run (TAS-106). It is read again until it is calculated.
const WhatIfRun = () => {
  const { id } = useParams();
  const navigate = useNavigate();
  const { can } = usePermissions();
  const catalog = useAgentTypeCatalog();
  const [run, setRun] = useState(null);
  const [notFound, setNotFound] = useState(false);
  const [error, setError] = useState("");
  const [deleting, setDeleting] = useState(false);

  useEffect(() => {
    let current = true;
    let timer;
    let running = false;
    setRun(null);
    setNotFound(false);
    setError("");
    const read = async () => {
      try {
        const got = await whatIfService.get(id);
        if (!current) return;
        setRun(got);
        setError("");
        running = got.status === "running";
        if (running) timer = setTimeout(read, POLL);
      } catch (err) {
        if (!current) return;
        const status = err?.response?.status;
        if ([400, 404].includes(status)) {
          setNotFound(true);
          return;
        }
        setError(apiError(err, "Could not load the calculation."));
        // One failed request does not end the wait.
        if (running && ![401, 403].includes(status)) timer = setTimeout(read, POLL);
      }
    };
    read();
    return () => {
      current = false;
      clearTimeout(timer);
    };
  }, [id]);

  const share = useCallback(
    async (shared) => {
      try {
        const got = await whatIfService.update(id, { shared });
        setRun((old) => ({ ...old, shared: got.shared }));
        setError("");
      } catch (err) {
        setError(apiError(err, "Could not change the calculation."));
      }
    },
    [id],
  );
  const remove = async () => {
    setDeleting(false);
    try {
      await whatIfService.remove(id);
      navigate("/admin/what-if");
    } catch (err) {
      setError(apiError(err, "Could not delete the calculation."));
    }
  };

  if (notFound) return <NotFound />;
  const scope =
    run &&
    (run.start_date
      ? [
          `${run.start_date} to ${run.end_date}`,
          run.agent_type_id ? agentTypeName(run.agent_type_id, catalog) : "all agent types",
          run.project_id === null ? "all projects" : run.project_id === 0 ? "no project" : run.project_name || `project ${run.project_id}`,
        ].join(", ")
      : null);

  return (
    <>
      <TitleBox top="64px">
        <Typography variant="headingXLarge" component="h1">
          {run?.name || "What-if"}
        </Typography>
        <Stack direction="row" spacing={2} alignItems="center">
          <Link component={RouterLink} to="/admin/what-if">
            Back to what-if
          </Link>
          {run && (run.own || can(FULL_ADMIN)) && <DangerButton onClick={() => setDeleting(true)}>Delete</DangerButton>}
        </Stack>
      </TitleBox>
      <ContentBox>
        {error && (
          <Alert severity="error" sx={{ mb: 2 }}>
            {error}
          </Alert>
        )}
        {!run && !error && <CircularProgress aria-label="Loading" />}
        {run && (
          <>
            <Section title="Scope">
              <Typography variant="body2" component="div">
                {scope || (
                  <Stack direction="row" spacing={1} useFlexGap sx={{ flexWrap: "wrap" }}>
                    {run.session_ids.map((s) => (
                      <Chip key={s} size="small" clickable component={RouterLink} to={`/admin/coding-sessions/${s}`} label={`Session ${s}`} />
                    ))}
                  </Stack>
                )}
              </Typography>
              <Typography variant="body2" color="text.secondary" sx={{ mt: 1 }}>
                Made by {run.own ? "you" : run.created_by_name || `user ${run.created_by}`} on {formatTime(run.created_at)}.
              </Typography>
              {run.own && (
                <FormControlLabel
                  control={<Switch checked={run.shared} onChange={(e) => share(e.target.checked)} />}
                  label="Shared with everybody who can see the analytics"
                />
              )}
              {run.baseline && (
                <Box sx={{ mt: 1 }}>
                  <Typography variant="body2">
                    Recorded: {formatMoney(run.baseline.cost, run.currency)}. {coverageText(run.baseline)}
                  </Typography>
                  <LeftOut figures={run.baseline} />
                </Box>
              )}
            </Section>
            {run.status === "running" && (
              <Stack direction="row" spacing={2} alignItems="center">
                <CircularProgress size={24} aria-label="Calculating" />
                <Typography variant="body2">This can take some minutes. You can leave the page.</Typography>
              </Stack>
            )}
            {run.status === "failed" && <Alert severity="error">{run.error || "The calculation failed."}</Alert>}
            {run.status === "done" && (
              <>
                <Alert severity="info" sx={{ mb: 2 }}>
                  All figures are estimates, only of the covered calls. Each change is calculated on its own: the savings do not
                  add up.
                </Alert>
                {run.levers.map((l, i) => (
                  <LeverResult key={`${l.id}-${i}`} lever={l} currency={run.currency} />
                ))}
              </>
            )}
          </>
        )}
      </ContentBox>
      <ConfirmationDialog
        open={deleting}
        title="Delete calculation"
        message={`Delete "${run?.name}"? Those it is shared with lose it too.`}
        buttonLabel="Delete calculation"
        onConfirm={remove}
        onCancel={() => setDeleting(false)}
        iconName="hexagon-exclamation"
        iconColor="background.buttonCritical"
        titleColor="text.criticalDefault"
        backgroundColor="background.surfaceCriticalDefault"
        borderColor="border.criticalDefaultSubdue"
        primaryButtonComponent="danger"
      />
    </>
  );
};

export default WhatIfRun;
