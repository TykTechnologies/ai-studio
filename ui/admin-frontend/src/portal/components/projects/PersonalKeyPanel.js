import React, { useCallback, useEffect, useState } from "react";
import {
  Alert,
  Box,
  Button,
  Card,
  CardContent,
  Dialog,
  DialogActions,
  DialogContent,
  DialogContentText,
  DialogTitle,
  FormControl,
  InputLabel,
  MenuItem,
  Select,
  Typography,
} from "@mui/material";
import KeyField from "./KeyField";
import { CopyableBlock } from "../connect/CopyableCode";
import { KEY_ENV, gatewayBaseUrl, llmSlugs, openAISnippet } from "./projectSnippets";
import {
  createPersonalKey,
  errorText,
  getPersonalKey,
  revokePersonalKey,
  rotatePersonalKey,
  setDefaultProject,
  withoutSecret,
} from "../../services/projectsPortalService";

const SUSPENDED = {
  personal_keys_disabled:
    "Personal keys are switched off. Your key works again when an administrator switches them back on.",
  too_few_memberships:
    "A personal key needs at least two active projects. Your key works again when you have two.",
};

// The memberships a personal key can charge: active, in a live project.
export const chargeableProjects = (myProjects = []) =>
  myProjects.filter((mp) => mp.status === "active" && mp.project?.attributes?.status !== "archived");

/**
 * The personal key: one key for all of the user's projects, choosing the
 * project per request with X-Tyk-Project (or the default project). Shown
 * only when the user may have one (personal keys on, two or more active
 * projects), or already holds one (to see why it is suspended, or revoke it).
 */
