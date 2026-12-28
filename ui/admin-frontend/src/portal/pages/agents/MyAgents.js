import React, { useEffect, useMemo, useState } from "react";
import { useNavigate } from "react-router-dom";
import {
  Alert,
  Box,
  Button,
  Chip,
  CircularProgress,
  Container,
  MenuItem,
  Pagination,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  TextField,
  Typography,
} from "@mui/material";
import {
  STATUS_OPTIONS,
  errorText,
  lastSeenText,
  listMyAgents,
  ownerText,
  spendText,
} from "../../services/myAgentsService";
import { listMyProjects } from "../../services/projectsPortalService";
import LastSeenHeading from "../../../admin/components/agent-identities/LastSeenHeading";
import { useIsEnterprise } from "../../../admin/context/EditionContext";
import RegisterAgentDialog from "./RegisterAgentDialog";

// My agents (znqr.69, TAS-132): the agents the user owns and their projects'
// agents, with last seen and, in the Enterprise Edition, spend against
// allocation. The Community Edition has no projects, so it shows no filter or
// text about them (znqr.666). Filters and paging run on the server. Not the
// Managed Agents (agent plugin) pages.

const PAGE_SIZE = 25;
const STATUS_COLORS = { active: "success", suspended: "warning", revoked: "error" };

// The agent's status, unless it awaits approval (AwaitingApprovalChip): its
// stored status is then "active" for a user's agent and "suspended" for a
// project's, and neither is what the user should read (znqr.576).
export const MyAgentStatusChip = ({ agent }) =>
  agent.awaiting_approval ? null : (
    <Chip size="small" variant="outlined" label={agent.agent_status || "unknown"} color={STATUS_COLORS[agent.agent_status] || "default"} />
  );

// Shown instead of the status while an administrator has not approved the
// agent: its calls are refused until then (znqr.70).
export const AwaitingApprovalChip = ({ agent }) =>
  agent?.awaiting_approval ? (
    <Chip size="small" color="info" label="Awaiting approval" data-testid={`my-agent-awaiting-${agent.id}`} />
  ) : null;

// An administrator suspended the agent: its owner cannot resume it.
export const AdminSuspendedChip = ({ agent }) =>
  agent?.suspended_by_admin ? (
    <Chip size="small" color="warning" label="Suspended by an administrator" data-testid={`my-agent-admin-suspended-${agent.id}`} />
  ) : null;

const Filter = ({ label, value, onChange, options }) => (
  <TextField select size="small" label={label} value={value} onChange={(e) => onChange(e.target.value)} sx={{ minWidth: 160 }}>
    <MenuItem value="">Any</MenuItem>
    {options.map(([v, text]) => (
      <MenuItem key={v} value={v}>
        {text}
      </MenuItem>
    ))}
  </TextField>
);

