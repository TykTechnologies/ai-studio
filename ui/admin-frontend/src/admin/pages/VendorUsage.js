import React, { useCallback, useEffect, useState } from "react";
import {
  Alert,
  Box,
  Button,
  Checkbox,
  Chip,
  CircularProgress,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  FormControlLabel,
  FormHelperText,
  MenuItem,
  Stack,
  Switch,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  TextField,
  Typography,
} from "@mui/material";
import AddIcon from "@mui/icons-material/Add";
import ConfirmationDialog from "../components/common/ConfirmationDialog";
import Section from "../components/common/Section";
import DuplicateConnectors from "../components/vendorusage/DuplicateConnectors";
import SeatPrices from "../components/vendorusage/SeatPrices";
import VendorIdentities from "../components/vendorusage/VendorIdentities";
import { usePermissions } from "../context/PermissionsContext";
import { P } from "../rbac/permissions";
import { errorDetail } from "../services/teamBudgetsService";
import {
  createVendorConnector,
  deleteVendorConnector,
  listVendorConnectors,
  runVendorConnector,
  setVendorConnectorPaused,
  testVendorConnector,
  updateVendorConnector,
} from "../services/vendorConnectorsService";
import { ContentBox, PrimaryButton, TitleBox } from "../styles/sharedStyles";

// Connectors that import the use and cost of coding agents that did not go
// through a gateway, as their vendors report it (TAS-112, Enterprise).

const VendorNotes = ({ vendor }) => (
  <>
    {(vendor?.notes || []).map((note) => (
      <Typography key={note} variant="bodySmallDefault" color="text.defaultSubdued" component="p">
        {note}
      </Typography>
    ))}
  </>
);

// ConnectorDialog adds a connector (connector.id unset) or edits one. The key is
// never shown: empty keeps it.
const ConnectorDialog = ({ connector, vendors, connectors, onClose, onSaved }) => {
  const isNew = !connector.id;
  const [vendorID, setVendorID] = useState(connector.vendor || vendors[0]?.id || "");
  const [name, setName] = useState(connector.name || "");
  const [apiKey, setAPIKey] = useState("");
  const [config, setConfig] = useState(connector.config || {});
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const vendor = vendors.find((v) => v.id === vendorID);
  const fields = vendor?.config || [];
  // No setting of these vendors says which account a key is for.
  const existing = isNew && !fields.some((f) => f.account) ? connectors.filter((c) => c.vendor === vendorID) : [];
  const [another, setAnother] = useState(false);

  const save = async () => {
    if (!name.trim() || (isNew && !apiKey.trim())) {
      setError(isNew ? "Enter a name and a key." : "Enter a name.");
      return;
    }
    if (existing.length > 0 && !another) {
      setError("There is a connector for this vendor already. To use another key, edit that one. Otherwise, confirm that this is another account.");
      return;
    }
    const input = { name: name.trim() };
    if (existing.length > 0) input.another_account = true;
    if (apiKey.trim()) input.api_key = apiKey.trim();
    const settings = Object.fromEntries(fields.map((f) => [f.key, (config[f.key] || "").trim()]));
    if (fields.some((f) => settings[f.key] !== (connector.config?.[f.key] || ""))) input.config = settings;
    setBusy(true);
    setError("");
    try {
      if (isNew) await createVendorConnector({ ...input, vendor: vendorID });
      else await updateVendorConnector(connector.id, input);
      onSaved();
    } catch (err) {
      setError(errorDetail(err, "The connector could not be saved."));
      setBusy(false);
    }
  };

  return (
    <Dialog open onClose={onClose} fullWidth maxWidth="sm">
      <DialogTitle>{isNew ? "Add a connector" : `Edit ${connector.name}`}</DialogTitle>
      <DialogContent>
        <Stack spacing={2} sx={{ mt: 1 }}>
          {error && <Alert severity="error">{error}</Alert>}
          <TextField
            select
            label="Vendor"
            value={vendorID}
            disabled={!isNew}
            onChange={(e) => {
              setVendorID(e.target.value);
              setAnother(false);
              setConfig({});
            }}
          >
            {vendors.map((v) => (
              <MenuItem key={v.id} value={v.id}>
                {v.name}
              </MenuItem>
            ))}
          </TextField>
          {existing.length > 0 && (
            <Alert severity="warning">
              {`There is a connector for ${vendor.name} already: ${existing.map((c) => c.name).join(", ")}. To use another key, edit that one. Two connectors for the same account count its use and costs twice.`}
              <FormControlLabel
                sx={{ display: "flex" }}
                control={<Checkbox checked={another} onChange={(e) => setAnother(e.target.checked)} />}
                label="This is another account"
              />
            </Alert>
          )}
          <TextField label="Name" value={name} onChange={(e) => setName(e.target.value)} />
          <TextField
            type="password"
            label={isNew ? "Key" : "New key"}
            value={apiKey}
            onChange={(e) => setAPIKey(e.target.value)}
            helperText={`${isNew ? "" : "Leave empty to keep the key. "}${vendor?.key_help || ""} You can also enter a secret as $SECRET/NAME.`}
            inputProps={{ autoComplete: "new-password" }}
          />
          {fields.map((f) => f.switch ? (
            <Box key={f.key}>
              <FormControlLabel
                control={
                  <Switch
                    checked={config[f.key] === "on"}
                    onChange={(e) => setConfig({ ...config, [f.key]: e.target.checked ? "on" : "" })}
                  />
                }
                label={f.label}
              />
              <FormHelperText>{f.help}</FormHelperText>
            </Box>
          ) : (
            <TextField
              key={f.key}
              label={f.label}
              value={config[f.key] || ""}
              onChange={(e) => setConfig({ ...config, [f.key]: e.target.value })}
              helperText={f.help}
            />
          ))}
          <VendorNotes vendor={vendor} />
        </Stack>
      </DialogContent>
      <DialogActions>
        <Button onClick={onClose}>Cancel</Button>
        <PrimaryButton onClick={save} disabled={busy}>
          Save
        </PrimaryButton>
      </DialogActions>
    </Dialog>
  );
};

