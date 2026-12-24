import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Link as RouterLink, useSearchParams } from "react-router-dom";
import {
  Alert,
  Box,
  Button,
  Chip,
  CircularProgress,
  Link,
  MenuItem,
  Stack,
  Tab,
  Table,
  TableBody,
  TableCell,
  TableContainer,
  TableHead,
  TablePagination,
  TableRow,
  Tabs,
  TextField,
  Typography,
} from "@mui/material";
import { spendAnomalyService } from "../services/spendAnomalyService";
import useSystemFeatures from "../hooks/useSystemFeatures";
import { useIsEnterprise } from "../context/EditionContext";
import { ContentBox, StyledPaper, TitleBox } from "../styles/sharedStyles";
import AnomalyDrawer, { formatWindow } from "../components/spend-anomalies/AnomalyDrawer";
import ContributorFilters from "../components/spend-anomalies/ContributorFilters";
import MutesTab from "../components/spend-anomalies/MutesTab";
import SettingsTab from "../components/spend-anomalies/SettingsTab";
import { SeverityChip, StatusChip } from "../components/spend-anomalies/SpendAnomalyChips";
import {
  PAGE_SIZE,
  SEVERITIES,
  STATUSES,
  TABS,
  TYPES,
  filtersFromSearchParams,
  filtersToSearchParams,
  hasListFilters,
  toListParams,
} from "../components/spend-anomalies/anomalyFilters";
import { scopeTypesFor } from "../components/spend-anomalies/ScopePicker";
import {
  SCOPE_LABELS,
  SEVERITY_LABELS,
  STATUS_LABELS,
  TYPE_LABELS,
  formatAmount,
  formatDeviation,
  formatScope,
  label,
} from "../components/spend-anomalies/format";

// Spend anomalies (TAS-66, S3-c): the admin list with its filters in the
// URL, the detail drawer, and the Mutes and Settings tabs. Hidden from the
// menu while SPEND_ANOMALIES_ENABLED is off (api/nav.go); a bookmark then
// shows that detection is not enabled. Team scopes exist only with
// Enterprise Teams; the Community Edition has no Team filter (AC8).

const TAB_LABELS = { anomalies: "Anomalies", mutes: "Mutes", settings: "Settings" };

const SORTS = [
  { value: "-opened_at", label: "Newest first" },
  { value: "opened_at", label: "Oldest first" },
  { value: "-updated_at", label: "Recently updated" },
  { value: "-window_start", label: "Latest window" },
  { value: "-excess", label: "Largest excess" },
];

const FilterSelect = ({ name, value, onChange, options, labels }) => (
  <TextField select size="small" label={name} value={value} onChange={(e) => onChange(e.target.value)} sx={{ minWidth: 150 }}>
    <MenuItem value="">All</MenuItem>
    {options.map((o) => (
      <MenuItem key={o} value={o}>
        {label(labels, o)}
      </MenuItem>
    ))}
  </TextField>
);

const Centered = () => (
  <Box sx={{ display: "flex", justifyContent: "center", mt: 4 }}>
    <CircularProgress aria-label="Loading" />
  </Box>
);

