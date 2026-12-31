import React, { useCallback, useEffect, useRef, useState } from "react";
import { Alert, Button, Chip, Typography } from "@mui/material";
import DataTable from "../components/common/DataTable";
import ConfirmationDialog from "../components/common/ConfirmationDialog";
import AgentTypeDialog from "../components/coding-agents/AgentTypeDialog";
import { apiError, formatTime } from "../components/coding-agents/format";
import { agentTypeService } from "../services/agentTypeService";
import { ContentBox, PrimaryButton, TitleBox } from "../styles/sharedStyles";
import { P } from "../rbac/permissions";
import { usePermissions } from "../context/PermissionsContext";

// The catalog of coding agents (TAS-83), in both editions: which there are,
// and which versions are flagged. Only a session spend cap (Enterprise) refuses
// anything.

const STATUS = {
  builtin: { label: "Built-in", color: "default" },
  custom: { label: "Custom", color: "primary" },
  discovered: { label: "Discovered", color: "info" },
};

const AgentTypes = () => {
  const { can } = usePermissions();
  const canWrite = can(P.AGENT_TYPES_WRITE);
  const canDelete = can(P.AGENT_TYPES_DELETE);
  const [list, setList] = useState({ data: [], meta: {} });
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [editing, setEditing] = useState(null); // {} for a new one
  const [deleting, setDeleting] = useState(null);

  const seq = useRef(0);
  const load = useCallback(async () => {
    const mine = ++seq.current;
    setLoading(true);
    try {
      const res = await agentTypeService.list();
      if (mine !== seq.current) return;
      setList(res);
      setError("");
    } catch (err) {
      if (mine === seq.current) setError(apiError(err, "Could not load the agent types."));
    } finally {
      if (mine === seq.current) setLoading(false);
    }
  }, []);
  useEffect(() => {
    load();
    return () => {
      seq.current += 1;
    };
  }, [load]);

  const remove = async () => {
    const { id } = deleting;
    setDeleting(null);
    try {
      await agentTypeService.remove(id);
      load();
    } catch (err) {
      setError(apiError(err, "Could not delete the agent type."));
    }
  };

  const columns = [
    {
      field: "name",
      headerName: "Agent type",
      renderCell: (t) => (
        <>
          {t.name}
          <Typography variant="caption" color="text.secondary" component="div" sx={{ wordBreak: "break-all" }}>
            {t.id}
          </Typography>
        </>
      ),
    },
    {
      field: "status",
      headerName: "Status",
      renderCell: (t) => <Chip size="small" variant="outlined" {...(STATUS[t.status] || { label: t.status })} />,
    },
    { field: "min_version", headerName: "Minimum version", renderCell: (t) => t.min_version || "Any" },
    { field: "blocked_versions", headerName: "Blocked versions", renderCell: (t) => (t.blocked_versions || []).join(", ") || "None" },
    { field: "last_seen_version", headerName: "Latest call's version", renderCell: (t) => t.last_seen_version || "–" },
    { field: "last_seen_at", headerName: "Last seen", renderCell: (t) => (t.last_seen_at ? formatTime(t.last_seen_at) : "Never") },
    { field: "request_count", headerName: "Calls (about)", align: "right", renderCell: (t) => (t.request_count || 0).toLocaleString() },
  ];

  const rowActions = (t) => [
    ...(canWrite ? [{ key: "edit", label: "Edit", onClick: () => setEditing(t) }] : []),
    // Greyed out where it would be the only action, so that no menu is empty.
    ...(canDelete && (!canWrite || t.status !== "builtin")
      ? [{ key: "delete", label: "Delete", disabled: t.status === "builtin", onClick: () => setDeleting(t) }]
      : []),
  ];

  return (
    <>
      <TitleBox top="64px">
        <Typography variant="headingXLarge" component="h1">
          Agent types
        </Typography>
        {canWrite && <PrimaryButton onClick={() => setEditing({})}>Add agent type</PrimaryButton>}
      </TitleBox>
      <ContentBox>
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
          The coding agents that call your models: built-in ones, your own, and those discovered in traffic. Calls of a
          version below the minimum, or of a blocked one, are flagged. They are not stopped.
        </Typography>
        {error && (
          <Alert
            severity="error"
            sx={{ mb: 2 }}
            action={
              <Button color="inherit" size="small" onClick={load}>
                Reload
              </Button>
            }
          >
            {error}
          </Alert>
        )}
        {list.meta.discovered_full && (
          <Alert severity="warning" sx={{ mb: 2 }}>
            The list of discovered agent types is full ({list.meta.discovered_limit}). A new one is only added if an old
            unused one can make room. Delete some, or edit them to make them custom.
          </Alert>
        )}
        <DataTable
          ariaLabel="Agent types"
          columns={columns}
          data={list.data}
          loading={loading}
          emptyMessage="No agent types"
          actions={canWrite || canDelete ? rowActions : undefined}
        />
      </ContentBox>
      {editing && (
        <AgentTypeDialog
          agentType={editing}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            load();
          }}
        />
      )}
      <ConfirmationDialog
        open={Boolean(deleting)}
        title="Delete agent type"
        message={`Delete "${deleting?.name}"? Usage records keep its ID. If it is still used, it comes back as a discovered type.`}
        buttonLabel="Delete agent type"
        onConfirm={remove}
        onCancel={() => setDeleting(null)}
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

export default AgentTypes;
