import React, { useCallback, useEffect, useMemo, useState } from "react";
import { Alert, Box, Button, Dialog, DialogActions, DialogContent, DialogTitle, Stack, Tab, Tabs, Typography } from "@mui/material";
import DataTable from "../components/common/DataTable";
import DateRangePicker from "../components/common/DateRangePicker";
import Section from "../components/common/Section";
import DuplicateConnectors from "../components/vendorusage/DuplicateConnectors";
import RequirePermission from "../components/rbac/RequirePermission";
import { P } from "../rbac/permissions";
import { useLoaded } from "../components/agent-policies/useAgentPolicies";
import { apiError, daysAgo, formatMoney, formatTime } from "../components/coding-agents/format";
import { getDeveloperCostEntries, getDeveloperCosts } from "../services/developerCostsService";
import { ContentBox, TitleBox } from "../styles/sharedStyles";

// What coding agents cost per developer and team (TAS-116, Enterprise): through
// gateways, and what their vendors report and bill beside that.

const NONE = "–";
const MAX_DAYS = 400; // developercosts.RetentionDays

// One line per currency: they are never added.
const money = (amounts) =>
  amounts?.length ? amounts.map((a) => <div key={a.currency}>{formatMoney(a.amount, a.currency)}</div>) : NONE;

const quantity = (n) => n.toLocaleString(undefined, { maximumFractionDigits: 2 });

const credits = (list) =>
  list?.length ? list.map((c) => <div key={c.vendor}>{`${quantity(c.amount)} (${c.vendor_name})`}</div>) : NONE;

const KINDS = {
  deleted: () => "Deleted users",
  no_user: () => "Calls through a gateway without a user",
  unused_seats: (r) => `${r.vendor_name}: seats without a known user`,
  unnamed: (r) => `${r.vendor_name}: not assigned to a user by the vendor`,
};

const ACTOR_TYPES = { api_key: "API key", service_account: "service account", federated: "federated identity" };

const unmatchedName = (r) => {
  if (r.kind !== "actor") return (KINDS[r.kind] || (() => r.kind))(r);
  const type = ACTOR_TYPES[r.actor_type];
  return `${r.actor} (${r.vendor_name}${type ? `, ${type}` : ""})`;
};

const COSTS = [
  { field: "gateway", headerName: "Through gateways", align: "right", renderCell: (r) => money(r.gateway) },
  { field: "billed", headerName: "Seats and vendor plans", align: "right", renderCell: (r) => money(r.billed) },
  { field: "total", headerName: "Total", align: "right", renderCell: (r) => <strong>{money(r.total)}</strong> },
  { field: "api", headerName: "Vendor API keys (not in total)", align: "right", renderCell: (r) => money(r.api) },
  { field: "credits", headerName: "Credits used", align: "right", renderCell: (r) => credits(r.credits) },
];

const PRODUCTS = { copilot_seats: "Seat", copilot_credits: "AI credits", seat: "Seat" };

const amount = (e) => {
  if (e.amount === null) return "Not reported";
  return e.currency === "credits" ? `${quantity(e.amount)} credits` : formatMoney(e.amount, e.currency);
};

const count = (n) => (n === null || n === undefined ? NONE : n.toLocaleString());

const ENTRIES = [
  { field: "day", headerName: "Day (UTC)", renderCell: (e) => (e.product === "seat" ? `From ${e.day}` : e.day) },
  { field: "vendor_name", headerName: "Source", renderCell: (e) => e.vendor_name || "Gateway" },
  {
    field: "product",
    headerName: "For",
    renderCell: (e) => `${e.vendor ? PRODUCTS[e.product] || "Use" : "Calls"}${e.calculated ? " (calculated)" : ""}`,
  },
  { field: "amount", headerName: "Amount", align: "right", renderCell: (e) => amount(e) },
  { field: "in_total", headerName: "In total", renderCell: (e) => (e.in_total ? "Yes" : "No") },
  { field: "requests", headerName: "Requests", align: "right", renderCell: (e) => count(e.requests) },
  { field: "input_tokens", headerName: "Input tokens", align: "right", renderCell: (e) => count(e.input_tokens) },
  { field: "output_tokens", headerName: "Output tokens", align: "right", renderCell: (e) => count(e.output_tokens) },
];

const pagination = (meta, setPage) =>
  meta && {
    page: meta.page,
    pageSize: meta.page_size,
    totalPages: Math.max(1, Math.ceil(meta.total_count / meta.page_size)),
    onPageChange: (_, page) => setPage((p) => ({ ...p, page })),
    onPageSizeChange: (e) => setPage({ page: 1, page_size: Number(e.target.value) }),
  };

