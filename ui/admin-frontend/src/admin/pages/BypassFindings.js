import React, { useCallback, useEffect, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { Alert, Box, Button, Chip, MenuItem, Stack, TextField, Typography } from "@mui/material";
import DataTable from "../components/common/DataTable";
import EnterpriseFeatureBadge from "../components/common/EnterpriseFeatureBadge";
import { useLoaded } from "../components/agent-policies/useAgentPolicies";
import useAgentTypeCatalog from "../components/coding-agents/useAgentTypeCatalog";
import { agentTypeName, apiError, formatTime } from "../components/coding-agents/format";
import { userName } from "../components/integrity/integrityText";
import { useEdition } from "../context/EditionContext";
import { usePermissions } from "../context/PermissionsContext";
import { bypassFindingsService } from "../services/bypassFindingsService";
import { ContentBox, TitleBox } from "../styles/sharedStyles";
import { P } from "../rbac/permissions";

const STATUSES = { open: "Open", acknowledged: "Acknowledged", gateway: "Gateway's own" };
const TYPES = {
  not_on_gateway: "Not on the gateway",
  unknown_key: "Unknown key",
  unverified_policy: "No verified policy",
  old_client: "Version not accepted",
};

/** What was seen, and what to do about it. */
const explain = (f) => {
  const used = f.detail ? ` It was ${f.detail}.` : "";
  switch (f.type) {
    case "not_on_gateway":
      return [
        f.user ? `The vendor reports use on a day without a call through the gateway.${used}` : `The vendor reports use by someone who matches no Studio user.${used}`,
        f.user
          ? "Ask the user to sign the agent in through the gateway, or remove their seat at the vendor."
          : "Find out who it is. If they have a Studio user, give it the same email address, or map the vendor's user under Vendor usage.",
      ];
    case "unknown_key":
      return [
        "The vendor reports use with this key or service account.",
        "If you know it, acknowledge it. If the gateway uses it, mark it as the gateway's own. Otherwise revoke it at the vendor.",
      ];
    case "unverified_policy":
      return [
        `Calls came without a verified policy, although a published one applies to the user: ${f.detail}.`,
        "Ask the user to sign in again, and check that the agent's machine has the policy.",
      ];
    case "old_client":
      return [`Calls came with a version that the agent type catalog does not accept${f.detail ? `: ${f.detail}` : ""}.`, "Ask the user to update the agent."];
    default:
      return ["", ""];
  }
};

const who = (f) => f.actor || userName(f.user) || "Unknown user";

const Title = () => (
  <TitleBox top="64px">
    <Typography variant="headingXLarge" component="h1">
      Bypass findings
    </Typography>
  </TitleBox>
);

const Details = ({ children }) => (
  <Typography variant="body2" color="text.secondary">
    {children}
  </Typography>
);

const Filter = ({ label, value, options, onChange }) => (
  <TextField select size="small" label={label} value={value} onChange={(e) => onChange(e.target.value)} sx={{ minWidth: 190 }}>
    <MenuItem value="all">All</MenuItem>
    {Object.entries(options).map(([id, name]) => (
      <MenuItem key={id} value={id}>
        {name}
      </MenuItem>
    ))}
  </TextField>
);

const CREDENTIALS = { app_key: "App key", external_token: "External token" };

/** Agents' calls that can't carry a verified policy: a category of their own, and no findings. */
const UnverifiableCalls = ({ catalog }) => {
  const { data, error, reload } = useLoaded(bypassFindingsService.unverifiableCalls);
  useEffect(() => {
    if (!data?.pending || error) return undefined;
    const again = setTimeout(reload, 5000);
    return () => clearTimeout(again);
  }, [data, error, reload]);
  return (
    <Box component="section" aria-labelledby="unverifiable-calls" sx={{ mt: 5 }}>
      <Typography id="unverifiable-calls" variant="headingMedium" component="h2" sx={{ mb: 1 }}>
        Calls with an App key or an external token
      </Typography>
      <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
        These calls went through the gateway, but can&apos;t carry a verified policy, because only an agent&apos;s own sign-in to AI
        Studio says which policy it has. They are not findings. &quot;App key&quot; also covers users&apos; own keys and credentials that an
        authentication plugin accepted.
        {data?.pending && " AI Studio is counting them, which can take a minute."}
        {data?.from && ` The days from ${data.from} to ${data.to} (UTC), counted ${formatTime(data.counted_at)}.`}
        {data?.more && " Only the agents with the most calls are listed."}
      </Typography>
      {error ? (
        <Alert
          severity="error"
          action={
            <Button color="inherit" size="small" onClick={reload}>
              Reload
            </Button>
          }
        >
          {apiError(error, "Could not load these calls.")}
        </Alert>
      ) : (
        <DataTable
          ariaLabel="Calls with an App key or an external token"
          columns={[
            { field: "agent_type", headerName: "Agent", renderCell: (c) => agentTypeName(c.agent_type, catalog) },
            {
              field: "credential",
              headerName: "Credential",
              renderCell: (c) => CREDENTIALS[c.credential] || c.credential,
            },
            { field: "calls", headerName: "Calls", renderCell: (c) => c.calls.toLocaleString() },
            { field: "last_seen_on", headerName: "Last seen (UTC)" },
          ]}
          data={(data?.rows || []).map((c) => ({ ...c, id: `${c.credential} ${c.agent_type}` }))}
          loading={!data || data.pending}
          emptyMessage="No such calls"
        />
      )}
    </Box>
  );
};

const Findings = () => {
  const canWrite = usePermissions().can(P.VENDOR_USAGE_WRITE);
  const catalog = useAgentTypeCatalog();
  const [params, setParams] = useSearchParams();
  const [failed, setFailed] = useState("");
  const set = (patch) => {
    const next = new URLSearchParams(params);
    Object.entries({ page: "", ...patch }).forEach(([k, v]) => (v ? next.set(k, v) : next.delete(k)));
    setParams(next, { replace: true });
  };
  // A notification links to one finding, whatever its status is now.
  const id = /^\d+$/.test(params.get("id") || "") ? params.get("id") : "";
  const pick = (key, options, fallback) => (Object.hasOwn(options, params.get(key)) || params.get(key) === "all" ? params.get(key) : fallback);
  const status = pick("status", STATUSES, "open");
  const type = pick("type", TYPES, "all");
  const page = Math.max(1, Number.parseInt(params.get("page"), 10) || 1);
  const size = [10, 25, 50].includes(Number(params.get("page_size"))) ? Number(params.get("page_size")) : 25;
  const request = JSON.stringify(id ? { id } : { page, page_size: size, ...(status !== "all" && { status }), ...(type !== "all" && { type }) });
  const fetch = useCallback(() => bypassFindingsService.list(JSON.parse(request)), [request]);
  const { data, error, reload } = useLoaded(fetch);

  const change = (f, to) => {
    setFailed("");
    return bypassFindingsService.setStatus(f.id, to).then(reload, (err) => setFailed(apiError(err, "The change could not be made.")));
  };

  const columns = [
    {
      field: "actor",
      headerName: "User or key",
      renderCell: (f) => (
        <>
          {who(f)}
          {f.actor && f.user && <Details>{userName(f.user)}</Details>}
        </>
      ),
    },
    { field: "agent_type", headerName: "Agent", renderCell: (f) => (f.agent_type ? agentTypeName(f.agent_type, catalog) : "Not reported") },
    { field: "vendor", headerName: "Source", renderCell: (f) => (f.vendor ? f.vendor_name || f.vendor : "Gateway") },
    {
      field: "type",
      headerName: "Finding",
      renderCell: (f) => {
        const [seen, action] = explain(f);
        return (
          <>
            {TYPES[f.type] || f.type}
            <Details>{seen}</Details>
            <Details>{action}</Details>
          </>
        );
      },
    },
    { field: "first_seen_on", headerName: "First seen (UTC)" },
    { field: "last_seen_on", headerName: "Last seen (UTC)" },
    {
      field: "status",
      headerName: "Status",
      renderCell: (f) => (
        <>
          <Chip size="small" color={f.status === "open" ? "warning" : "default"} label={STATUSES[f.status] || f.status} />
          {f.acknowledged_at && (
            <Details>
              {formatTime(f.acknowledged_at)}
              {f.acknowledged_by && `, by ${userName(f.acknowledged_by)}`}
            </Details>
          )}
        </>
      ),
    },
  ];
  const actions = [
    { key: "acknowledge", label: "Acknowledge", hidden: (f) => f.status === "acknowledged", onClick: (f) => change(f, "acknowledged") },
    { key: "gateway", label: "Mark as the gateway's own", hidden: (f) => !f.actor || f.status === "gateway", onClick: (f) => change(f, "gateway") },
    { key: "open", label: "Open again", hidden: (f) => f.status === "open", onClick: (f) => change(f, "open") },
  ];

  return (
    <>
      <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
        Once a day AI Studio compares what vendors report about coding agents, and what the gateways saw, over the
        last seven days. A missing policy is reported only for people a published policy applies to. An acknowledged
        finding opens again when another policy applies to the user, when it turns out to be about another user, or when it
        comes back after 30 days without it.
        The gateway's own key or user at a vendor never does.
      </Typography>
      <Alert severity="info" sx={{ mb: 2 }}>
        No finding is no proof that nobody goes around the gateway. A client can hide from its vendor which program it is, a day
        with one call through the gateway counts as covered, and only vendors with a connector are compared. For the OpenAI API
        the vendor does not say which program was used, so other programs show up here too.
      </Alert>
      {id ? (
        <Button size="small" sx={{ mb: 2 }} onClick={() => set({ id: "" })}>
          Show all findings
        </Button>
      ) : (
        <Stack direction="row" spacing={2} useFlexGap sx={{ mb: 2, flexWrap: "wrap" }}>
          <Filter label="Status" value={status} options={STATUSES} onChange={(v) => set({ status: v })} />
          <Filter label="Finding" value={type} options={TYPES} onChange={(v) => set({ type: v })} />
        </Stack>
      )}
      {failed && (
        <Alert severity="error" sx={{ mb: 2 }}>
          {failed}
        </Alert>
      )}
      {error && (
        <Alert
          severity="error"
          sx={{ mb: 2 }}
          action={
            <Button color="inherit" size="small" onClick={reload}>
              Reload
            </Button>
          }
        >
          {apiError(error, "Could not load the findings.")}
        </Alert>
      )}
      {(data || !error) && (
        <DataTable
          ariaLabel="Bypass findings"
          columns={columns}
          data={data?.rows || []}
          loading={!data}
          emptyMessage={id ? "This finding is gone. It is deleted with its Studio user." : "No findings"}
          getRowLabel={who}
          actions={canWrite ? actions : undefined}
          pagination={{
            page,
            pageSize: size,
            totalPages: Math.max(1, Math.ceil((data?.total || 0) / size)),
            onPageChange: (_, p) => set({ page: String(p) }),
            onPageSizeChange: (e) => set({ page_size: String(e.target.value) }),
          }}
        />
      )}
      {!id && <UnverifiableCalls catalog={catalog} />}
    </>
  );
};

// Users and keys that seem to use a coding agent around the gateway or its policy
// (TAS-112, Enterprise). The Community Edition shows the upgrade panel without
// asking the API.
const BypassFindings = () => {
  const { isEnterprise } = useEdition();
  return (
    <>
      <Title />
      <ContentBox>
        {isEnterprise ? (
          <Findings />
        ) : (
          <EnterpriseFeatureBadge
            feature="Bypass findings"
            description="Find out who uses a coding agent without the gateway, without its policy or with an old version."
          />
        )}
      </ContentBox>
    </>
  );
};

export default BypassFindings;
