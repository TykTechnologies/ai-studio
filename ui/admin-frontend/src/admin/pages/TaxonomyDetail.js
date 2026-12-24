import React, { useCallback, useEffect, useState } from "react";
import { useNavigate, useParams } from "react-router-dom";
import { Alert, Box, Button, Chip, CircularProgress, MenuItem, TextField, Typography } from "@mui/material";
import ArrowBackIcon from "@mui/icons-material/ArrowBack";
import ConfirmationDialog from "../components/common/ConfirmationDialog";
import DataTable from "../components/common/DataTable";
import { useLoaded } from "../components/agent-policies/useAgentPolicies";
import { apiError, formatTime } from "../components/coding-agents/format";
import CategoryDialog from "../components/taxonomies/CategoryDialog";
import TaxonomyDialog from "../components/taxonomies/TaxonomyDialog";
import { NEW_TRAFFIC_TEXT, TAXONOMIES_PATH, asTree, isStarter, without } from "../components/taxonomies/categories";
import { deepEqual, useConfirmNavigation, useUnsavedChangesGuard } from "../../components/unsaved-changes";
import { taxonomyService } from "../services/taxonomyService";
import { ContentBox, DangerButton, PrimaryButton, SecondaryLinkButton, SecondaryOutlineButton, TitleBox } from "../styles/sharedStyles";

const label = (v) => (v.published_at ? `Version ${v.version}` : `Version ${v.version} (draft)`);