const SpendAnomalies = () => {
  const { features, loading: featuresLoading } = useSystemFeatures();
  const isEnterprise = useIsEnterprise();
  const enabled = Boolean(features?.feature_spend_anomalies);
  const teamScope = isEnterprise && Boolean(features?.feature_groups);
  const [searchParams, setSearchParams] = useSearchParams();
  const filters = useMemo(() => filtersFromSearchParams(searchParams, { teamScope }), [searchParams, teamScope]);

  const [settings, setSettings] = useState(null);
  const [settingsError, setSettingsError] = useState("");
  const [rows, setRows] = useState([]);
  const [total, setTotal] = useState(0);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  // Tabs and the drawer are history entries (Back closes the drawer);
  // filter edits replace the current one.
  const update = useCallback(
    (patch) =>
      setSearchParams(filtersToSearchParams({ ...filters, ...patch }), { replace: !("tab" in patch || "anomaly" in patch) }),
    [filters, setSearchParams],
  );
  // A filter change goes back to the first page.
  const filter = (patch) => update({ ...patch, page: 1 });

  const listKey = filtersToSearchParams({ ...filters, anomaly: "", tab: "anomalies" }).toString();

  // Only the latest request may set state: a slower response for earlier
  // filters, or one arriving after unmount, is dropped.
  const listSeq = useRef(0);
  useEffect(() => () => {
    listSeq.current += 1;
  }, []);

  const load = useCallback(async () => {
    const seq = ++listSeq.current;
    const latest = () => seq === listSeq.current;
    setLoading(true);
    setError("");
    try {
      const { data, meta } = await spendAnomalyService.list(toListParams(filters));
      if (!latest()) return;
      setRows(data);
      setTotal(meta.total_count || 0);
    } catch (err) {
      if (!latest()) return;
      setRows([]);
      setTotal(0);
      setError(err.response?.data?.errors?.[0]?.detail || "Could not load spend anomalies.");
    } finally {
      if (latest()) setLoading(false);
    }
    // listKey holds every filter the list depends on.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [listKey]);

  useEffect(() => {
    if (enabled && filters.tab === "anomalies") load();
  }, [enabled, filters.tab, load]);

  const loadSettings = useCallback(async () => {
    setSettingsError("");
    try {
      setSettings(await spendAnomalyService.getSettings());
    } catch (err) {
      setSettings(null);
      setSettingsError(err.response?.data?.errors?.[0]?.detail || "Could not load the settings.");
    }
  }, []);

  useEffect(() => {
    if (enabled) loadSettings();
  }, [enabled, loadSettings]);

  if (featuresLoading) return <Centered />;

  const s = settings?.attributes;

  return (
    <StyledPaper>
      <TitleBox>
        <Typography variant="headingXLarge" component="h1">
          Spend anomalies
        </Typography>
      </TitleBox>
      <ContentBox>
        {!enabled ? (
          <Alert severity="info">
            Spend anomaly detection is not enabled. Set SPEND_ANOMALIES_ENABLED=true on AI Studio to turn it on.
          </Alert>
        ) : (
          <>
            <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
              Unusual spend of Apps, LLMs{teamScope ? ", teams" : ""} and the organization, against each one's own usual
              pattern.
              {isEnterprise && features?.feature_webhooks && (
                <>
                  {" "}
                  To send alerts to other tools, subscribe a{" "}
                  <Link component={RouterLink} to="/admin/webhooks">
                    webhook
                  </Link>{" "}
                  to the cost.anomaly events.
                </>
              )}
            </Typography>
            {s && !s.enabled && (
              <Alert severity="warning" sx={{ mb: 2 }}>
                Detection is switched off in the settings; no new anomalies are raised.
              </Alert>
            )}
            {s?.enabled && s.warming_up && (
              <Alert severity="info" sx={{ mb: 2 }}>
                Warming up: spend history is still being collected, so baselines are short and anomalies are marked low
                confidence for now.
              </Alert>
            )}
            <Tabs
              value={filters.tab}
              onChange={(_, tab) => update({ tab, anomaly: "" })}
              aria-label="Spend anomaly sections"
              sx={{ mb: 2, borderBottom: 1, borderColor: "divider" }}
            >
              {TABS.map((t) => (
                <Tab key={t} value={t} label={TAB_LABELS[t]} />
              ))}
            </Tabs>

            {filters.tab === "mutes" && <MutesTab teamScope={teamScope} />}
            {filters.tab === "settings" &&
              (settings ? (
                <SettingsTab settings={settings} onSaved={setSettings} />
              ) : settingsError ? (
                <Alert
                  severity="error"
                  action={
                    <Button color="inherit" size="small" onClick={loadSettings}>
                      Retry
                    </Button>
                  }
                >
                  {settingsError}
                </Alert>
              ) : (
                <Centered />
              ))}
            {filters.tab === "anomalies" && (
              <>
                <Stack direction="row" spacing={2} useFlexGap sx={{ mb: 2, flexWrap: "wrap", alignItems: "center" }}>
                  <FilterSelect name="Status" value={filters.status} onChange={(status) => filter({ status })} options={STATUSES} labels={STATUS_LABELS} />
                  <FilterSelect name="Severity" value={filters.severity} onChange={(severity) => filter({ severity })} options={SEVERITIES} labels={SEVERITY_LABELS} />
                  <FilterSelect name="Type" value={filters.type} onChange={(type) => filter({ type })} options={TYPES} labels={TYPE_LABELS} />
                  <FilterSelect
                    name="Scope"
                    value={filters.scopeType}
                    onChange={(scopeType) => filter({ scopeType, scopeId: "" })}
                    options={scopeTypesFor(teamScope)}
                    labels={SCOPE_LABELS}
                  />
                  <ContributorFilters filters={filters} onChange={filter} />
                  <TextField
                    size="small"
                    type="date"
                    label="From (UTC)"
                    value={filters.from}
                    onChange={(e) => filter({ from: e.target.value })}
                    InputLabelProps={{ shrink: true }}
                  />
                  <TextField
                    size="small"
                    type="date"
                    label="To (UTC)"
                    value={filters.to}
                    onChange={(e) => filter({ to: e.target.value })}
                    InputLabelProps={{ shrink: true }}
                  />
                  <TextField select size="small" label="Sort" value={filters.sort} onChange={(e) => filter({ sort: e.target.value })} sx={{ minWidth: 170 }}>
                    {SORTS.map((o) => (
                      <MenuItem key={o.value} value={o.value}>
                        {o.label}
                      </MenuItem>
                    ))}
                  </TextField>
                  {filters.scopeId && (
                    <Chip
                      label={`${label(SCOPE_LABELS, filters.scopeType)} #${filters.scopeId}`}
                      onDelete={() => filter({ scopeId: "" })}
                    />
                  )}
                  {hasListFilters(filters) && (
                    <Button
                      onClick={() =>
                        filter({ status: "", severity: "", type: "", scopeType: "", scopeId: "", projectId: "", agentTypeId: "", from: "", to: "" })
                      }
                    >
                      Clear filters
                    </Button>
                  )}
                </Stack>
                {error && (
                  <Alert severity="error" sx={{ mb: 2 }}>
                    {error}
                  </Alert>
                )}
                {loading ? (
                  <Centered />
                ) : rows.length === 0 && !error ? (
                  <Box sx={{ textAlign: "center", mt: 4 }}>
                    <Typography variant="h6" component="p" color="text.secondary" gutterBottom>
                      {hasListFilters(filters) ? "No anomalies match these filters" : "No spend anomalies"}
                    </Typography>
                    <Typography variant="body2" color="text.secondary">
                      {hasListFilters(filters)
                        ? "Change or clear the filters to see more."
                        : "Anomalies appear here when spend departs from its usual pattern."}
                    </Typography>
                  </Box>
                ) : (
                  <TableContainer>
                    <Table size="small" aria-label="Spend anomalies">
                      <TableHead>
                        <TableRow>
                          <TableCell>Scope</TableCell>
                          <TableCell>Type</TableCell>
                          <TableCell>Window</TableCell>
                          <TableCell align="right">Actual</TableCell>
                          <TableCell align="right">Expected</TableCell>
                          <TableCell align="right">Deviation</TableCell>
                          <TableCell>Severity</TableCell>
                          <TableCell>Status</TableCell>
                        </TableRow>
                      </TableHead>
                      <TableBody>
                        {rows.map(({ id, attributes: a }) => (
                          <TableRow
                            key={id}
                            hover
                            tabIndex={0}
                            selected={filters.anomaly === id}
                            sx={{ cursor: "pointer" }}
                            aria-label={`${formatScope(a)}, ${label(TYPE_LABELS, a.type)}, ${label(STATUS_LABELS, a.status)}`}
                            onClick={() => update({ anomaly: id })}
                            onKeyDown={(e) => {
                              if (e.key === "Enter" || e.key === " ") {
                                e.preventDefault();
                                update({ anomaly: id });
                              }
                            }}
                          >
                            <TableCell>{formatScope(a)}</TableCell>
                            <TableCell>{label(TYPE_LABELS, a.type)}</TableCell>
                            <TableCell>{formatWindow(a)}</TableCell>
                            <TableCell align="right">{formatAmount(a.metric, a.currency, a.actual)}</TableCell>
                            <TableCell align="right">{formatAmount(a.metric, a.currency, a.expected)}</TableCell>
                            <TableCell align="right">{formatDeviation(a)}</TableCell>
                            <TableCell>
                              <SeverityChip severity={a.severity} />
                            </TableCell>
                            <TableCell>
                              <StatusChip status={a.status} />
                            </TableCell>
                          </TableRow>
                        ))}
                      </TableBody>
                    </Table>
                    <TablePagination
                      component="div"
                      count={total}
                      page={Math.max(0, filters.page - 1)}
                      rowsPerPage={PAGE_SIZE}
                      rowsPerPageOptions={[PAGE_SIZE]}
                      onPageChange={(_, p) => update({ page: p + 1 })}
                    />
                  </TableContainer>
                )}
              </>
            )}
          </>
        )}
      </ContentBox>
      {enabled && (
        <AnomalyDrawer id={filters.tab === "anomalies" ? filters.anomaly : ""} onClose={() => update({ anomaly: "" })} onChanged={load} />
      )}
    </StyledPaper>
  );
};

export default SpendAnomalies;
