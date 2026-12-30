import React, { useCallback, useEffect, useRef, useState } from "react";
import {
  Alert,
  Box,
  Button,
  Checkbox,
  CircularProgress,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  FormControlLabel,
  Stack,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableRow,
  TextField,
  Typography,
} from "@mui/material";
import PaginationControls from "../common/PaginationControls";
import Section from "../common/Section";
import { errorDetail } from "../../services/teamBudgetsService";
import {
  deleteVendorIdentity,
  importVendorIdentities,
  listVendorIdentities,
  setVendorIdentity,
} from "../../services/vendorConnectorsService";
import { PrimaryButton } from "../../styles/sharedStyles";

// A vendor can give a name again to another account, so the id is shown too.
const label = ({ id, name }) => (name ? `${name} (ID ${id})` : `User ${id}`);

// IdentityDialog says which Studio user a vendor's user is.
const IdentityDialog = ({ vendor, identity, onClose, onSaved }) => {
  const [email, setEmail] = useState(identity.user?.email || "");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  const save = async (e) => {
    e.preventDefault();
    if (!email.trim()) {
      setError("Enter an email address.");
      return;
    }
    setBusy(true);
    setError("");
    try {
      await setVendorIdentity(vendor.id, identity.id, email.trim());
      onSaved();
    } catch (err) {
      setError(errorDetail(err, "The user could not be saved."));
      setBusy(false);
    }
  };

  return (
    <Dialog open onClose={onClose} fullWidth maxWidth="sm">
      <form onSubmit={save} noValidate>
        <DialogTitle>Studio user of {label(identity)}</DialogTitle>
        <DialogContent>
          <Stack spacing={2} sx={{ mt: 1 }}>
            {error && <Alert severity="error">{error}</Alert>}
            <TextField
              label="Email address"
              type="email"
              value={email}
              onChange={(e) => setEmail(e.target.value)}
              helperText="The address of the user in Studio. All imported use and cost of this vendor user, also of past days, then counts as theirs."
              autoFocus
            />
          </Stack>
        </DialogContent>
        <DialogActions>
          <Button onClick={onClose}>Cancel</Button>
          <PrimaryButton type="submit" disabled={busy}>
            Save
          </PrimaryButton>
        </DialogActions>
      </form>
    </Dialog>
  );
};

// A file can have 20,000 lines.
const MAX_REFUSED = 100;

const ImportResult = ({ result, onClose }) => (
  <Alert severity={result.refused.length ? "warning" : "success"} onClose={onClose}>
    {`${result.mapped} set, ${result.unchanged} already as in the file, ${result.refused.length} left out.`}
    {result.refused.length > 0 && (
      <Box component="ul" sx={{ m: 0, pl: 2, maxHeight: 200, overflowY: "auto" }}>
        {result.refused.slice(0, MAX_REFUSED).map((r) => (
          <li key={r.line}>{`Line ${r.line}: ${r.reason}`}</li>
        ))}
        {result.refused.length > MAX_REFUSED && <li>{`and ${result.refused.length - MAX_REFUSED} more`}</li>}
      </Box>
    )}
  </Alert>
);