/** The categories of a version; a draft can be changed and published. */
const Version = ({ taxonomy, info, onChanged, onMessage }) => {
  const load = useCallback(() => taxonomyService.version(taxonomy.id, info.version), [taxonomy.id, info.version]);
  const { data, error, reload } = useLoaded(load);
  const [stored, setStored] = useState(null);
  const [categories, setCategories] = useState([]);
  const [dialog, setDialog] = useState(null); // { category }, without one for a new category
  const [asking, setAsking] = useState(""); // "publish" or "discard"
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState("");

  const show = (version) => {
    setStored(version);
    setCategories(version.categories);
    setFailed("");
  };
  useEffect(() => {
    if (data) show(data);
  }, [data]);

  const dirty = !!stored && !deepEqual(categories, stored.categories);
  useUnsavedChangesGuard(dirty);

  if (error) return <Alert severity="error">{apiError(error, "Could not load the version.")}</Alert>;
  if (!stored) return <CircularProgress size={24} />;
  const isDraft = !stored.published_at;

  const run = async (change, fallback) => {
    setAsking("");
    setBusy(true);
    setFailed("");
    onMessage(null);
    try {
      await change();
    } catch (err) {
      setFailed(apiError(err, fallback));
    } finally {
      setBusy(false);
    }
  };
  const save = () =>
    run(async () => {
      const input = categories.map(({ key, name, description, parent }) => ({ key, name, description, parent }));
      show(await taxonomyService.saveDraft(taxonomy.id, stored.updated_at, input));
      onMessage("The draft is saved.");
    }, "Could not save the draft.");
  const publish = () =>
    run(async () => {
      const done = await taxonomyService.publish(taxonomy.id, stored.updated_at);
      onMessage(`Version ${done.version} is published. To use it, choose it in Settings, Context ledger. ${NEW_TRAFFIC_TEXT}`);
      show(done);
      onChanged();
    }, "Could not publish the draft.");
  const discard = () =>
    run(async () => {
      await taxonomyService.discardDraft(taxonomy.id, stored.updated_at);
      setCategories(stored.categories);
      onChanged(!taxonomy.current_version_id);
    }, "Could not discard the draft.");

  const apply = (category) => {
    setCategories(
      dialog.category ? categories.map((c) => (c.key === category.key ? category : c)) : [...categories, category],
    );
    setDialog(null);
  };

  const columns = [
    {
      field: "name",
      headerName: "Category",
      renderCell: (c) => (
        <Box sx={{ pl: 3 * c.depth }}>
          {c.name} {!isStarter(c) && <Chip size="small" label="Added" />}
          <Typography variant="caption" color="text.secondary" component="div">
            {c.key}
          </Typography>
        </Box>
      ),
    },
    { field: "description", headerName: "Description" },
  ];

  return (
    <>
      {failed && (
        <Alert
          severity="error"
          sx={{ mb: 2 }}
          action={
            <Button color="inherit" size="small" onClick={reload}>
              Load the stored draft
            </Button>
          }
        >
          {failed}
        </Alert>
      )}
      {isDraft ? (
        <Box sx={{ display: "flex", gap: 1, mb: 2 }}>
          <SecondaryOutlineButton onClick={() => setDialog({})} disabled={busy}>
            Add category
          </SecondaryOutlineButton>
          <PrimaryButton onClick={save} disabled={busy || !dirty}>
            Save draft
          </PrimaryButton>
          <PrimaryButton onClick={() => setAsking("publish")} disabled={busy || dirty}>
            Publish
          </PrimaryButton>
          <DangerButton onClick={() => setAsking("discard")} disabled={busy}>
            Discard draft
          </DangerButton>
        </Box>
      ) : (
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
          Published {formatTime(stored.published_at)}. A published version cannot be changed.
        </Typography>
      )}
      <DataTable
        ariaLabel="Categories"
        columns={columns}
        data={asTree(categories)}
        rowKey="key"
        actions={
          isDraft
            ? (c) => [
                {
                  key: "edit",
                  label: "Edit",
                  disabled: busy,
                  onClick: () => setDialog({ category: categories.find((k) => k.key === c.key) }),
                },
                {
                  key: "remove",
                  label: "Remove",
                  disabled: busy || isStarter(c),
                  disabledReason: isStarter(c) ? "Every version needs this category. It can be renamed." : undefined,
                  onClick: () => setCategories(without(categories, c)),
                },
              ]
            : undefined
        }
      />
      {dialog && (
        <CategoryDialog category={dialog.category} categories={categories} onClose={() => setDialog(null)} onDone={apply} />
      )}
      <ConfirmationDialog
        open={asking === "publish"}
        title={`Publish version ${stored.version}`}
        message="A published version cannot be changed. The version in use stays as it is until you choose another in Settings, Context ledger."
        buttonLabel="Publish"
        onConfirm={publish}
        onCancel={() => setAsking("")}
        iconName="hexagon-exclamation"
        iconColor="background.iconWarningDefault"
        borderColor="border.neutralDefault"
      />
      <ConfirmationDialog
        open={asking === "discard"}
        title="Discard the draft"
        message={
          taxonomy.current_version_id
            ? "The changes in the draft are lost. Published versions stay."
            : "This taxonomy was never published, so it is removed with its draft."
        }
        buttonLabel="Discard"
        onConfirm={discard}
        onCancel={() => setAsking("")}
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

// One taxonomy of the context ledger: its versions and its draft (TAS-104,
// Enterprise), for full administrators.
const TaxonomyDetail = () => {
  const { id } = useParams();
  const navigate = useNavigate();
  const confirmNavigation = useConfirmNavigation();
  const load = useCallback(async () => (await taxonomyService.list()).find((t) => String(t.id) === id) || {}, [id]);
  const { data: taxonomy, error, reload } = useLoaded(load);
  const [chosen, setChosen] = useState(null); // a version number; the newest without one
  const [message, setMessage] = useState(null); // { severity, text }
  const [editing, setEditing] = useState(null); // a prop of TaxonomyDialog
  const [starting, setStarting] = useState(false);

  const toList = () => confirmNavigation(() => navigate(TAXONOMIES_PATH));
  const back = (
    <SecondaryLinkButton startIcon={<ArrowBackIcon />} onClick={toList}>
      Back to taxonomies
    </SecondaryLinkButton>
  );
  if (!taxonomy?.id) {
    let content = <CircularProgress />;
    if (error) content = <Alert severity="error">{apiError(error, "Could not load the taxonomy.")}</Alert>;
    else if (taxonomy) content = <Alert severity="error">There is no such taxonomy.</Alert>;
    return (
      <>
        <TitleBox top="64px">
          <Typography variant="headingXLarge" component="h1">
            Taxonomy
          </Typography>
          {back}
        </TitleBox>
        <ContentBox>{content}</ContentBox>
      </>
    );
  }

  const { versions } = taxonomy;
  const shown = versions.find((v) => v.version === chosen) || versions[0];
  const say = (text) => setMessage(text && { severity: "success", text });

  const startDraft = async () => {
    setStarting(true);
    setMessage(null);
    try {
      await taxonomyService.startDraft(taxonomy.id);
      setChosen(null);
    } catch (err) {
      setMessage({ severity: "error", text: apiError(err, "Could not start a draft.") });
    } finally {
      setStarting(false);
    }
    reload();
  };

  return (
    <>
      <TitleBox top="64px">
        <Box>
          <Typography variant="headingXLarge" component="h1">
            {taxonomy.name}
          </Typography>
          <Typography variant="body2" color="text.secondary">
            {taxonomy.builtin ? `${taxonomy.slug}, built in: it can be forked, not changed` : taxonomy.slug}
          </Typography>
        </Box>
        <Box sx={{ display: "flex", gap: 1 }}>
          {back}
          {!taxonomy.builtin && (
            <SecondaryOutlineButton onClick={() => setEditing({ taxonomy })}>Edit details</SecondaryOutlineButton>
          )}
          {shown.published_at && (
            <SecondaryOutlineButton
              onClick={() => setEditing({ fork: { versionId: shown.id, title: `${taxonomy.name}, version ${shown.version}` } })}
            >
              Fork this version
            </SecondaryOutlineButton>
          )}
          {!taxonomy.builtin && versions[0].published_at && (
            <PrimaryButton onClick={startDraft} disabled={starting}>
              Start a new version
            </PrimaryButton>
          )}
        </Box>
      </TitleBox>
      <ContentBox>
        {taxonomy.description && (
          <Typography variant="body2" sx={{ mb: 2, whiteSpace: "pre-line" }}>
            {taxonomy.description}
          </Typography>
        )}
        {error && (
          <Alert severity="error" sx={{ mb: 2 }}>
            {apiError(error, "Could not load the taxonomy again.")}
          </Alert>
        )}
        {message && (
          <Alert severity={message.severity} sx={{ mb: 2 }} onClose={() => setMessage(null)}>
            {message.text}
          </Alert>
        )}
        <TextField
          select
          size="small"
          label="Version"
          value={shown.version}
          onChange={(e) => confirmNavigation(() => setChosen(e.target.value))}
          sx={{ width: 240, mb: 2 }}
        >
          {versions.map((v) => (
            <MenuItem key={v.id} value={v.version}>
              {v.id === taxonomy.current_version_id ? `${label(v)}, current` : label(v)}
            </MenuItem>
          ))}
        </TextField>
        <Version
          key={shown.id}
          taxonomy={taxonomy}
          info={shown}
          onMessage={say}
          onChanged={(gone) => (gone ? navigate(TAXONOMIES_PATH) : reload())}
        />
      </ContentBox>
      {editing && (
        <TaxonomyDialog
          {...editing}
          onClose={() => setEditing(null)}
          onSaved={(saved) => {
            setEditing(null);
            if (editing.fork) {
              setChosen(null);
              navigate(`${TAXONOMIES_PATH}/${saved.id}`);
            } else reload();
          }}
        />
      )}
    </>
  );
};

export default TaxonomyDetail;
