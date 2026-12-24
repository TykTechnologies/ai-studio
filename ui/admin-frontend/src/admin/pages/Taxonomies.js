import React, { useCallback, useState } from "react";
import { useNavigate } from "react-router-dom";
import { Alert, Typography } from "@mui/material";
import ArrowBackIcon from "@mui/icons-material/ArrowBack";
import apiClient from "../utils/apiClient";
import DataTable from "../components/common/DataTable";
import { useLoaded } from "../components/agent-policies/useAgentPolicies";
import { apiError } from "../components/coding-agents/format";
import TaxonomyDialog from "../components/taxonomies/TaxonomyDialog";
import { NEW_TRAFFIC_TEXT, TAXONOMIES_PATH } from "../components/taxonomies/categories";
import { taxonomyService } from "../services/taxonomyService";
import { ContentBox, SecondaryLinkButton, TitleBox } from "../styles/sharedStyles";

const NONE = [];

const load = async () => {
  const [taxonomies, settings] = await Promise.all([taxonomyService.list(), apiClient.get("/ledger-settings")]);
  return { taxonomies, inUse: settings.data.data.taxonomy_version_id };
};

const current = (t) => t.versions.find((v) => v.id === t.current_version_id);
const draft = (t) => t.versions.find((v) => !v.published_at);

// The context ledger's taxonomies (TAS-104, Enterprise), for full
// administrators.
const Taxonomies = () => {
  const navigate = useNavigate();
  const fetchAll = useCallback(load, []);
  const { data, error } = useLoaded(fetchAll);
  const [forking, setForking] = useState(null);
  const open = (t) => navigate(`${TAXONOMIES_PATH}/${t.id}`);

  // 0 stands for the current version of Studio's own taxonomy.
  const usedVersion = (t) =>
    data.inUse === 0 ? t.builtin && current(t) : t.versions.find((v) => v.id === data.inUse);
  const columns = [
    {
      field: "name",
      headerName: "Taxonomy",
      renderCell: (t) => (
        <>
          {t.name}
          <Typography variant="caption" color="text.secondary" component="div">
            {t.builtin ? `${t.slug}, built in` : t.slug}
          </Typography>
        </>
      ),
    },
    {
      field: "current",
      headerName: "Current version",
      renderCell: (t) => current(t)?.version || "Not published",
    },
    { field: "draft", headerName: "Draft", renderCell: (t) => (draft(t) ? `Version ${draft(t).version}` : "–") },
    {
      field: "used",
      headerName: "In use",
      renderCell: (t) => (usedVersion(t) ? `Version ${usedVersion(t).version}` : "–"),
    },
  ];

  return (
    <>
      <TitleBox top="64px">
        <Typography variant="headingXLarge" component="h1">
          Taxonomies
        </Typography>
        <SecondaryLinkButton startIcon={<ArrowBackIcon />} onClick={() => navigate("/admin/context-ledger")}>
          Back to context ledger
        </SecondaryLinkButton>
      </TitleBox>
      <ContentBox>
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
          The categories that the context ledger sorts content into. To have your own, fork a taxonomy, edit its draft
          and publish it. Then choose the version in Settings, Context ledger. {NEW_TRAFFIC_TEXT}
        </Typography>
        {error ? (
          <Alert severity="error">{apiError(error, "Could not load the taxonomies.")}</Alert>
        ) : (
          <DataTable
            ariaLabel="Taxonomies"
            columns={columns}
            data={data?.taxonomies || NONE}
            loading={!data}
            onRowClick={open}
            actions={(t) => [
              { key: "open", label: "Open", onClick: () => open(t) },
              {
                key: "fork",
                label: "Fork the current version",
                disabled: !current(t),
                onClick: () => setForking({ versionId: t.current_version_id, title: `${t.name}, version ${current(t).version}` }),
              },
            ]}
          />
        )}
      </ContentBox>
      {forking && <TaxonomyDialog fork={forking} onClose={() => setForking(null)} onSaved={open} />}
    </>
  );
};

export default Taxonomies;
