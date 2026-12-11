import React, { useCallback, useEffect, useRef, useState } from "react";
import { Link as RouterLink } from "react-router-dom";
import {
  Alert,
  Box,
  Button,
  CircularProgress,
  Dialog,
  DialogActions,
  DialogContent,
  DialogContentText,
  DialogTitle,
  Divider,
  Drawer,
  IconButton,
  Link,
  Stack,
  Typography,
} from "@mui/material";
import CloseIcon from "@mui/icons-material/Close";
import { spendAnomalyService } from "../../services/spendAnomalyService";
import apiClient from "../../utils/apiClient";
import { useIsEnterprise } from "../../context/EditionContext";
import Can from "../rbac/Can";
import { P } from "../../rbac/permissions";
import AnomalyChart, { formatHour } from "./AnomalyChart";
import ContributorsList from "./ContributorsList";
import ActionDialog from "./ActionDialog";
import { SeverityChip, StatusChip } from "./SpendAnomalyChips";
import {
  RESOLVE_REASON_LABELS,
  SCOPE_LABELS,
  TYPE_LABELS,
  formatAmount,
  formatDeviation,
  formatScope,
  isOpen,
  label,
} from "./format";

// The admin detail drawer of one anomaly (TAS-66): its numbers, the hourly
// chart with a table alternative, the top contributors and driver, the
// parent scopes it explains, the budget at evaluation, links to the scope's
// analytics and request logs, and the actions.

// The admin page of a scope, where its budget is edited; Teams keep theirs
// on the Team's page.
export const scopePath = (scopeType, scopeId) =>
  ({
    app: `/admin/apps/${scopeId}`,
    llm: `/admin/llms/${scopeId}`,
    team: `/admin/groups/${scopeId}`,
  })[scopeType];

// The window's UTC hour, or its UTC day for a daily anomaly.
export const formatWindow = (a) =>
  a.granularity === "day" ? `${formatHour(a.window_start).slice(0, 10)} (UTC day)` : formatHour(a.window_start);

const budgetEditorPath = (scopeType, scopeId) =>
  ({
    app: `/admin/apps/edit/${scopeId}`,
    llm: `/admin/llms/edit/${scopeId}`,
    team: `/admin/groups/${scopeId}`,
  })[scopeType];

const Fact = ({ name, children }) => (
  <Box sx={{ minWidth: 140 }}>
    <Typography variant="caption" color="text.secondary" component="div">
      {name}
    </Typography>
    <Typography variant="body2" component="div">
      {children}
    </Typography>
  </Box>
);

// Shown when the API left out contributors from other Workspaces (contributors_redacted):
// the reader has no global read of Apps, so app, user and agent dimensions are hidden.
export const CONTRIBUTORS_REDACTED_NOTE =
  "Some contributors are hidden because they belong to Workspaces you can't see.";

const SectionTitle = ({ children }) => (
  <Typography variant="subtitle1" component="h3" sx={{ fontWeight: 600, mt: 3, mb: 1 }}>
    {children}
  </Typography>
);

const BudgetBlock = ({ anomaly: a, enterprise }) => {
  const editor = budgetEditorPath(a.scope_type, a.scope_id);
  const budget = a.budget;
  let text = "No budget is set for this scope.";
  if (budget?.has_budget && typeof budget.limit === "number") {
    const limit = formatAmount("cost", a.currency, budget.limit);
    text =
      typeof budget.pct_used === "number"
        ? `${Math.round(budget.pct_used)}% of the ${limit} budget was used when the anomaly was evaluated.`
        : `The budget is ${limit}.`;
  }
  return (
    <Box>
      <Typography variant="body2">{text}</Typography>
      {editor && (
        <Typography variant="body2" sx={{ mt: 1 }}>
          <Link component={RouterLink} to={editor}>
            {enterprise ? "Edit the budget" : "Open the budget settings"}
          </Link>
          {!enterprise && " (budget enforcement is an Enterprise feature)."}
        </Typography>
      )}
    </Box>
  );
};

