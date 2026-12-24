import React, { useCallback, useMemo, useRef, useState } from "react";
import { Link as RouterLink } from "react-router-dom";
import { Alert, Box, Button, Link, Typography } from "@mui/material";
import DataTable from "../common/DataTable";
import Section from "../common/Section";
import { useLoaded } from "../agent-policies/useAgentPolicies";
import { formatTokens } from "../agent-tracing/sessionFilters";
import { codingSessionService } from "../../services/codingSessionService";
import InsightTable, { WASTE_TEXT, ruleName, wastedCost, wastedTokens } from "./InsightTable";
import { agentTypeName, apiError } from "./format";

const NONE = [];

/**
 * What the rules of the context ledger found in all sessions. params are the
 * period and filters of the request; give another key with others.
 */
const InsightsSection = ({ params, catalog }) => {
  const [rule, setRule] = useState("");
  const [{ page, size }, setPaging] = useState({ page: 1, size: 10 });
  const load = useCallback(
    () => codingSessionService.allInsights({ ...params, ...(rule && { rule }), page, page_size: size }),
    [params, rule, page, size],
  );
  const { data, error } = useLoaded(load);
  // The totals and page controls stay while another page loads.
  const last = useRef(null);
  if (data) last.current = data;
  const shown = data || last.current;
  const totals = useMemo(
    () => (shown?.totals || NONE).map((t) => ({ ...t, id: JSON.stringify([t.rule, t.currency]) })),
    [shown],
  );
  const show = (name) => {
    setRule(name);
    setPaging({ page: 1, size });
  };

  const totalColumns = [
    {
      field: "rule",
      headerName: "Rule",
      renderCell: (t) =>
        rule ? (
          ruleName(t.rule)
        ) : (
          <Button size="small" onClick={() => show(t.rule)}>
            {ruleName(t.rule)}
          </Button>
        ),
    },
    { field: "insights", headerName: "Insights", align: "right", renderCell: (t) => formatTokens(t.insights) },
    { field: "wasted_tokens", headerName: "Wasted tokens", align: "right", renderCell: (t) => wastedTokens(t.wasted_tokens) },
    {
      field: "wasted_cost",
      headerName: "Wasted cost",
      align: "right",
      renderCell: (t) => wastedCost(t, !t.currency),
    },
  ];
  const sessionColumn = {
    field: "session",
    headerName: "Session",
    renderCell: (i) => (
      <>
        {i.coding_session_id ? (
          <Link component={RouterLink} to={`/admin/coding-sessions/${i.coding_session_id}`}>
            {agentTypeName(i.agent_type_id, catalog)}
          </Link>
        ) : (
          agentTypeName(i.agent_type_id, catalog)
        )}
        <Typography variant="caption" color="text.secondary" component="div">
          {i.session.covered_calls.toLocaleString()} of {i.session.calls.toLocaleString()} calls covered
        </Typography>
      </>
    ),
  };

  return (
    <Section title="Insights">
      <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
        What fixed rules found in the calls that the context ledger covers, on the day of the last call. {WASTE_TEXT}
      </Typography>
      {error ? (
        <Alert severity="error">{apiError(error, "Could not load the insights.")}</Alert>
      ) : (
        <>
          <DataTable ariaLabel="Insights by rule" columns={totalColumns} data={totals} loading={!shown} emptyMessage="The rules found nothing" />
          {rule && (
            <Button size="small" sx={{ mt: 1 }} onClick={() => show("")}>
              Show every rule
            </Button>
          )}
          {totals.length > 0 && (
            <Box sx={{ mt: 2 }}>
              <InsightTable
                ariaLabel="Insights"
                insights={data?.data || NONE}
                sessionOf={(i) => i.coding_session_id}
                more={[sessionColumn]}
                loading={!data}
                pagination={{
                  page,
                  pageSize: size,
                  totalPages: Math.ceil((shown?.meta?.total_count || 0) / size),
                  onPageChange: (_, p) => setPaging({ page: p, size }),
                  onPageSizeChange: (e) => setPaging({ page: 1, size: e.target.value }),
                }}
              />
            </Box>
          )}
        </>
      )}
    </Section>
  );
};

export default InsightsSection;
