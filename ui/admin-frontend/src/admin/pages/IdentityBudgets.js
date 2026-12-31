import React, { useCallback, useEffect, useState } from "react";
import { Link as RouterLink } from "react-router-dom";
import {
  Alert,
  Autocomplete,
  Box,
  Button,
  Chip,
  CircularProgress,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  LinearProgress,
  Link,
  MenuItem,
  Stack,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  TextField,
  Typography,
} from "@mui/material";
import AddIcon from "@mui/icons-material/Add";
import apiClient from "../utils/apiClient";
import BudgetAlertThresholds, { useBudgetAlerts } from "../components/common/BudgetAlertThresholds";
import ConfirmationDialog from "../components/common/ConfirmationDialog";
import Section from "../components/common/Section";
import { money, mixedCurrency, spendAmount, spendPercent } from "../components/agent-identities/agentFormat";
import { usePermissions } from "../context/PermissionsContext";
import { P } from "../rbac/permissions";
import {
  SCOPE_AGENT_TYPE,
  SCOPE_USER,
  identityBudgetSettingsPath,
  listIdentityBudgets,
  removeIdentityBudget,
  setIdentityBudget,
} from "../services/identityBudgetsService";
import { errorDetail } from "../services/teamBudgetsService";
import { ContentBox, PrimaryButton, TitleBox } from "../styles/sharedStyles";
import { PERIOD_OPTIONS, formatApiPeriod, periodLabel } from "../utils/budgetFormatter";

// Budgets per signed-in user (across Apps and projects) and per agent type
// (TAS-121, Enterprise), enforced by Microgateways. An agent's own budget is
// its App's: the Agents page shows it.

// What an agent type's budget does not cover, shown in its section and where
// one is created or edited.
const AGENT_TYPE_LIMITS =
  "Use it to limit signed-in and registered agents. It is not a limit on everything a tool spends. " +
  "It covers requests through hub-managed Microgateways, from agents registered with that type and from coding agents " +
  "signed in to AI Studio. A coding agent that uses a personal key, or the key of an App that is not an agent, does not " +
  "count and is not refused. Requests through Studio's own gateway do not count and are not refused either. To limit a " +
  "tool that uses a key, set the budget of its App. A personal key spends its owner's project allocation and counts towards the user's budget.";

const SCOPES = [
  {
    scope: SCOPE_USER,
    title: "Users",
    noun: "user",
    empty: "No user has a budget.",
    read: P.USERS_READ,
    write: P.USERS_WRITE,
  },
  {
    scope: SCOPE_AGENT_TYPE,
    title: "Agent types",
    noun: "agent type",
    empty: "No agent type has a budget.",
    limits: AGENT_TYPE_LIMITS,
    read: P.AGENT_TYPES_READ,
    write: P.AGENT_TYPES_WRITE,
  },
];

const START_DATE_HELP = {
  monthly: "Periods start on this day of each month; empty means the 1st.",
  weekly: "Weeks start on this date's weekday (00:00 UTC); empty means Monday.",
  daily: "Daily periods start at 00:00 UTC.",
};

const displayName = (b) => b.name || (b.scope === SCOPE_USER ? `User ${b.key}` : b.key);

const olderEdgesText = ({ some, edges }) => {
  if (some === null) return "Could not check whether every connected Microgateway enforces these budgets.";
  if (edges.length === 0) {
    return "Some connected Microgateways do not enforce these budgets: they are too old, or Community Edition builds. Ask an administrator to upgrade them.";
  }
  return `These Microgateways do not enforce these budgets, because they are too old or Community Edition builds: ${edges
    .map((e) => e.edge_id)
    .join(", ")}.`;
};

const BudgetStatus = ({ budget }) => {
  if (!budget.blocked) return <Chip size="small" variant="outlined" label="Within budget" />;
  let label = "Spent: refused";
  if (mixedCurrency(budget)) label = "Mixed currencies: refused";
  else if (budget.amount === 0) label = "Budget 0: refused";
  return <Chip size="small" color="error" label={label} />;
};