const MyAgents = () => {
  const navigate = useNavigate();
  const isEnterprise = useIsEnterprise();
  const [filters, setFilters] = useState({ scope: "", project_id: "", status: "", agent_type: "" });
  const [page, setPage] = useState(1);
  const [result, setResult] = useState(null);
  // The projects known so far, for the project filter.
  const [projects, setProjects] = useState({});
  // The agent type filter is typed: any type, not only those loaded so far.
  const [typeText, setTypeText] = useState("");
  const [error, setError] = useState(null);
  const [registering, setRegistering] = useState(false);
  // Bumped after a registration, to load the list again.
  const [reload, setReload] = useState(0);

  // The user's projects (Enterprise), for the project filter.
  useEffect(() => {
    if (!isEnterprise) return undefined;
    let live = true;
    listMyProjects()
      .then((mine) => {
        if (!live) return;
        setProjects((prev) => {
          const next = { ...prev };
          mine.forEach((mp) => {
            next[mp.project.id] = mp.project.attributes?.name || `Project ${mp.project.id}`;
          });
          return next;
        });
      })
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [isEnterprise]);

  useEffect(() => {
    let live = true;
    setError(null);
    listMyAgents({ ...filters, page, page_size: PAGE_SIZE })
      .then((r) => {
        if (!live) return;
        setResult(r);
        const data = r?.data || [];
        setProjects((prev) => {
          const next = { ...prev };
          data.forEach((a) => {
            if (a.project_id) next[a.project_id] = a.project_name || `Project ${a.project_id}`;
          });
          return next;
        });
      })
      .catch((e) => {
        if (!live) return;
        // The rows of the last filter or page are not this one's.
        setResult(null);
        setError(errorText(e, "Could not load your agents"));
      });
    return () => {
      live = false;
    };
  }, [filters, page, reload]);

  const setFilter = (key) => (value) => {
    setPage(1);
    setFilters((f) => ({ ...f, [key]: value }));
  };

  const projectOptions = useMemo(
    () => Object.entries(projects).sort((a, b) => a[1].localeCompare(b[1])),
    [projects]
  );
  const filtered = Object.values(filters).some(Boolean);
  const agents = result?.data || [];
  const total = result?.meta?.total || 0;
  const pages = Math.max(1, Math.ceil(total / PAGE_SIZE));

  return (
    <Container maxWidth="lg" sx={{ py: 3 }}>
      <Box sx={{ display: "flex", alignItems: "center", justifyContent: "space-between", mb: 1 }}>
        <Typography variant="h4">Agents</Typography>
        <Button variant="contained" onClick={() => setRegistering(true)} data-testid="register-agent">
          Register an agent
        </Button>
      </Box>
      <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
        {isEnterprise
          ? "The agents you own and the agents of your projects. You manage your own agents and, as a Project Lead, your project's agents; the others are shown read-only."
          : "The agents you own."}
      </Typography>
      {error && (
        <Alert severity="error" sx={{ mb: 2 }} onClose={() => setError(null)}>
          {error}
        </Alert>
      )}
      <Box sx={{ display: "flex", gap: 2, flexWrap: "wrap", mb: 2 }}>
        {isEnterprise && (
          <>
            <Filter
              label="Owner"
              value={filters.scope}
              onChange={setFilter("scope")}
              options={[
                ["own", "Mine"],
                ["project", "My projects'"],
              ]}
            />
            <Filter label="Project" value={filters.project_id} onChange={setFilter("project_id")} options={projectOptions} />
          </>
        )}
        <Filter label="Status" value={filters.status} onChange={setFilter("status")} options={STATUS_OPTIONS} />
        <TextField
          size="small"
          label="Agent type"
          value={typeText}
          onChange={(e) => setTypeText(e.target.value)}
          onBlur={() => typeText.trim() !== filters.agent_type && setFilter("agent_type")(typeText.trim())}
          onKeyDown={(e) => e.key === "Enter" && setFilter("agent_type")(typeText.trim())}
          helperText="Press Enter to apply"
        />
      </Box>
      {error ? null : !result ? (
        <Box sx={{ display: "flex", justifyContent: "center", mt: 6 }}>
          <CircularProgress />
        </Box>
      ) : agents.length === 0 ? (
        <Typography variant="body2" color="text.secondary" data-testid="my-agents-empty">
          {filtered
            ? "No agent matches these filters."
            : `You have no agents yet. Agents you own${isEnterprise ? ", and the agents of projects you are in," : ""} show here.`}
        </Typography>
      ) : (
        <>
          <Table size="small">
            <TableHead>
              <TableRow>
                <TableCell>Agent</TableCell>
                <TableCell>Owner</TableCell>
                <TableCell>Agent type</TableCell>
                <TableCell>Status</TableCell>
                {result.spend_tracked && <TableCell>Spend this period</TableCell>}
                <TableCell>
                  <LastSeenHeading />
                </TableCell>
              </TableRow>
            </TableHead>
            <TableBody>
              {agents.map((a) => (
                <TableRow
                  key={a.id}
                  hover
                  sx={{ cursor: "pointer" }}
                  data-testid={`my-agent-${a.id}`}
                  onClick={() => navigate(`/portal/agents/${a.id}`)}
                >
                  <TableCell>
                    {a.name}
                    {!a.can_manage && (
                      <Chip size="small" label="Read-only" sx={{ ml: 1 }} />
                    )}
                  </TableCell>
                  <TableCell>{ownerText(a)}</TableCell>
                  <TableCell>{a.agent_type || "None"}</TableCell>
                  <TableCell>
                    <Box sx={{ display: "flex", gap: 1, flexWrap: "wrap" }}>
                      <MyAgentStatusChip agent={a} />
                      <AwaitingApprovalChip agent={a} />
                      <AdminSuspendedChip agent={a} />
                    </Box>
                  </TableCell>
                  {result.spend_tracked && <TableCell>{spendText(a.usage)}</TableCell>}
                  <TableCell>{lastSeenText(a)}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
          {pages > 1 && (
            <Box sx={{ display: "flex", justifyContent: "center", mt: 2 }}>
              <Pagination count={pages} page={page} onChange={(_, p) => setPage(p)} />
            </Box>
          )}
        </>
      )}
      <RegisterAgentDialog
        open={registering}
        onClose={() => setRegistering(false)}
        onRegistered={() => setReload((n) => n + 1)}
      />
    </Container>
  );
};

export default MyAgents;
