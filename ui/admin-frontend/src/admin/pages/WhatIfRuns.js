import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Link as RouterLink, useNavigate, useSearchParams } from "react-router-dom";
import { Alert, Link, Typography } from "@mui/material";
import DataTable from "../components/common/DataTable";
import Section from "../components/common/Section";
import WhatIfForm from "../components/what-if/WhatIfForm";
import { leverText } from "../components/what-if/levers";
import { apiError, formatTime } from "../components/coding-agents/format";
import { useEdition } from "../context/EditionContext";
import { whatIfService } from "../services/whatIfService";
import { ContentBox, TitleBox } from "../styles/sharedStyles";

const STATUS = { running: "Calculating", done: "Done", failed: "Failed" };

// What calls of coding agents would have cost with something changed (TAS-106):
// a form for a new run, and the saved ones. ?sessions=1,2 chooses sessions.
const WhatIfRuns = () => {
  const navigate = useNavigate();
  const { isEnterprise, loading: editionLoading } = useEdition();
  const [params] = useSearchParams();
  const sessionIds = useMemo(
    () => [...new Set((params.get("sessions") || "").split(",").map(Number))].filter((n) => Number.isInteger(n) && n > 0).slice(0, 20),
    [params],
  );
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(25);
  const [list, setList] = useState({ data: [], total: 0 });
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const seq = useRef(0);

  const load = useCallback(async () => {
    seq.current += 1;
    const mine = seq.current;
    setLoading(true);
    try {
      const { data, meta, retentionDays } = await whatIfService.list({ page, page_size: pageSize });
      if (mine !== seq.current) return;
      setList({ data, total: meta.total_count || 0, retentionDays });
      setError("");
    } catch (err) {
      if (mine !== seq.current) return;
      setError(apiError(err, "Could not load the runs."));
    }
    setLoading(false);
  }, [page, pageSize]);
  useEffect(() => {
    if (!isEnterprise) return undefined;
    load();
    return () => {
      seq.current += 1;
    };
  }, [load, isEnterprise]);

  const columns = [
    {
      field: "name",
      headerName: "Name",
      renderCell: (r) => (
        <Link component={RouterLink} to={`/admin/what-if/${r.id}`} onClick={(e) => e.stopPropagation()}>
          {r.name}
        </Link>
      ),
    },
    { field: "levers", headerName: "Changes", renderCell: (r) => r.levers.map(leverText).join("; ") },
    { field: "status", headerName: "Status", renderCell: (r) => STATUS[r.status] || r.status },
    { field: "created_by", headerName: "By", renderCell: (r) => (r.own ? "You" : r.created_by_name || `User ${r.created_by}`) },
    { field: "shared", headerName: "Shared", renderCell: (r) => (r.shared ? "Yes" : "No") },
    { field: "created_at", headerName: "Created", renderCell: (r) => formatTime(r.created_at) },
  ];

  return (
    <>
      <TitleBox top="64px">
        <Typography variant="headingXLarge" component="h1">
          What-if
        </Typography>
      </TitleBox>
      <ContentBox>
        {!editionLoading && !isEnterprise && <Alert severity="info">What-if needs the Enterprise Edition.</Alert>}
        {isEnterprise && (
          <>
            <Section title="New calculation">
              <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
                Estimates what recorded calls of coding agents would have cost with something changed. No model is called.
                Each change is calculated on its own. Only calls that an Enterprise Microgateway recorded count, not those
                through AI Studio&apos;s own gateway. Calls without a session ID are not recorded, and those of Grok Build usually have
                none.
              </Typography>
              <WhatIfForm key={sessionIds.join()} sessionIds={sessionIds} retentionDays={list.retentionDays} onCreated={(run) => navigate(`/admin/what-if/${run.id}`)} />
            </Section>
            <Section title="Saved calculations">
              {error && (
                <Alert severity="error" sx={{ mb: 2 }}>
                  {error}
                </Alert>
              )}
              <DataTable
                ariaLabel="Saved calculations"
                columns={columns}
                data={list.data}
                loading={loading}
                emptyMessage="No calculations yet"
                onRowClick={(r) => navigate(`/admin/what-if/${r.id}`)}
                pagination={{
                  page,
                  pageSize,
                  totalPages: Math.ceil(list.total / pageSize),
                  onPageChange: (_, p) => setPage(p),
                  onPageSizeChange: (e) => {
                    setPageSize(e.target.value);
                    setPage(1);
                  },
                }}
              />
            </Section>
          </>
        )}
      </ContentBox>
    </>
  );
};

export default WhatIfRuns;