// BudgetDialog adds a budget (budget.key unset) or edits one.
const BudgetDialog = ({ budget, noun, users, taken, onClose, onChanged }) => {
  const isNew = !budget.key;
  const isUser = budget.scope === SCOPE_USER;
  const [key, setKey] = useState(budget.key || "");
  const [amount, setAmount] = useState(isNew ? "" : String(budget.amount));
  const [period, setPeriod] = useState(budget.budget_period || "monthly");
  const [startDate, setStartDate] = useState(budget.budget_start_date ? budget.budget_start_date.split("T")[0] : "");
  const alerts = useBudgetAlerts("", isNew ? "" : identityBudgetSettingsPath(budget.scope, budget.key));
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  const save = async () => {
    const id = key.trim();
    if (!id) {
      setError(`Choose ${isUser ? "a user" : "an agent type"}.`);
      return;
    }
    if (isNew && taken.has(id)) {
      setError(`This ${noun} already has a budget. Edit it instead.`);
      return;
    }
    if (amount.trim() === "" || !(Number(amount) >= 0)) {
      setError("Enter an amount of 0 or more. 0 refuses every request.");
      return;
    }
    if (alerts.applied && alerts.error) {
      setError(`Alerts: ${alerts.error}`);
      return;
    }
    setBusy(true);
    setError("");
    try {
      await setIdentityBudget(budget.scope, id, {
        amount: Number(amount),
        budget_period: period,
        budget_start_date: startDate ? new Date(startDate).toISOString() : null,
      });
      onChanged();
      const alertsError = await alerts.save();
      if (alertsError) {
        setError(`The budget is saved, but its alert thresholds are not: ${alertsError}`);
        setBusy(false);
        return;
      }
      onClose();
    } catch (err) {
      setError(errorDetail(err, "The budget could not be saved."));
      setBusy(false);
    }
  };

  return (
    <Dialog open onClose={onClose} fullWidth maxWidth="sm">
      <DialogTitle>{isNew ? `Add a budget for ${isUser ? "a user" : "an agent type"}` : `Budget of ${displayName(budget)}`}</DialogTitle>
      <DialogContent>
        <Stack spacing={2} sx={{ mt: 1 }}>
          {error && <Alert severity="error">{error}</Alert>}
          {!isUser && <Alert severity="info">{AGENT_TYPE_LIMITS}</Alert>}
          {isNew && isUser && (
            <Autocomplete
              options={users.filter((u) => !taken.has(u.id))}
              getOptionLabel={(u) => u.label}
              isOptionEqualToValue={(a, b) => a.id === b.id}
              onChange={(_, u) => setKey(u?.id || "")}
              renderInput={(params) => <TextField {...params} label="User" />}
            />
          )}
          {isNew && !isUser && (
            <TextField
              label="Agent type"
              value={key}
              onChange={(e) => setKey(e.target.value)}
              helperText="The id exactly as agents and tokens carry it, for example claude_code."
            />
          )}
          <TextField
            type="number"
            label="Amount"
            value={amount}
            onChange={(e) => setAmount(e.target.value)}
            helperText="Per period. 0 refuses every request."
            inputProps={{ min: 0, step: "0.01" }}
          />
          <TextField select label="Period" value={period} onChange={(e) => setPeriod(e.target.value)}>
            {PERIOD_OPTIONS.map((o) => (
              <MenuItem key={o.value} value={o.value}>
                {o.label}
              </MenuItem>
            ))}
          </TextField>
          <TextField
            type="date"
            label="Start date"
            value={startDate}
            onChange={(e) => setStartDate(e.target.value)}
            helperText={START_DATE_HELP[period]}
            InputLabelProps={{ shrink: true }}
          />
          <BudgetAlertThresholds alerts={alerts} testId="identity-alert-thresholds" pushed={false} />
        </Stack>
      </DialogContent>
      <DialogActions>
        <Button onClick={onClose}>Cancel</Button>
        <PrimaryButton onClick={save} disabled={busy}>
          Save
        </PrimaryButton>
      </DialogActions>
    </Dialog>
  );
};