const PersonalKeyPanel = ({ myProjects }) => {
  const [key, setKey] = useState(null);
  const [freshSecret, setFreshSecret] = useState(null);
  const [error, setError] = useState(null);
  const [newDefault, setNewDefault] = useState("");
  const [confirmRevoke, setConfirmRevoke] = useState(false);
  const [busy, setBusy] = useState(false);

  const load = useCallback(async () => {
    try {
      setKey(withoutSecret(await getPersonalKey()));
    } catch {
      setKey(null); // Community Edition or an error: no panel.
    }
  }, []);

  useEffect(() => {
    load();
  }, [load, myProjects]);

  if (!key || (!key.eligible && !key.key_id)) {
    return null;
  }

  const projects = chargeableProjects(myProjects);
  const hasKey = Boolean(key.key_id);
  const defaultProject = projects.find((mp) => Number(mp.project.id) === key.default_project_id);
  const exampleProject = defaultProject || projects[0];
  const exampleLLM = exampleProject ? llmSlugs(exampleProject.assets)[0] : null;

  const act = async (fn, fallback) => {
    setBusy(true);
    setError(null);
    try {
      await fn();
    } catch (e) {
      setError(errorText(e, fallback));
    } finally {
      setBusy(false);
    }
  };

  const create = () =>
    act(async () => {
      const created = await createPersonalKey(Number(newDefault));
      setFreshSecret(created?.secret || null);
      setKey(withoutSecret(created));
    }, "Could not create your personal key");

  const changeDefault = (value) =>
    act(async () => {
      const updated = await setDefaultProject(value === "" ? null : Number(value));
      setKey(withoutSecret(updated));
    }, "Could not change your default project");

  const revoke = () => {
    setConfirmRevoke(false);
    return act(async () => {
      await revokePersonalKey();
      setFreshSecret(null);
      await load();
    }, "Could not revoke your personal key");
  };

  return (
    <Card variant="outlined" sx={{ mb: 3 }} data-testid="personal-key-panel">
      <CardContent>
        <Typography variant="h6" gutterBottom>
          Personal key
        </Typography>
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
          One key for all your projects. Each request is charged to the project named in its{" "}
          <code>X-Tyk-Project</code> header (the project&apos;s budget code), or to your default project when
          there is no header.
        </Typography>
        {error && (
          <Alert severity="error" sx={{ mb: 2 }} onClose={() => setError(null)}>
            {error}
          </Alert>
        )}

        {!hasKey && (
          <Box sx={{ display: "flex", gap: 2, alignItems: "center", flexWrap: "wrap" }}>
            <FormControl size="small" sx={{ minWidth: 240 }}>
              <InputLabel id="pk-new-default">Default project</InputLabel>
              <Select
                labelId="pk-new-default"
                label="Default project"
                value={newDefault}
                onChange={(e) => setNewDefault(e.target.value)}
              >
                {projects.map((mp) => (
                  <MenuItem key={mp.project.id} value={mp.project.id}>
                    {mp.project.attributes.name} ({mp.project.attributes.budget_code})
                  </MenuItem>
                ))}
              </Select>
            </FormControl>
            <Button variant="contained" onClick={create} disabled={busy || newDefault === ""}>
              Create personal key
            </Button>
          </Box>
        )}

        {hasKey && (
          <>
            {key.suspended_reason && (
              <Alert severity="warning" sx={{ mb: 2 }}>
                Your personal key is suspended. {SUSPENDED[key.suspended_reason] || ""}
              </Alert>
            )}
            <KeyField
              key={key.key_id}
              keyId={key.key_id}
              label="personal key"
              initialSecret={freshSecret}
              loadSecret={async () => (await getPersonalKey())?.secret}
              onRotate={async () => {
                const rotated = await rotatePersonalKey();
                setKey(withoutSecret(rotated));
                return rotated;
              }}
              onError={setError}
            />
            {freshSecret && (
              <Alert severity="info" sx={{ mt: 1 }}>
                Copy your key now and keep it somewhere safe.
              </Alert>
            )}
            <Box sx={{ display: "flex", gap: 2, alignItems: "center", flexWrap: "wrap", mt: 2 }}>
              <FormControl size="small" sx={{ minWidth: 240 }}>
                <InputLabel id="pk-default">Default project</InputLabel>
                <Select
                  labelId="pk-default"
                  label="Default project"
                  value={defaultProject ? defaultProject.project.id : ""}
                  onChange={(e) => changeDefault(e.target.value)}
                  disabled={busy}
                >
                  <MenuItem value="">
                    <em>No default (every request names its project)</em>
                  </MenuItem>
                  {projects.map((mp) => (
                    <MenuItem key={mp.project.id} value={mp.project.id}>
                      {mp.project.attributes.name} ({mp.project.attributes.budget_code})
                    </MenuItem>
                  ))}
                </Select>
              </FormControl>
              <Button color="error" onClick={() => setConfirmRevoke(true)} disabled={busy}>
                Revoke
              </Button>
            </Box>
            {exampleProject && exampleLLM && (
              <Box sx={{ mt: 2 }}>
                <Typography variant="subtitle2" gutterBottom>
                  Choosing the project per request
                </Typography>
                <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
                  Set <code>{KEY_ENV}</code> to your personal key, and the header to the budget code of the
                  project to charge.
                </Typography>
                <CopyableBlock
                  label="example"
                  testId="personal-key-example"
                  value={openAISnippet(
                    gatewayBaseUrl(),
                    exampleLLM.slug,
                    exampleProject.project.attributes.budget_code
                  )}
                />
              </Box>
            )}
          </>
        )}
      </CardContent>
      <Dialog open={confirmRevoke} onClose={() => setConfirmRevoke(false)}>
        <DialogTitle>Revoke your personal key?</DialogTitle>
        <DialogContent>
          <DialogContentText>
            The key stops working at once. Your project keys are not affected, and you can create a new
            personal key later.
          </DialogContentText>
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setConfirmRevoke(false)}>Cancel</Button>
          <Button color="error" onClick={revoke}>
            Revoke
          </Button>
        </DialogActions>
      </Dialog>
    </Card>
  );
};

export default PersonalKeyPanel;