// Entries shows what makes up the costs of a row: every counted and imported day.
const Entries = ({ row, range, onClose }) => {
  const [page, setPage] = useState({ page: 1, page_size: 25 });
  const request = useCallback(
    () =>
      getDeveloperCostEntries({
        ...range,
        ...page,
        ...(row.user_id ? { user_id: row.user_id } : { vendor: row.vendor, actor_type: row.actor_type, actor: row.actor }),
      }),
    [row, range, page],
  );
  const { data, error } = useLoaded(request);
  const rows = useMemo(() => (data?.data || []).map((e, i) => ({ ...e, key: i })), [data]);
  return (
    <Dialog open onClose={onClose} fullWidth maxWidth="lg">
      <DialogTitle>Costs of {row.user_id ? `${row.name} (${row.email})` : unmatchedName(row)}</DialogTitle>
      <DialogContent>
        <Stack spacing={2}>
          <Typography variant="bodyLargeDefault" color="text.defaultSubdued">
            {`What was counted and imported from ${range.start_date} to ${range.end_date}. A calculated amount is this person's part of what the vendor bills for everyone.`}
          </Typography>
          {error ? (
            <Alert severity="error">{apiError(error, "Could not load the entries.")}</Alert>
          ) : (
            <DataTable ariaLabel="Entries" columns={ENTRIES} data={rows} rowKey="key" loading={!data} pagination={pagination(data?.meta, setPage)} emptyMessage="Nothing in these days" />
          )}
        </Stack>
      </DialogContent>
      <DialogActions>
        <Button onClick={onClose}>Close</Button>
      </DialogActions>
    </Dialog>
  );
};

/** How far the calls through gateways are counted, null if there is nothing to say about the range. */
export const progressText = (progress, start) => {
  if (!progress.counted_from) return "The calls through gateways are not counted yet. This starts within a few minutes.";
  if (progress.counted_from <= start) return null;
  if (!progress.complete)
    return `The calls through gateways are still being counted, newest days first. They are counted from ${progress.counted_from} on; earlier days show nothing or too little until then.`;
  return `Prices were recalculated, so the calls through gateways are being counted again, newest days first. Before ${progress.counted_from}, the costs are still those of the old prices.`;
};

const VIEWS = [
  { id: "developer", label: "Developers", search: "Search developers" },
  { id: "team", label: "Teams", search: "Search teams" },
  { id: "unmatched", label: "Without a Studio user", search: "Search users and keys of vendors" },
];