const BudgetTable = ({ budgets, canWrite, title, empty, onEdit, onRemove }) => {
  if (budgets.length === 0) {
    return (
      <Typography variant="bodyLargeDefault" color="text.defaultSubdued">
        {empty}
      </Typography>
    );
  }
  return (
    <Table size="small" aria-label={title}>
      <TableHead>
        <TableRow>
          <TableCell>Name</TableCell>
          <TableCell>Budget</TableCell>
          <TableCell>Spend this period</TableCell>
          <TableCell>Period</TableCell>
          <TableCell>Status</TableCell>
          {canWrite && <TableCell align="right">Actions</TableCell>}
        </TableRow>
      </TableHead>
      <TableBody>
        {budgets.map((b) => (
          <TableRow key={b.key} data-testid={`identity-budget-${b.scope}-${b.key}`}>
            <TableCell>{displayName(b)}</TableCell>
            <TableCell>{`${money(b.amount, b.currency)} (${periodLabel(b.budget_period).toLowerCase()})`}</TableCell>
            <TableCell>
              {`${spendAmount(b)}${spendPercent(b)}`}
              {b.percentage !== null && b.percentage !== undefined && (
                <LinearProgress
                  variant="determinate"
                  value={Math.min(100, b.percentage)}
                  color={b.blocked ? "error" : "primary"}
                  aria-label={`Spend of ${displayName(b)}`}
                  sx={{ mt: 0.5, height: 6, borderRadius: 1 }}
                />
              )}
            </TableCell>
            <TableCell>{formatApiPeriod(b.period_start, b.period_end)}</TableCell>
            <TableCell>
              <BudgetStatus budget={b} />
            </TableCell>
            {canWrite && (
              <TableCell align="right">
                <Button size="small" onClick={() => onEdit(b)} aria-label={`Edit the budget of ${displayName(b)}`}>
                  Edit
                </Button>
                <Button size="small" color="error" onClick={() => onRemove(b)} aria-label={`Remove the budget of ${displayName(b)}`}>
                  Remove
                </Button>
              </TableCell>
            )}
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
};

const IdentityBudgets = () => {
  const { can } = usePermissions();
  const canWriteUsers = can(P.USERS_WRITE);
  const [budgets, setBudgets] = useState(null);
  const [olderEdges, setOlderEdges] = useState({ some: false, edges: [] });
  const [users, setUsers] = useState([]);
  const [editing, setEditing] = useState(null);
  const [removing, setRemoving] = useState(null);
  const [error, setError] = useState("");

  const load = useCallback(async () => {
    try {
      const res = await listIdentityBudgets();
      setBudgets(res.budgets);
      setOlderEdges(res.olderEdges);
      setError("");
    } catch (err) {
      setError(errorDetail(err, "The budgets could not be loaded."));
    }
  }, []);

  useEffect(() => {
    load();
  }, [load]);

  useEffect(() => {
    if (!canWriteUsers) return;
    apiClient
      .get("/users", { params: { all: true } })
      .then((r) =>
        setUsers(
          (r.data?.data || []).map((u) => ({
            id: String(u.id),
            label: [u.attributes?.name, u.attributes?.email && `(${u.attributes.email})`].filter(Boolean).join(" "),
          })),
        ),
      )
      .catch(() => setUsers([]));
  }, [canWriteUsers]);

  const remove = async () => {
    const b = removing;
    setRemoving(null);
    try {
      await removeIdentityBudget(b.scope, b.key);
      await load();
    } catch (err) {
      setError(errorDetail(err, "The budget could not be removed."));
    }
  };

  const ofScope = (scope) => (budgets || []).filter((b) => b.scope === scope);

  return (
    <>
      <TitleBox top="var(--studio-header-height)">
        <Typography variant="headingXLarge">User and agent type budgets</Typography>
      </TitleBox>
      <Box sx={{ p: 3 }}>
        <Typography variant="bodyLargeDefault" color="text.defaultSubdued">
          A user&apos;s budget covers the LLM requests they make signed in through a gateway, across Apps and projects.
          Microgateways enforce it. Studio&apos;s own gateway doesn&apos;t, but its spend counts. A personal key or
          a project member&apos;s key counts for that user. Other App keys name no user, so requests with them don&apos;t
          count. Studio chat is not counted and not refused. An agent&apos;s own budget is on the{" "}
          <Link component={RouterLink} to="/admin/agent-identities">
            Agent identities
          </Link>{" "}
          page.
        </Typography>
      </Box>
      <ContentBox>
        <Stack spacing={2}>
          {error && <Alert severity="error">{error}</Alert>}
          {budgets && budgets.length > 0 && olderEdges.some !== false && (
            <Alert severity="warning" data-testid="identity-budgets-older-edges">
              {olderEdgesText(olderEdges)}
            </Alert>
          )}
          {!budgets && !error && <CircularProgress size={24} />}
          {budgets &&
            SCOPES.filter((s) => can(s.read)).map(({ scope, title, noun, empty, limits, write }) => (
              <Section key={scope} title={title} description={limits}>
                <BudgetTable
                  budgets={ofScope(scope)}
                  canWrite={can(write)}
                  title={title}
                  empty={empty}
                  onEdit={setEditing}
                  onRemove={setRemoving}
                />
                {can(write) && (
                  <Button startIcon={<AddIcon />} onClick={() => setEditing({ scope })} sx={{ mt: 1 }}>
                    {`Add ${noun} budget`}
                  </Button>
                )}
              </Section>
            ))}
        </Stack>
      </ContentBox>
      {editing && (
        <BudgetDialog
          budget={editing}
          noun={SCOPES.find((s) => s.scope === editing.scope).noun}
          users={users}
          taken={new Set(ofScope(editing.scope).map((b) => b.key))}
          onClose={() => setEditing(null)}
          onChanged={load}
        />
      )}
      <ConfirmationDialog
        open={Boolean(removing)}
        title="Remove this budget?"
        message={
          removing
            ? `${displayName(removing)} is no longer limited by it. Microgateways that refuse its requests serve them again after the next budget sync.`
            : ""
        }
        buttonLabel="Remove budget"
        onConfirm={remove}
        onCancel={() => setRemoving(null)}
        iconName="triangle-exclamation"
        iconColor="background.buttonCritical"
        titleColor="text.criticalDefault"
        backgroundColor="background.surfaceCriticalDefault"
        borderColor="border.criticalDefaultSubdue"
        primaryButtonComponent="danger"
      />
    </>
  );
};

export default IdentityBudgets;