const AnomalyDrawer = ({ id, onClose, onChanged }) => {
  const enterprise = useIsEnterprise();
  const [anomaly, setAnomaly] = useState(null);
  const [state, setState] = useState("loading"); // loading | ready | not_found | error
  const [action, setAction] = useState("");
  const [suspendOpen, setSuspendOpen] = useState(false);
  const [suspending, setSuspending] = useState(false);
  const [notice, setNotice] = useState(null);

  // Only the latest request may set state: a slower response for the
  // anomaly the drawer showed before, or one arriving after unmount, is dropped.
  const loadSeq = useRef(0);
  useEffect(() => () => {
    loadSeq.current += 1;
  }, []);

  // quiet keeps the drawer (and an open action dialog with its error) on
  // screen while the anomaly reloads.
  const load = useCallback(async ({ quiet = false } = {}) => {
    const seq = ++loadSeq.current;
    const latest = () => seq === loadSeq.current;
    if (!quiet) setState("loading");
    try {
      const got = await spendAnomalyService.get(id);
      if (!latest()) return;
      setAnomaly(got);
      setState("ready");
    } catch (err) {
      if (!latest()) return;
      setState(err.response?.status === 404 ? "not_found" : "error");
    }
  }, [id]);

  useEffect(() => {
    setNotice(null);
    if (id) load();
  }, [id, load]);

  const act = async (reason) => {
    try {
      const updated = await spendAnomalyService.act(id, action, reason);
      setAnomaly((prev) => ({ ...prev, attributes: updated.attributes }));
      setAction("");
      onChanged?.();
    } catch (err) {
      // A 409 means someone else (or detection) changed the status: show
      // the current one behind the dialog.
      if (err.response?.status === 409) load({ quiet: true });
      throw err;
    }
  };

  const suspendApp = async () => {
    setSuspending(true);
    try {
      await apiClient.post(`/apps/${anomaly.attributes.scope_id}/deactivate`);
      setNotice({ severity: "success", text: "The App is suspended: its requests are refused until it is activated again." });
    } catch (err) {
      setNotice({ severity: "error", text: err.response?.data?.errors?.[0]?.detail || "Could not suspend the App." });
    } finally {
      setSuspending(false);
      setSuspendOpen(false);
    }
  };

  const a = anomaly?.attributes;
  const amount = (v) => formatAmount(a.metric, a.currency, v);
  const links = anomaly?.links || {};
  const open = state === "ready" && isOpen(a);

  return (
    <Drawer
      anchor="right"
      open={Boolean(id)}
      onClose={onClose}
      // The top nav sits above drawers; start below it so the title and Close show.
      PaperProps={{
        role: "dialog",
        "aria-labelledby": "spend-anomaly-drawer-title",
        "data-testid": "spend-anomaly-drawer",
        sx: {
          width: { xs: "100%", md: 720 },
          p: 3,
          top: "var(--studio-header-height)",
          height: "calc(100% - var(--studio-header-height))",
        },
      }}
    >
      <Box sx={{ display: "flex", justifyContent: "space-between", alignItems: "flex-start", gap: 2 }}>
        <Typography id="spend-anomaly-drawer-title" variant="h5" component="h2">
          {state === "ready" ? formatScope(a) : `Anomaly ${id}`}
        </Typography>
        <IconButton onClick={onClose} aria-label="Close">
          <CloseIcon />
        </IconButton>
      </Box>

      {state === "loading" && (
        <Box sx={{ display: "flex", justifyContent: "center", mt: 4 }}>
          <CircularProgress aria-label="Loading" />
        </Box>
      )}
      {(state === "not_found" || state === "error") && (
        <Alert severity={state === "not_found" ? "warning" : "error"} sx={{ mt: 2 }}>
          {state === "not_found" ? "Anomaly not found." : "Could not load the anomaly."}
        </Alert>
      )}

      {state === "ready" && (
        <>
          {notice && (
            <Alert severity={notice.severity} sx={{ mt: 2 }} onClose={() => setNotice(null)}>
              {notice.text}
            </Alert>
          )}
          <Can permission={P.SPEND_ANOMALIES_WRITE}>
            {open && (
              <Stack direction="row" spacing={1} sx={{ mt: 2, flexWrap: "wrap" }} useFlexGap>
                {a.status === "open" && (
                  <Button variant="contained" onClick={() => setAction("acknowledge")}>
                    Acknowledge
                  </Button>
                )}
                <Button variant="outlined" onClick={() => setAction("resolve")}>
                  Resolve
                </Button>
                <Button variant="outlined" onClick={() => setAction("expected")}>
                  Mark expected
                </Button>
              </Stack>
            )}
          </Can>

          <Box sx={{ display: "flex", flexWrap: "wrap", gap: 3, mt: 3 }}>
            <Fact name="Status">
              <StatusChip status={a.status} />
              {a.status === "resolved" && a.resolve_reason ? ` ${label(RESOLVE_REASON_LABELS, a.resolve_reason)}` : ""}
            </Fact>
            <Fact name="Severity">
              <SeverityChip severity={a.severity} />
            </Fact>
            <Fact name="Type">{label(TYPE_LABELS, a.type)}</Fact>
            <Fact name="Window">{formatWindow(a)}</Fact>
            <Fact name="Actual">{amount(a.actual)}</Fact>
            {typeof a.projected === "number" && <Fact name="Projected day total">{amount(a.projected)}</Fact>}
            <Fact name="Expected">{amount(a.expected)}</Fact>
            <Fact name="Upper bound">{amount(a.band_upper)}</Fact>
            <Fact name="Deviation">{formatDeviation(a)}</Fact>
            <Fact name="Confidence">{a.confidence === "low" ? "Low (short history)" : "Normal"}</Fact>
            {a.unpriced && <Fact name="Pricing">Some requests had no model price</Fact>}
          </Box>
          {a.action_reason && (
            <Typography variant="body2" color="text.secondary" sx={{ mt: 2 }}>
              Last note: {a.action_reason}
            </Typography>
          )}

          <SectionTitle>Hourly values</SectionTitle>
          <AnomalyChart
            series={anomaly.series || []}
            metric={a.metric}
            currency={a.currency}
            windowStart={a.window_start}
            windowEnd={a.window_end}
            granularity={a.granularity}
          />

          <SectionTitle>Top contributors</SectionTitle>
          {a.contributors_redacted && (
            <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
              {CONTRIBUTORS_REDACTED_NOTE}
            </Typography>
          )}
          {/* All contributors hidden: the list's "not computed" text would be wrong, so the note stands alone. */}
          {!(a.contributors_redacted && !a.contributors?.length) && (
            <ContributorsList contributors={a.contributors} metric={a.metric} currency={a.currency} driver={a.driver} />
          )}

          {a.related_scopes?.length > 0 && (
            <>
              <SectionTitle>Also explains</SectionTitle>
              <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
                These scopes were also unusual in this window, because of this anomaly; they did not get anomalies of
                their own.
              </Typography>
              <Box component="ul" sx={{ m: 0, pl: 3 }}>
                {a.related_scopes.map((s) => {
                  const path = scopePath(s.type, s.id);
                  const text = s.type === "org" ? label(SCOPE_LABELS, s.type) : `${label(SCOPE_LABELS, s.type)}: ${s.name || `#${s.id}`}`;
                  return (
                    <li key={`${s.type}-${s.id}`}>
                      <Typography variant="body2">
                        {path ? (
                          <Link component={RouterLink} to={path}>
                            {text}
                          </Link>
                        ) : (
                          text
                        )}
                      </Typography>
                    </li>
                  );
                })}
              </Box>
            </>
          )}

          {a.metric === "cost" && a.scope_type !== "org" && (
            <>
              <SectionTitle>Budget</SectionTitle>
              <BudgetBlock anomaly={a} enterprise={enterprise} />
            </>
          )}

          <Divider sx={{ my: 3 }} />
          <Stack direction="row" spacing={2} sx={{ flexWrap: "wrap" }} useFlexGap>
            {links.analytics && (
              <Link component={RouterLink} to={links.analytics}>
                Open analytics for this window
              </Link>
            )}
            {links.request_logs && (
              <Link component={RouterLink} to={links.request_logs}>
                Open request logs for this window
              </Link>
            )}
            {scopePath(a.scope_type, a.scope_id) && (
              <Link component={RouterLink} to={scopePath(a.scope_type, a.scope_id)}>
                Open the {label(SCOPE_LABELS, a.scope_type)}
              </Link>
            )}
          </Stack>
          {a.scope_type === "app" && (
            <Can permission={P.APPS_PUBLISH} anywhere>
              <Box sx={{ mt: 3 }}>
                <Button color="error" variant="outlined" onClick={() => setSuspendOpen(true)}>
                  Suspend App
                </Button>
              </Box>
            </Can>
          )}

          <ActionDialog action={action} onClose={() => setAction("")} onConfirm={act} />

          <Dialog open={suspendOpen} onClose={() => !suspending && setSuspendOpen(false)} aria-labelledby="suspend-app-title">
            <DialogTitle id="suspend-app-title">Suspend {a.scope_name || "this App"}?</DialogTitle>
            <DialogContent>
              <DialogContentText>
                The App's requests are refused until it is activated again on its page. The anomaly stays as it is.
              </DialogContentText>
            </DialogContent>
            <DialogActions>
              <Button onClick={() => setSuspendOpen(false)} disabled={suspending}>
                Cancel
              </Button>
              <Button color="error" variant="contained" onClick={suspendApp} disabled={suspending}>
                Suspend App
              </Button>
            </DialogActions>
          </Dialog>
        </>
      )}
    </Drawer>
  );
};

export default AnomalyDrawer;