const DeveloperCostsReport = () => {
  const [range, setRange] = useState(() => ({ start_date: daysAgo(30), end_date: daysAgo(0) }));
  const [view, setView] = useState("developer");
  const [search, setSearch] = useState("");
  const [team, setTeam] = useState(null); // { id, name }
  const [page, setPage] = useState({ page: 1, page_size: 25 });
  const [open, setOpen] = useState(null);

  const request = useCallback(
    () => getDeveloperCosts({ ...range, group_by: view, ...page, ...(search.trim() && { search: search.trim() }), ...(team && view === "developer" && { team_id: team.id }) }),
    [range, view, search, team, page],
  );
  const { data, error } = useLoaded(request);
  // The totals of a range stay while another page of it loads.
  const [last, setLast] = useState(null);
  useEffect(() => {
    if (data) setLast({ range, data });
  }, [data]); // eslint-disable-line react-hooks/exhaustive-deps
  const report = data || (last?.range === range ? last.data : null);
  const first = () => setPage((p) => ({ ...p, page: 1 }));
  const show = (id, ofTeam = null) => {
    setView(id);
    setTeam(ofTeam);
    setSearch("");
    first();
  };

  const names = {
    developer: [
      {
        field: "name",
        headerName: "Developer",
        renderCell: (r) => (
          <Button size="small" onClick={() => setOpen(r)} sx={{ textAlign: "left" }}>
            {`${r.name} (${r.email})`}
          </Button>
        ),
      },
      { field: "team_name", headerName: "Team", renderCell: (r) => r.team_name || "No team" },
    ],
    team: [
      {
        field: "team_name",
        headerName: "Team",
        renderCell: (r) => {
          const name = r.team_name || "No team";
          return (
            <Button size="small" onClick={() => show("developer", { id: r.team_id, name })}>
              {name}
            </Button>
          );
        },
      },
      { field: "users", headerName: "Developers with costs", align: "right", renderCell: (r) => count(r.users) },
    ],
    unmatched: [
      {
        field: "actor",
        headerName: "Costs of",
        sx: { wordBreak: "break-word" },
        renderCell: (r) =>
          r.kind === "actor" ? (
            <Button size="small" onClick={() => setOpen(r)} sx={{ textAlign: "left" }}>
              {unmatchedName(r)}
            </Button>
          ) : (
            unmatchedName(r)
          ),
      },
    ],
  };
  const rows = useMemo(
    () => (data?.data || []).map((r) => ({ ...r, key: r.user_id || (r.kind ? `${r.kind}/${r.vendor}/${r.actor_type}/${r.actor}` : `team-${r.team_id}`) })),
    [data],
  );
  const current = VIEWS.find((v) => v.id === view);
  const counting = report && progressText(report.progress, range.start_date);

  return (
    <>
      <TitleBox top="var(--studio-header-height)">
        <Typography variant="headingXLarge">Developer costs</Typography>
        <DateRangePicker
          startDate={range.start_date}
          endDate={range.end_date}
          minDate={daysAgo(MAX_DAYS - 1)}
          maxDate={daysAgo(0)}
          onStartDateChange={(start_date) => start_date && setRange((r) => ({ ...r, start_date }))}
          onEndDateChange={(end_date) => end_date && setRange((r) => ({ ...r, end_date }))}
          onUpdate={first}
          updateMode="immediate"
        />
      </TitleBox>
      <Box sx={{ p: 3 }}>
        <Typography variant="bodyLargeDefault" color="text.defaultSubdued">
          What coding agents cost for each person: calls through gateways, and what vendors bill beside that. None of the
          vendors&apos; costs count against a budget. Amounts in different currencies are not converted or added. A person
          counts for the team that pays for them now.
        </Typography>
      </Box>
      <ContentBox>
        <Stack spacing={2}>
          {error && <Alert severity="error">{apiError(error, "Could not load the costs.")}</Alert>}
          <DuplicateConnectors duplicates={report?.duplicates} />
          {counting && <Alert severity="info">{counting}</Alert>}
          {report && (
            <Section title="All costs">
              <Stack direction="row" spacing={6} useFlexGap flexWrap="wrap" data-testid="all-costs">
                {COSTS.map((c) => (
                  <Box key={c.field}>
                    <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="div">
                      {c.headerName}
                    </Typography>
                    <Typography variant="bodyLargeBold" component="div">
                      {c.renderCell(report.total)}
                    </Typography>
                  </Box>
                ))}
              </Stack>
              {report.progress.counted_at && (
                <Typography variant="bodySmallDefault" color="text.defaultSubdued" component="p" sx={{ mt: 2 }}>
                  {`Calls through gateways are counted every few minutes, last at ${formatTime(report.progress.counted_at)}. Vendors report a day up to two days later.`}
                </Typography>
              )}
            </Section>
          )}
          <Box>
            <Tabs value={view} onChange={(_, id) => show(id)}>
              {VIEWS.map((v) => (
                <Tab key={v.id} value={v.id} label={v.id === "unmatched" && report ? `${v.label} (${report.unmatched})` : v.label} />
              ))}
            </Tabs>
          </Box>
          {team && (
            <Box>
              <Button size="small" variant="outlined" onClick={() => show("developer")}>{`Only ${team.name}: show all`}</Button>
            </Box>
          )}
          {view === "unmatched" && (
            <Typography variant="bodyLargeDefault" color="text.defaultSubdued">
              A vendor&apos;s user belongs to the Studio user with the same email address. For GitHub Copilot, which reports
              user names, say who they are under Vendor usage.
            </Typography>
          )}
          <DataTable
            key={`${view}/${team?.id}`}
            ariaLabel={current.label}
            columns={[...names[view], ...COSTS]}
            data={rows}
            rowKey="key"
            loading={!data && !error}
            enableSearch
            searchTerm={search}
            onSearch={(term) => {
              setSearch(term);
              first();
            }}
            searchPlaceholder={current.search}
            pagination={pagination(data?.meta, setPage)}
            emptyMessage={search ? undefined : "No costs in these days"}
          />
          <Section title="How to read this">
            <Stack spacing={1}>
              {[
                "Vendor API keys: what Anthropic and OpenAI report for use with their API keys. It is not in the total, because the key of a gateway can be among them: those calls would count twice.",
                "Credits used: a quantity in the vendor's own unit, not money.",
                "GitHub Copilot: GitHub bills the organization and not its users. Studio divides each day's seat costs equally among the seat holders, and the cost of AI credits by the credits that each user used. GitHub names no currency; the amounts are shown as US dollars.",
                "Seats of other vendors: the price that an administrator entered under Vendor usage. Everyone who was active at the vendor in the month counts with one seat. Anthropic does not report who uses a seat, so the cost of its seats is listed without a user.",
              ].map((text) => (
                <Typography key={text} variant="bodyLargeDefault" color="text.defaultSubdued" component="p">
                  {text}
                </Typography>
              ))}
            </Stack>
          </Section>
        </Stack>
      </ContentBox>
      {open && <Entries row={open} range={range} onClose={() => setOpen(null)} />}
    </>
  );
};

// The route needs the right to read vendor usage, the API this one too.
const DeveloperCosts = () => (
  <RequirePermission permission={P.ANALYTICS_READ}>
    <DeveloperCostsReport />
  </RequirePermission>
);

export default DeveloperCosts;