// VendorIdentities lists the users of a vendor that reports user names and not
// email addresses, and says which Studio user each one is (TAS-112).
const VendorIdentities = ({ vendor, canWrite }) => {
  const [list, setList] = useState(null);
  const [search, setSearch] = useState("");
  const [query, setQuery] = useState({ search: "", unmapped: false, page: 1, page_size: 25 });
  const [editing, setEditing] = useState(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [imported, setImported] = useState(null);
  const latest = useRef(0);
  const file = useRef(null);

  const load = useCallback(async () => {
    latest.current += 1;
    const mine = latest.current;
    try {
      const res = await listVendorIdentities(vendor.id, query);
      if (mine !== latest.current) return;
      const pages = Math.max(1, Math.ceil(res.total / query.page_size));
      if (query.page > pages) {
        setQuery({ ...query, page: pages });
        return;
      }
      setList(res);
      setError("");
    } catch (err) {
      if (mine === latest.current) setError(errorDetail(err, "The users could not be loaded."));
    }
  }, [vendor.id, query]);

  // An action reads the list as it is searched when the action ends.
  const reload = useRef(load);
  useEffect(() => {
    reload.current = load;
    load();
    return () => {
      latest.current += 1;
    };
  }, [load]);

  useEffect(() => {
    if (search.trim() === query.search) return undefined;
    const timer = setTimeout(() => setQuery((q) => ({ ...q, search: search.trim(), page: 1 })), 300);
    return () => clearTimeout(timer);
  }, [search, query.search]);

  const act = async (action, failed) => {
    setBusy(true);
    setImported(null);
    try {
      await action();
      await reload.current();
    } catch (err) {
      setError(errorDetail(err, failed));
    } finally {
      setBusy(false);
    }
  };

  const importFile = (e) => {
    const chosen = e.target.files?.[0];
    e.target.value = ""; // the same file can be chosen again
    if (!chosen) return;
    act(async () => setImported(await importVendorIdentities(vendor.id, await chosen.text())), "The file could not be imported.");
  };

  const filtered = Boolean(query.search) || query.unmapped;

  return (
    <Section title={`Users of ${vendor.name}`}>
      <Stack spacing={2}>
        <Typography variant="bodyLargeDefault" color="text.defaultSubdued">
          {vendor.name} reports user names and no email addresses. Say here which Studio user each one is. Until then, their
          use and cost count for no Studio user.
        </Typography>
        {error && <Alert severity="error">{error}</Alert>}
        {imported && <ImportResult result={imported} onClose={() => setImported(null)} />}
        <Box sx={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: 2 }}>
          <TextField size="small" label="Search users" value={search} onChange={(e) => setSearch(e.target.value)} />
          <FormControlLabel
            control={
              <Checkbox checked={query.unmapped} onChange={(e) => setQuery({ ...query, unmapped: e.target.checked, page: 1 })} />
            }
            label={`Only without a Studio user${list ? ` (${list.unmapped})` : ""}`}
          />
          {canWrite && (
            <>
              <input ref={file} type="file" accept=".csv,text/csv" hidden onChange={importFile} aria-label={`CSV file for ${vendor.name}`} />
              <Button variant="outlined" disabled={busy} onClick={() => file.current.click()}>
                Import CSV
              </Button>
              <Typography variant="bodySmallDefault" color="text.defaultSubdued">
                With the columns username and email. A user who is set already changes to the one in the file.
              </Typography>
            </>
          )}
        </Box>
        {!list && !error && <CircularProgress size={24} />}
        {list && list.data.length === 0 && (
          <Typography variant="bodyLargeDefault" color="text.defaultSubdued">
            {filtered ? "No user matches." : "No use is imported yet."}
          </Typography>
        )}
        {list && list.data.length > 0 && (
          <>
            <Table size="small" aria-label={`Users of ${vendor.name}`}>
              <TableHead>
                <TableRow>
                  <TableCell>User name</TableCell>
                  <TableCell>Last day with use</TableCell>
                  <TableCell>Studio user</TableCell>
                  {canWrite && <TableCell align="right">Actions</TableCell>}
                </TableRow>
              </TableHead>
              <TableBody>
                {list.data.map((v) => (
                  <TableRow key={v.id} data-testid={`vendor-identity-${v.id}`}>
                    <TableCell>{label(v)}</TableCell>
                    <TableCell>{v.last_day || "-"}</TableCell>
                    <TableCell>{v.user ? `${v.user.name} (${v.user.email})` : "Not set"}</TableCell>
                    {canWrite && (
                      <TableCell align="right">
                        <Button
                          size="small"
                          disabled={busy}
                          onClick={() => setEditing(v)}
                          aria-label={`${v.user ? "Change" : "Set"} the Studio user of ${label(v)}`}
                        >
                          {v.user ? "Change" : "Set"}
                        </Button>
                        {v.user && (
                          <Button
                            size="small"
                            color="error"
                            disabled={busy}
                            onClick={() => act(() => deleteVendorIdentity(vendor.id, v.id), "The Studio user could not be removed.")}
                            aria-label={`Remove the Studio user of ${label(v)}`}
                          >
                            Remove
                          </Button>
                        )}
                      </TableCell>
                    )}
                  </TableRow>
                ))}
              </TableBody>
            </Table>
            <PaginationControls
              page={query.page}
              pageSize={query.page_size}
              totalPages={Math.max(1, Math.ceil(list.total / query.page_size))}
              onPageChange={(_, page) => setQuery({ ...query, page })}
              onPageSizeChange={(e) => setQuery({ ...query, page: 1, page_size: Number(e.target.value) })}
            />
          </>
        )}
      </Stack>
      {editing && (
        <IdentityDialog
          vendor={vendor}
          identity={editing}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            load();
          }}
        />
      )}
    </Section>
  );
};

export default VendorIdentities;