const ConnectorStatus = ({ connector: c }) => {
  let chip = { variant: "outlined", label: "Waiting for its next run" };
  if (c.paused) chip = { label: "Paused" };
  else if (c.last_error) chip = { color: "error", label: "Failed" };
  else if (c.last_run_at) chip = { variant: "outlined", label: "Working" };
  return (
    <>
      <Chip size="small" {...chip} />
      {c.last_error && (
        <Typography variant="bodySmallDefault" color="text.criticalDefault" component="p" sx={{ mt: 0.5 }}>
          {c.last_error}
        </Typography>
      )}
    </>
  );
};

const VendorUsage = () => {
  const { can } = usePermissions();
  const canWrite = can(P.VENDOR_USAGE_WRITE);
  const canDelete = can(P.VENDOR_USAGE_DELETE);
  const canExecute = can(P.VENDOR_USAGE_EXECUTE);
  const [connectors, setConnectors] = useState(null);
  const [vendors, setVendors] = useState([]);
  const [duplicates, setDuplicates] = useState([]);
  const [editing, setEditing] = useState(null);
  const [removing, setRemoving] = useState(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [result, setResult] = useState(null); // { severity, text }

  const load = useCallback(async () => {
    try {
      const res = await listVendorConnectors();
      setConnectors(res.connectors);
      setVendors(res.vendors);
      setDuplicates(res.duplicates);
      setError("");
    } catch (err) {
      setError(errorDetail(err, "The connectors could not be loaded."));
    }
  }, []);

  useEffect(() => {
    load();
  }, [load]);

  const act = async (action, failed) => {
    setBusy(true);
    setResult(null);
    try {
      const done = await action();
      await load();
      if (done) setResult(done);
    } catch (err) {
      setResult({ severity: "error", text: errorDetail(err, failed) });
    } finally {
      setBusy(false);
    }
  };

  const test = (c) =>
    act(async () => {
      const { ok, error: why } = await testVendorConnector(c.id);
      return ok
        ? { severity: "success", text: `${c.name} works: the vendor answers as expected.` }
        : { severity: "error", text: `${c.name} does not work: ${why}` };
    }, "The connector could not be tested.");

  const run = (c) =>
    act(async () => {
      await runVendorConnector(c.id);
      return { severity: "info", text: `${c.name} runs within a minute or two.` };
    }, "The connector could not be started.");

  const pause = (c) => act(() => setVendorConnectorPaused(c.id, !c.paused).then(() => null), "The connector could not be changed.");

  const remove = () => {
    const c = removing;
    setRemoving(null);
    act(() => deleteVendorConnector(c.id).then(() => null), "The connector could not be deleted.");
  };

  const vendorName = (id) => vendors.find((v) => v.id === id)?.name || id;

  return (
    <>
      <TitleBox top="var(--studio-header-height)">
        <Typography variant="headingXLarge">Vendor usage</Typography>
        {canWrite && vendors.length > 0 && (
          <PrimaryButton startIcon={<AddIcon />} onClick={() => setEditing({})}>
            Add connector
          </PrimaryButton>
        )}
      </TitleBox>
      <Box sx={{ p: 3 }}>
        <Typography variant="bodyLargeDefault" color="text.defaultSubdued">
          Coding agents that do not use a gateway do not show in Analytics. A connector imports what their vendor
          reports about them: tokens and cost for each person and UTC day. It runs once a day and starts with the last 30
          days.
        </Typography>
      </Box>
      <ContentBox>
        <Stack spacing={2}>
          {error && <Alert severity="error">{error}</Alert>}
          {result && (
            <Alert severity={result.severity} onClose={() => setResult(null)}>
              {result.text}
            </Alert>
          )}
          <DuplicateConnectors duplicates={duplicates} />
          {!connectors && !error && <CircularProgress size={24} />}
          {connectors && (
            <Section title="Connectors">
              {connectors.length === 0 ? (
                <Typography variant="bodyLargeDefault" color="text.defaultSubdued">
                  There is no connector yet.
                </Typography>
              ) : (
                <Table size="small" aria-label="Connectors">
                  <TableHead>
                    <TableRow>
                      <TableCell>Name</TableCell>
                      <TableCell>Vendor</TableCell>
                      <TableCell>Imported through</TableCell>
                      <TableCell>Last run</TableCell>
                      <TableCell>Status</TableCell>
                      {(canWrite || canDelete || canExecute) && <TableCell align="right">Actions</TableCell>}
                    </TableRow>
                  </TableHead>
                  <TableBody>
                    {connectors.map((c) => (
                      <TableRow key={c.id} data-testid={`vendor-connector-${c.id}`}>
                        <TableCell>{c.name}</TableCell>
                        <TableCell>{vendorName(c.vendor)}</TableCell>
                        <TableCell>{c.imported_through || "Nothing yet"}</TableCell>
                        <TableCell>{c.last_run_at ? new Date(c.last_run_at).toLocaleString() : "-"}</TableCell>
                        <TableCell>
                          <ConnectorStatus connector={c} />
                        </TableCell>
                        {(canWrite || canDelete || canExecute) && (
                          <TableCell align="right">
                            <Box sx={{ display: "flex", flexWrap: "wrap", justifyContent: "flex-end", gap: 1 }}>
                              {canExecute && (
                                <>
                                  <Button size="small" disabled={busy} onClick={() => test(c)} aria-label={`Test ${c.name}`}>
                                    Test
                                  </Button>
                                  <Button size="small" disabled={busy || c.paused} onClick={() => run(c)} aria-label={`Run ${c.name} now`}>
                                    Run now
                                  </Button>
                                </>
                              )}
                              {canWrite && (
                                <>
                                  <Button size="small" disabled={busy} onClick={() => setEditing(c)} aria-label={`Edit ${c.name}`}>
                                    Edit
                                  </Button>
                                  <Button
                                    size="small"
                                    disabled={busy}
                                    onClick={() => pause(c)}
                                    aria-label={`${c.paused ? "Resume" : "Pause"} ${c.name}`}
                                  >
                                    {c.paused ? "Resume" : "Pause"}
                                  </Button>
                                </>
                              )}
                              {canDelete && (
                                <Button size="small" color="error" disabled={busy} onClick={() => setRemoving(c)} aria-label={`Delete ${c.name}`}>
                                  Delete
                                </Button>
                              )}
                            </Box>
                          </TableCell>
                        )}
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              )}
            </Section>
          )}
          {vendors
            .filter((v) => v.no_email && connectors?.some((c) => c.vendor === v.id))
            .map((v) => (
              <VendorIdentities key={v.id} vendor={v} canWrite={canWrite} />
            ))}
          {connectors && <SeatPrices canWrite={canWrite} canDelete={canDelete} />}
          {vendors.length > 0 && (
            <Section title="What the vendors report">
              <Stack spacing={2}>
                {vendors.map((v) => (
                  <Box key={v.id}>
                    <Typography variant="bodyLargeBold">{v.name}</Typography>
                    <VendorNotes vendor={v} />
                  </Box>
                ))}
              </Stack>
            </Section>
          )}
        </Stack>
      </ContentBox>
      {editing && (
        <ConnectorDialog
          connector={editing}
          vendors={vendors}
          connectors={connectors || []}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            load();
          }}
        />
      )}
      <ConfirmationDialog
        open={Boolean(removing)}
        title="Delete this connector?"
        message={
          removing
            ? `The use and cost that ${removing.name} imported are deleted too. To keep them, pause the connector instead.`
            : ""
        }
        buttonLabel="Delete connector"
        onConfirm={remove}
        onCancel={() => setRemoving(null)}
        iconName="triangle-exclamation"
        iconColor="background.buttonCritical"
        titleColor="text.criticalDefault"
        backgroundColor="background.surfaceCriticalDefault"
        borderColor="border.criticalDefaultSubdue"
        primaryButtonComponent="danger"
      />
    </>
  );
};

export default VendorUsage;
